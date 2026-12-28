package rpc

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc/dtnv1"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
)

const everyRole = "listener uploader curator admin store"

func objectCount(t *testing.T, s *store.Store) int {
	t.Helper()
	info, err := s.Ping(t.Context(), "count")
	if err != nil {
		t.Fatal(err)
	}
	return info.Objects
}

// The table of docs/decisions.md, asked over the network, one role at a time.
func TestEachRoleMayDoExactlyItsPart(t *testing.T) {
	s := openStore(t, io.Discard)
	c, _ := connect(t, s)
	track := manifest("Mar")
	id := put(t, c, track)
	tombstone := objects.EncodeTombstone(objects.Tombstone{TrackID: ids.Of([]byte("t")), Reason: "typo"})
	write := func(data []byte) func(context.Context, *Conn) error {
		return func(ctx context.Context, c *Conn) error {
			_, err := c.Put(ctx, call("op"), ids.Of(data), bytes.NewReader(data))
			return err
		}
	}
	for what, x := range map[string]struct {
		allowed string
		do      func(context.Context, *Conn) error
	}{
		"ping": {everyRole, func(ctx context.Context, c *Conn) error { _, err := c.Ping(ctx, call("op")); return err }},
		"get":  {everyRole, func(ctx context.Context, c *Conn) error { _, err := c.Get(ctx, call("op"), id); return err }},
		"search": {"listener uploader curator admin", func(ctx context.Context, c *Conn) error {
			_, err := c.Search(ctx, call("op"), "")
			return err
		}},
		"tombstones": {"listener uploader curator admin", func(ctx context.Context, c *Conn) error {
			_, err := c.Tombstones(ctx, call("op"), id, id)
			return err
		}},
		"survey":           {"store", func(ctx context.Context, c *Conn) error { _, err := c.Survey(ctx, call("op")); return err }},
		"inventory":        {"store", func(ctx context.Context, c *Conn) error { _, err := c.Inventory(ctx, call("op")); return err }},
		"stats":            {"admin", func(ctx context.Context, c *Conn) error { _, err := c.Stats(ctx, call("op")); return err }},
		"put a segment":    {"uploader store", write([]byte("a segment"))},
		"put a manifest":   {"uploader store", write(manifest("Sol"))},
		"put a tombstone":  {"curator store", write(tombstone)},
		"repeat a segment": {"uploader store", write(track)}, // it is there already
	} {
		// The refused first: what is allowed changes what the store has.
		roles := strings.Fields(everyRole)
		slices.SortStableFunc(roles, func(a, b string) int {
			return strings.Count(x.allowed, a) - strings.Count(x.allowed, b)
		})
		before := objectCount(t, s)
		for _, role := range roles {
			err := x.do(within(t, 5*time.Second), c.as(t, identity.Role(role)))
			if slices.Contains(strings.Fields(x.allowed), role) {
				if err != nil {
					t.Errorf("%s as %s: %v", what, role, err)
				}
				continue
			}
			if dtnerr.ClassOf(err) != dtnerr.ClassForbidden {
				t.Errorf("%s as %s gave %v, want Forbidden", what, role, err)
			}
			if after := objectCount(t, s); after != before {
				t.Errorf("%s as %s was refused and left %d objects, from %d", what, role, after, before)
			}
		}
	}
}

// A request added to the interface and forgotten here is for nobody, but
// somebody should notice.
func TestEveryRequestHasItsCallers(t *testing.T) {
	d := dtnv1.StoreService_ServiceDesc
	var names []string
	for _, m := range d.Methods {
		names = append(names, m.MethodName)
	}
	for _, m := range d.Streams {
		names = append(names, m.StreamName)
	}
	if len(names) != len(callers) {
		t.Errorf("%d requests and %d entries", len(names), len(callers))
	}
	for _, name := range names {
		if len(callers["/"+d.ServiceName+"/"+name]) == 0 {
			t.Errorf("nobody may call %s", name)
		}
	}
}

// Whoever has no certificate of this system does not get to ask anything.
func TestConnectionsWithoutAValidCertificate(t *testing.T) {
	var logs bytes.Buffer
	s := openStore(t, &logs)
	_, addr := serve(t, s, "127.0.0.1:0")
	mine := testcerts.For(t, identity.Uploader, "ana")
	// These trust the store: it is the store that must refuse them.
	trusting := func(certs ...tls.Certificate) credentials.TransportCredentials {
		c := mine.Client("store-1")
		c.Certificates = certs
		return credentials.NewTLS(c)
	}
	foreign := testcerts.Other(t, identity.Uploader, "ana").Client("store-1").Certificates[0]
	for what, creds := range map[string]credentials.TransportCredentials{
		"no TLS": insecure.NewCredentials(), "no certificate": trusting(), "another authority": trusting(foreign),
	} {
		cc, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(creds))
		if err != nil {
			t.Fatal(err)
		}
		ctx := call("intruder").outgoing(within(t, 5*time.Second), "store-1", params)
		if _, err := dtnv1.NewStoreServiceClient(cc).Ping(ctx, &dtnv1.PingRequest{}); err == nil {
			t.Errorf("%s: the store answered", what)
		}
		cc.Close()
	}
	if strings.Contains(logs.String(), "intruder") {
		t.Errorf("a request got through:\n%s", &logs)
	}
}

// The caller does not talk to whoever cannot prove to be the store it wants.
func TestImpostorsAreNotAsked(t *testing.T) {
	s := openStore(t, io.Discard)
	for what, creds := range map[string]*identity.Credentials{
		"another store":     testcerts.For(t, identity.Store, "store-2"),
		"a client":          testcerts.For(t, identity.Uploader, "store-1"),
		"another authority": testcerts.Other(t, identity.Store, "store-1"),
	} {
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		g := NewServer(s, params, creds, slog.New(slog.DiscardHandler))
		go g.Serve(lis)
		c := dial(t, "store-1", lis.Addr().String(), params)
		data := []byte("secret")
		_, err = c.Put(within(t, 5*time.Second), call("op"), ids.Of(data), bytes.NewReader(data))
		wantClass(t, err, dtnerr.ClassUnavailable)
		var mismatch *MismatchError
		if _, err := c.Handshake(within(t, 5*time.Second), call("op")); !errors.As(err, &mismatch) || !mismatch.Untrusted {
			t.Errorf("%s: handshake gave %v", what, err)
		}
		g.Stop()
	}
	if n := objectCount(t, s); n != 0 {
		t.Errorf("an impostor got %d objects", n)
	}
}

// Repeating what one is allowed to do changes nothing (F21).
func TestAnAuthorizedRequestRepeated(t *testing.T) {
	s := openStore(t, io.Discard)
	c, _ := connect(t, s)
	curator := c.as(t, identity.Curator)
	data := objects.EncodeTombstone(objects.Tombstone{TrackID: ids.Of([]byte("t")), Reason: "typo"})
	for i, want := range []store.Stored{store.StoredNew, store.StoredExisting, store.StoredExisting} {
		if got, err := curator.Put(within(t, 5*time.Second), call("op"), ids.Of(data), bytes.NewReader(data)); err != nil || got != want {
			t.Fatalf("time %d: %v, %v", i+1, got, err)
		}
	}
	if n := objectCount(t, s); n != 1 {
		t.Errorf("%d objects", n)
	}
}
