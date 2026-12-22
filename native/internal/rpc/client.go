package rpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc/dtnv1"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// Conn is the connection to one store. Every method sends exactly one request
// to that store and returns its answer or its error; the context must have a
// deadline. It is safe for concurrent use.
type Conn struct {
	name   string
	params Params
	cc     *grpc.ClientConn
	api    dtnv1.StoreServiceClient
}

// Dial prepares the connection to the store called name at address, IP:port.
// It does not wait for it: a store that is down gives Unavailable when used.
func Dial(name, address string, params Params) (*Conn, error) {
	cc, err := grpc.NewClient("passthrough:///"+address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithNoProxy(),
		grpc.WithDisableServiceConfig(),
		// What remains after this is gRPC's transparent retry, which only
		// resends a request that no store ever began to process.
		grpc.WithDisableRetry(),
		grpc.WithIdleTimeout(0),
		// gRPC waits up to 2 minutes between connection attempts by default.
		// A store that comes back must be usable within a second.
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: 100 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2, MaxDelay: time.Second},
			MinConnectTimeout: 2 * time.Second,
		}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time: keepaliveTime, Timeout: keepaliveTimeout, PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return nil, err
	}
	return &Conn{name: name, params: params, cc: cc, api: dtnv1.NewStoreServiceClient(cc)}, nil
}

// Name is the logical name of the store.
func (c *Conn) Name() string { return c.name }

// Close ends the connection and any request on it.
func (c *Conn) Close() error { return c.cc.Close() }

// begin prepares the context of one request. Cancelling it when the method
// returns frees whatever the request still holds, here and in the store.
func (c *Conn) begin(ctx context.Context, call Call) (context.Context, context.CancelFunc, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, nil, dtnerr.Invalid("every request needs a deadline").WithOp(call.OpID)
	}
	ctx, cancel := context.WithCancel(call.outgoing(ctx, c.name, c.params))
	return ctx, cancel, nil
}

func (c *Conn) fail(err error, call Call) error { return fromStatus(err, c.name, call.OpID) }

// Put stores the object that src delivers under id.
func (c *Conn) Put(ctx context.Context, call Call, id string, src io.Reader) (store.Stored, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return "", err
	}
	defer cancel()
	stream, err := c.api.Put(ctx)
	if err != nil {
		return "", c.fail(err, call)
	}
	for first := true; ; first = false {
		// A new buffer each time: gRPC may still be reading the last one.
		buf := make([]byte, store.ChunkBytes)
		n, rerr := io.ReadFull(src, buf)
		if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
			return "", dtnerr.Unavailable("reading the object to send: %v", rerr).WithOp(call.OpID)
		}
		if n > 0 || first {
			req := &dtnv1.PutRequest{Data: buf[:n]}
			if first {
				req.Id = id
			}
			// io.EOF: the store has answered already, because it refuses the
			// object or because it has it. CloseAndRecv tells which.
			if err := stream.Send(req); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return "", c.fail(err, call)
			}
		}
		if rerr != nil {
			break
		}
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return "", c.fail(err, call)
	}
	if resp.Written {
		return store.StoredNew, nil
	}
	return store.StoredExisting, nil
}

// Get returns the object, checked against its id once more on arrival.
func (c *Conn) Get(ctx context.Context, call Call, id string) ([]byte, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return nil, err
	}
	defer cancel()
	stream, err := c.api.Get(ctx, &dtnv1.GetRequest{Id: id})
	if err != nil {
		return nil, c.fail(err, call)
	}
	var data bytes.Buffer
	if err := receive(stream, func(m *dtnv1.GetResponse) error {
		data.Write(m.Data)
		return nil
	}); err != nil {
		return nil, c.fail(err, call)
	}
	if ids.Of(data.Bytes()) != id {
		return nil, dtnerr.Corrupt("%s sent bytes that are not %s", c.name, id).WithOp(call.OpID)
	}
	return data.Bytes(), nil
}

