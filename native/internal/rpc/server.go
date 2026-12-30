package rpc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/proto"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc/dtnv1"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// Backend is the store behind the server; *store.Store is the real one.
type Backend interface {
	Name() string
	PutFrom(ctx context.Context, p store.Priority, opID, id string, src io.Reader, may func(store.Kind) error) (store.Stored, error)
	GetTo(ctx context.Context, p store.Priority, opID, id string, w io.Writer) error
	Inventory(ctx context.Context, p store.Priority, opID string) ([]store.InventoryItem, error)
	Search(ctx context.Context, p store.Priority, opID, query string) (store.SearchResult, error)
	Survey(ctx context.Context, p store.Priority, opID string) (store.Survey, error)
	Tombstones(ctx context.Context, p store.Priority, opID, trackID, original string) ([]objects.Tombstone, error)
	Ping(ctx context.Context, opID string) (store.PingInfo, error)
	Stats(ctx context.Context, opID string) (store.Stats, error)
}

// NewServer returns a gRPC server for b, which answers only to callers with a
// certificate and only what their role allows. The caller gives it a listener.
func NewServer(b Backend, params Params, creds *identity.Credentials, log *slog.Logger) *grpc.Server {
	s := &server{backend: b, params: params, log: log}
	g := grpc.NewServer(
		grpc.Creds(serverCreds{credentials.NewTLS(creds.Server()), log}),
		grpc.UnaryInterceptor(s.unary),
		grpc.StreamInterceptor(s.stream),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: keepaliveTime, Timeout: keepaliveTimeout}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: keepaliveTime / 2, PermitWithoutStream: true,
		}),
	)
	dtnv1.RegisterStoreServiceServer(g, s)
	return g
}

type server struct {
	dtnv1.UnimplementedStoreServiceServer
	backend Backend
	params  Params
	log     *slog.Logger
}

// ---------------------------------------------------------------------------
// What every request goes through

type callKey struct{}

// request is a Call and who the certificate says is making it.
type request struct {
	Call
	caller identity.Identity
}

func callOf(ctx context.Context) request { return ctx.Value(callKey{}).(request) }

// accept checks a request before any operation sees it. Each request says
// which store it expects, instead of only the first one of a connection,
// because gRPC reconnects by itself and another process may be listening then.
func (s *server) accept(ctx context.Context, method string) (_ context.Context, err error) {
	var call Call
	var caller identity.Identity
	defer func() {
		if err != nil {
			s.log.Warn("request refused", "op_id", call.OpID, "method", method, "caller", caller.String(),
				"result", string(dtnerr.ClassOf(err)), "error", err.Error())
		}
	}()
	md, _ := metadata.FromIncomingContext(ctx)
	if call, err = parseCall(md); err != nil {
		return nil, err
	}
	if caller, err = callerOf(ctx); err != nil {
		return nil, err
	}
	if !slices.Contains(callers[method], caller.Role) {
		return nil, dtnerr.Forbidden("the role %s may not do this", caller.Role).WithOp(call.OpID)
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, dtnerr.Invalid("every request needs a deadline").WithOp(call.OpID)
	}
	if method != dtnv1.StoreService_Ping_FullMethodName {
		for _, c := range []struct{ key, want string }{
			{keyStore, s.backend.Name()},
			{keyProtocol, strconv.Itoa(Protocol)},
			{keyNumStores, strconv.Itoa(s.params.NumStores)},
			{keyReplicas, strconv.Itoa(s.params.Replicas)},
		} {
			// Unavailable: for this caller the store it wants is not here,
			// and another replica may serve it.
			if got := one(md, c.key); got != c.want {
				return nil, dtnerr.Unavailable("this is %s: the request expects %s=%q, here it is %q",
					s.backend.Name(), c.key, got, c.want).WithOp(call.OpID)
			}
		}
	}
	attrs := []any{"attempt", call.Attempt, "caller", caller.String()}
	if p, ok := peer.FromContext(ctx); ok {
		attrs = append(attrs, "peer", p.Addr.String())
	}
	return store.WithLogAttrs(context.WithValue(ctx, callKey{}, request{call, caller}), attrs...), nil
}

func (s *server) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	ctx, err := s.accept(ctx, info.FullMethod)
	if err != nil {
		return nil, toStatus(err)
	}
	resp, err := next(ctx, req)
	if err != nil {
		return nil, toStatus(err)
	}
	return resp, nil
}

