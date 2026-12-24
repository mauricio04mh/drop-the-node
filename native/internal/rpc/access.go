package rpc

import (
	"context"
	"log/slog"
	"net"
	"slices"
	"sync/atomic"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc/dtnv1"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

var clients = []identity.Role{identity.Listener, identity.Uploader, identity.Curator, identity.Admin}

// callers is who may send each request. One that is not here is for nobody.
// None deletes: each store deletes only its own copies, by itself.
var callers = map[string][]identity.Role{
	dtnv1.StoreService_Ping_FullMethodName:       append(slices.Clone(clients), identity.Store),
	dtnv1.StoreService_Get_FullMethodName:        append(slices.Clone(clients), identity.Store),
	dtnv1.StoreService_Search_FullMethodName:     clients,
	dtnv1.StoreService_Tombstones_FullMethodName: clients,
	dtnv1.StoreService_Stats_FullMethodName:      {identity.Admin},
	dtnv1.StoreService_Survey_FullMethodName:     {identity.Store},
	dtnv1.StoreService_Inventory_FullMethodName:  {identity.Store},
	// And of these, each one only some kinds of object: see MayPut.
	dtnv1.StoreService_Put_FullMethodName: {identity.Uploader, identity.Curator, identity.Store},
}

// MayPut reports whether a role may write objects of a kind. Writing a
// tombstone is what withdraws a track, so it is not the uploader's to do.
func MayPut(role identity.Role, kind store.Kind) bool {
	switch role {
	case identity.Store:
		return true
	case identity.Curator:
		return kind == store.KindTombstone
	case identity.Uploader:
		return kind == store.KindData || kind == store.KindManifest
	}
	return false
}

// callerOf is who the certificate of the connection says the caller is.
func callerOf(ctx context.Context) (identity.Identity, error) {
	if p, ok := peer.FromContext(ctx); ok {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok {
			if who, err := identity.Of(info.State); err == nil {
				return who, nil
			}
		}
	}
	return identity.Identity{}, dtnerr.Forbidden("the caller has no identity")
}

// clientCreds remembers whether the last connection failed because of who was
// at the other end, which gRPC only tells in the text of its errors.
type clientCreds struct {
	credentials.TransportCredentials
	untrusted *atomic.Pointer[string]
}

func (c clientCreds) ClientHandshake(ctx context.Context, authority string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	conn, info, err := c.TransportCredentials.ClientHandshake(ctx, authority, raw)
	if err == nil {
		c.untrusted.Store(nil)
	} else if identity.Untrusted(err) {
		why := err.Error()
		c.untrusted.Store(&why)
	}
	return conn, info, err
}

func (c clientCreds) Clone() credentials.TransportCredentials {
	return clientCreds{c.TransportCredentials.Clone(), c.untrusted}
}

// serverCreds logs the connections it refuses: they never become a request.
type serverCreds struct {
	credentials.TransportCredentials
	log *slog.Logger
}

func (s serverCreds) ServerHandshake(raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	conn, info, err := s.TransportCredentials.ServerHandshake(raw)
	if err != nil {
		s.log.Warn("connection refused", "peer", raw.RemoteAddr().String(), "error", err.Error())
	}
	return conn, info, err
}

func (s serverCreds) Clone() credentials.TransportCredentials {
	return serverCreds{s.TransportCredentials.Clone(), s.log}
}