// Tombstones returns the store's tombstones for a track or its original.
func (c *Conn) Tombstones(ctx context.Context, call Call, trackID, original string) ([]objects.Tombstone, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return nil, err
	}
	defer cancel()
	resp, err := c.api.Tombstones(ctx, &dtnv1.TombstonesRequest{TrackId: trackID, Original: original})
	if err != nil {
		return nil, c.fail(err, call)
	}
	var out []objects.Tombstone
	for _, b := range resp.Tombstones {
		d := objects.DecodeObject(b)
		if d.Tombstone == nil {
			return nil, c.nonsense(call, "a tombstone that is not one")
		}
		out = append(out, *d.Tombstone)
	}
	return out, nil
}

// DeleteIfOlder deletes the store's copy only if it is older than age.
func (c *Conn) DeleteIfOlder(ctx context.Context, call Call, id string, age time.Duration) (store.DeleteReason, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return "", err
	}
	defer cancel()
	// Rounded up: rounding down could delete something slightly too young.
	ms := (age + time.Millisecond - 1).Milliseconds()
	resp, err := c.api.DeleteIfOlder(ctx, &dtnv1.DeleteIfOlderRequest{Id: id, AgeMs: ms})
	if err != nil {
		return "", c.fail(err, call)
	}
	for reason, r := range deleteResults {
		if r == resp.Result {
			return reason, nil
		}
	}
	return "", c.nonsense(call, "an unknown deletion result")
}

// Ping asks the store who it is, without judging the answer.
func (c *Conn) Ping(ctx context.Context, call Call) (store.PingInfo, error) {
	info, _, err := c.ping(ctx, call)
	return info, err
}

func (c *Conn) ping(ctx context.Context, call Call) (store.PingInfo, int, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return store.PingInfo{}, 0, err
	}
	defer cancel()
	r, err := c.api.Ping(ctx, &dtnv1.PingRequest{})
	if err != nil {
		return store.PingInfo{}, 0, c.fail(err, call)
	}
	return store.PingInfo{
		Store: r.Store, Incarnation: r.Incarnation, Objects: int(r.Objects),
		NumStores: int(r.NumStores), Replicas: int(r.Replicas),
	}, int(r.Protocol), nil
}

// Handshake pings the store and returns a *MismatchError if it is not the
// one the member file says or does not share S, N and the protocol version.
func (c *Conn) Handshake(ctx context.Context, call Call) (store.PingInfo, error) {
	info, protocol, err := c.ping(ctx, call)
	if err != nil {
		return info, err
	}
	for _, x := range []struct {
		what      string
		got, want any
	}{
		{"name", info.Store, c.name},
		{"protocol version", protocol, Protocol},
		{"S", info.NumStores, c.params.NumStores},
		{"N", info.Replicas, c.params.Replicas},
	} {
		if x.got != x.want {
			return info, &MismatchError{c.name, fmt.Sprintf("its %s is %v, expected %v", x.what, x.got, x.want)}
		}
	}
	return info, nil
}

// Stats asks the store how it is doing.
func (c *Conn) Stats(ctx context.Context, call Call) (store.Stats, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return store.Stats{}, err
	}
	defer cancel()
	r, err := c.api.Stats(ctx, &dtnv1.StatsRequest{})
	if err != nil {
		return store.Stats{}, c.fail(err, call)
	}
	rep := r.GetRepair()
	st := store.Stats{
		Store: r.Store, Incarnation: r.Incarnation, Uptime: time.Duration(r.UptimeMs) * time.Millisecond,
		Objects: int(r.Objects), Bytes: r.Bytes, InFlight: int(r.InFlight), InBackground: int(r.InBackground),
		RejectedForeground: r.RejectedForeground, RejectedBackground: r.RejectedBackground,
		Calls: map[string]store.CallStats{},
		Repair: store.RepairStats{
			Rounds: rep.GetRounds(), Copied: rep.GetCopied(), CopiedBytes: rep.GetCopiedBytes(), Failed: rep.GetFailed(),
			Unused: rep.GetUnused(), Extra: rep.GetExtra(), Pending: rep.GetPending(),
		},
	}
	for name, x := range r.Calls {
		one := store.CallStats{Results: x.GetResults()}
		if copy(one.Latency[:], x.GetLatency()) != len(x.GetLatency()) {
			return store.Stats{}, c.nonsense(call, "a latency histogram of another shape")
		}
		st.Calls[name] = one
	}
	return st, nil
}