type streamWithContext struct {
	grpc.ServerStream
	ctx context.Context
}

func (s streamWithContext) Context() context.Context { return s.ctx }

func (s *server) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
	ctx, err := s.accept(ss.Context(), info.FullMethod)
	if err != nil {
		return toStatus(err)
	}
	return toStatus(next(srv, streamWithContext{ss, ctx}))
}

// ---------------------------------------------------------------------------
// Operations

func (s *server) Put(stream grpc.ClientStreamingServer[dtnv1.PutRequest, dtnv1.PutResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return dtnerr.Invalid("put without an object: %v", err)
	}
	c := callOf(stream.Context())
	stored, err := s.backend.PutFrom(stream.Context(), c.Priority, c.OpID, first.Id, &putReader{stream: stream, rest: first.Data},
		func(kind store.Kind) error {
			if MayPut(c.caller.Role, kind) {
				return nil
			}
			return dtnerr.Forbidden("the role %s may not write a %s", c.caller.Role, kind).WithOp(c.OpID)
		})
	if err != nil {
		return err
	}
	return stream.SendAndClose(&dtnv1.PutResponse{Written: stored == store.StoredNew})
}

// putReader reads the object out of the messages of a Put. It ends with
// io.EOF only if the caller finished; a broken call gives its own error.
type putReader struct {
	stream grpc.ClientStreamingServer[dtnv1.PutRequest, dtnv1.PutResponse]
	rest   []byte
}