// Inventory lists every object of the store.
func (c *Conn) Inventory(ctx context.Context, call Call) ([]store.InventoryItem, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return nil, err
	}
	defer cancel()
	stream, err := c.api.Inventory(ctx, &dtnv1.InventoryRequest{})
	if err != nil {
		return nil, c.fail(err, call)
	}
	var out store.Survey
	if err := receive(stream, func(m *dtnv1.InventoryResponse) error {
		return c.collect(&out, call, m.Items, nil, nil)
	}); err != nil {
		return nil, c.fail(err, call)
	}
	return out.Inventory, nil
}

// Search returns the store's matching manifests and all its tombstones.
func (c *Conn) Search(ctx context.Context, call Call, query string) (store.SearchResult, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return store.SearchResult{}, err
	}
	defer cancel()
	stream, err := c.api.Search(ctx, &dtnv1.SearchRequest{Query: query})
	if err != nil {
		return store.SearchResult{}, c.fail(err, call)
	}
	var out store.Survey
	if err := receive(stream, func(m *dtnv1.SearchResponse) error {
		return c.collect(&out, call, nil, m.Manifests, m.Tombstoned)
	}); err != nil {
		return store.SearchResult{}, c.fail(err, call)
	}
	return store.SearchResult{Manifests: out.Manifests, Tombstoned: out.Tombstoned}, nil
}

// Survey returns the inventory, the manifests and the tombstones as one
// snapshot of the store.
func (c *Conn) Survey(ctx context.Context, call Call) (store.Survey, error) {
	ctx, cancel, err := c.begin(ctx, call)
	if err != nil {
		return store.Survey{}, err
	}
	defer cancel()
	stream, err := c.api.Survey(ctx, &dtnv1.SurveyRequest{})
	if err != nil {
		return store.Survey{}, c.fail(err, call)
	}
	var out store.Survey
	if err := receive(stream, func(m *dtnv1.SurveyResponse) error {
		return c.collect(&out, call, m.Items, m.Manifests, m.Tombstoned)
	}); err != nil {
		return store.Survey{}, c.fail(err, call)
	}
	return out, nil
}

// receive reads a stream to its end. gRPC reports io.EOF only if the store
// finished well, so a truncated answer is always an error.
func receive[M any](stream grpc.ServerStreamingClient[M], each func(*M) error) error {
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := each(m); err != nil {
			return err
		}
	}
}

func (c *Conn) collect(out *store.Survey, call Call, items []*dtnv1.InventoryItem, manifests [][]byte, tombstoned []*dtnv1.Tombstoned) error {
	for _, i := range items {
		kind := store.Kind("")
		for k, w := range kindsToWire {
			if w == i.Kind {
				kind = k
			}
		}
		if kind == "" {
			return c.nonsense(call, "an unknown kind of object")
		}
		out.Inventory = append(out.Inventory, store.InventoryItem{
			ID: i.Id, Bytes: i.Bytes, AgeSeconds: float64(i.AgeMs) / 1000, Kind: kind,
		})
	}
	for _, b := range manifests {
		d := objects.DecodeObject(b)
		if d.Manifest == nil {
			return c.nonsense(call, "a manifest that is not one")
		}
		out.Manifests = append(out.Manifests, store.TrackManifest{TrackID: ids.Of(b), Manifest: *d.Manifest})
	}
	for _, t := range tombstoned {
		out.Tombstoned = append(out.Tombstoned, store.Tombstoned{TrackID: t.TrackId, Original: t.Original})
	}
	return nil
}

// nonsense is an answer no correct store gives. The rest of it cannot be
// trusted either, so the store counts as not having answered.
func (c *Conn) nonsense(call Call, what string) error {
	return dtnerr.Unavailable("%s sent %s", c.name, what).WithOp(call.OpID)
}