func (r *putReader) Read(b []byte) (int, error) {
	for len(r.rest) == 0 {
		m, err := r.stream.Recv()
		if err != nil {
			return 0, err
		}
		r.rest = m.Data
	}
	n := copy(b, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

func (s *server) Get(req *dtnv1.GetRequest, stream grpc.ServerStreamingServer[dtnv1.GetResponse]) error {
	c := callOf(stream.Context())
	return s.backend.GetTo(stream.Context(), c.Priority, c.OpID, req.Id, getWriter{stream})
}

type getWriter struct {
	stream grpc.ServerStreamingServer[dtnv1.GetResponse]
}

func (w getWriter) Write(b []byte) (int, error) {
	// gRPC must own what it sends, and the caller reuses b.
	if err := w.stream.Send(&dtnv1.GetResponse{Data: bytes.Clone(b)}); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (s *server) Tombstones(ctx context.Context, req *dtnv1.TombstonesRequest) (*dtnv1.TombstonesResponse, error) {
	c := callOf(ctx)
	ts, err := s.backend.Tombstones(ctx, c.Priority, c.OpID, req.TrackId, req.Original)
	if err != nil {
		return nil, err
	}
	resp := &dtnv1.TombstonesResponse{}
	for _, t := range ts {
		resp.Tombstones = append(resp.Tombstones, objects.EncodeTombstone(t))
	}
	return resp, nil
}

func (s *server) Ping(ctx context.Context, _ *dtnv1.PingRequest) (*dtnv1.PingResponse, error) {
	info, err := s.backend.Ping(ctx, callOf(ctx).OpID)
	if err != nil {
		return nil, err
	}
	return &dtnv1.PingResponse{
		Store: info.Store, Incarnation: info.Incarnation, Objects: int64(info.Objects),
		NumStores: int32(info.NumStores), Replicas: int32(info.Replicas), Protocol: Protocol, StartId: info.StartID,
	}, nil
}

func (s *server) Stats(ctx context.Context, _ *dtnv1.StatsRequest) (*dtnv1.StatsResponse, error) {
	st, err := s.backend.Stats(ctx, callOf(ctx).OpID)
	if err != nil {
		return nil, err
	}
	resp := &dtnv1.StatsResponse{
		Store: st.Store, Incarnation: st.Incarnation, UptimeMs: st.Uptime.Milliseconds(),
		Objects: int64(st.Objects), Bytes: st.Bytes,
		InFlight: int32(st.InFlight), InBackground: int32(st.InBackground),
		RejectedForeground: st.RejectedForeground, RejectedBackground: st.RejectedBackground,
		Calls: map[string]*dtnv1.CallStats{},
		Repair: &dtnv1.RepairStats{
			Rounds: st.Repair.Rounds, Copied: st.Repair.Copied, CopiedBytes: st.Repair.CopiedBytes, Failed: st.Repair.Failed,
			Unused: st.Repair.Unused, Extra: st.Repair.Extra, Pending: st.Repair.Pending,
		},
	}
	for call, c := range st.Calls {
		resp.Calls[call] = &dtnv1.CallStats{Results: c.Results, Latency: c.Latency[:]}
	}
	return resp, nil
}

func (s *server) Inventory(_ *dtnv1.InventoryRequest, stream grpc.ServerStreamingServer[dtnv1.InventoryResponse]) error {
	c := callOf(stream.Context())
	inv, err := s.backend.Inventory(stream.Context(), c.Priority, c.OpID)
	if err != nil {
		return err
	}
	return inBatches(inv, itemToWire, func(items []*dtnv1.InventoryItem) error {
		return stream.Send(&dtnv1.InventoryResponse{Items: items})
	})
}

func (s *server) Search(req *dtnv1.SearchRequest, stream grpc.ServerStreamingServer[dtnv1.SearchResponse]) error {
	c := callOf(stream.Context())
	res, err := s.backend.Search(stream.Context(), c.Priority, c.OpID, req.Query)
	if err != nil {
		return err
	}
	return errors.Join(
		inBatches(res.Manifests, manifestToWire, func(ms [][]byte) error {
			return stream.Send(&dtnv1.SearchResponse{Manifests: ms})
		}),
		inBatches(res.Tombstoned, tombstonedToWire, func(ts []*dtnv1.Tombstoned) error {
			return stream.Send(&dtnv1.SearchResponse{Tombstoned: ts})
		}),
	)
}

func (s *server) Survey(_ *dtnv1.SurveyRequest, stream grpc.ServerStreamingServer[dtnv1.SurveyResponse]) error {
	c := callOf(stream.Context())
	sv, err := s.backend.Survey(stream.Context(), c.Priority, c.OpID)
	if err != nil {
		return err
	}
	return errors.Join(
		inBatches(sv.Inventory, itemToWire, func(items []*dtnv1.InventoryItem) error {
			return stream.Send(&dtnv1.SurveyResponse{Items: items})
		}),
		inBatches(sv.Manifests, manifestToWire, func(ms [][]byte) error {
			return stream.Send(&dtnv1.SurveyResponse{Manifests: ms})
		}),
		inBatches(sv.Tombstoned, tombstonedToWire, func(ts []*dtnv1.Tombstoned) error {
			return stream.Send(&dtnv1.SurveyResponse{Tombstoned: ts})
		}),
	)
}

// batchBytes keeps every message far below gRPC's 4 MiB limit: the largest
// single element, a manifest, takes tens of kilobytes.
const batchBytes = 1 << 20

func inBatches[T, W any](all []T, convert func(T) W, send func([]W) error) error {
	var batch []W
	size := 0
	for _, x := range all {
		w := convert(x)
		batch = append(batch, w)
		size += wireSize(w)
		if size >= batchBytes {
			if err := send(batch); err != nil {
				return err
			}
			batch, size = nil, 0
		}
	}
	if len(batch) == 0 {
		return nil
	}
	return send(batch)
}

func wireSize(w any) int {
	if m, ok := w.(proto.Message); ok {
		return proto.Size(m) + 4
	}
	return len(w.([]byte)) + 4
}

var kindsToWire = map[store.Kind]dtnv1.InventoryItem_Kind{
	store.KindManifest:  dtnv1.InventoryItem_KIND_MANIFEST,
	store.KindTombstone: dtnv1.InventoryItem_KIND_TOMBSTONE,
	store.KindData:      dtnv1.InventoryItem_KIND_DATA,
}

func itemToWire(i store.InventoryItem) *dtnv1.InventoryItem {
	return &dtnv1.InventoryItem{Id: i.ID, Bytes: i.Bytes, AgeMs: int64(i.AgeSeconds * 1000), Kind: kindsToWire[i.Kind]}
}

func manifestToWire(m store.TrackManifest) []byte { return objects.EncodeManifest(m.Manifest) }

func tombstonedToWire(t store.Tombstoned) *dtnv1.Tombstoned {
	return &dtnv1.Tombstoned{TrackId: t.TrackID, Original: t.Original}
}
