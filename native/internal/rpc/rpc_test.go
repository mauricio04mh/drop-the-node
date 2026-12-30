package rpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc/dtnv1"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
)

var params = Params{NumStores: 5, Replicas: 3}

func within(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func call(op string) Call { return Call{OpID: op, Attempt: 1} }

func openStore(t *testing.T, logs io.Writer) *store.Store {
	t.Helper()
	s, err := store.Open(store.Config{
		Name: "store-1", Dir: t.TempDir(), NumStores: 5, Replicas: 3, MaxInFlight: 8, MaxBackground: 2,
		Logger: slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// serve runs a server on address ("127.0.0.1:0" for any free port).
func serve(t *testing.T, b Backend, address string) (*grpc.Server, string) {
	t.Helper()
	lis, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	g := NewServer(b, params, testcerts.For(t, identity.Store, "store-1"), slog.New(slog.NewTextHandler(t.Output(), nil)))
	go g.Serve(lis)
	t.Cleanup(g.Stop)
	return g, lis.Addr().String()
}

func dial(t *testing.T, name, address string, p Params) *Conn {
	t.Helper()
	return dialAs(t, testcerts.For(t, identity.Store, "store-2"), name, address, p)
}

func dialAs(t *testing.T, who *identity.Credentials, name, address string, p Params) *Conn {
	t.Helper()
	c, err := Dial(name, address, p, who)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func connect(t *testing.T, b Backend) (*Conn, *grpc.Server) {
	g, addr := serve(t, b, "127.0.0.1:0")
	return dial(t, "store-1", addr, params), g
}

// as is another connection to the same store, with another role.
func (c *Conn) as(t *testing.T, role identity.Role) *Conn {
	t.Helper()
	return dialAs(t, testcerts.For(t, role, "ana"), c.name, strings.TrimPrefix(c.cc.Target(), "passthrough:///"), params)
}

func wantClass(t *testing.T, err error, class dtnerr.Class) {
	t.Helper()
	if dtnerr.ClassOf(err) != class {
		t.Fatalf("got %v, want %s", err, class)
	}
}

func put(t *testing.T, c *Conn, data []byte) string {
	t.Helper()
	id := ids.Of(data)
	if _, err := c.Put(within(t, 5*time.Second), call("put"), id, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return id
}

func manifest(title string) []byte {
	return objects.EncodeManifest(objects.MakeManifest(objects.Metadata{Title: title, Artist: "Ana", License: "CC0-1.0"},
		ids.Of([]byte("init")), ids.Of([]byte("orig-"+title)), []objects.Segment{{ID: ids.Of([]byte("seg")), DurationMS: 2000}}))
}

// ---------------------------------------------------------------------------
// The interface, end to end over a real connection

func TestObjectsOfEverySizeTravelWhole(t *testing.T) {
	c, _ := connect(t, openStore(t, io.Discard))
	for _, size := range []int{0, 1, 32 << 10, store.ChunkBytes, store.ChunkBytes + 1, 9*store.ChunkBytes + 7} {
		data := bytes.Repeat([]byte{byte(size), 7, 9}, size/3+1)[:size]
		id := ids.Of(data)
		for _, want := range []store.Stored{store.StoredNew, store.StoredExisting} {
			if got, err := c.Put(within(t, 5*time.Second), call("op"), id, bytes.NewReader(data)); err != nil || got != want {
				t.Fatalf("put of %d bytes: %v, %v; want %v", size, got, err, want)
			}
		}
		if got, err := c.Get(within(t, 5*time.Second), call("op"), id); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("get of %d bytes: %d bytes, %v", size, len(got), err)
		}
	}
}

func TestEveryOperationKeepsItsAnswer(t *testing.T) {
	s := openStore(t, io.Discard)
	c, _ := connect(t, s)
	ctx := within(t, 5*time.Second)
	m, data := manifest("Mar"), []byte("a segment")
	track := put(t, c, m)
	put(t, c, manifest("Sol"))
	seg := put(t, c, data)
	orig := ids.Of([]byte("orig-Mar"))
	recording := objects.Tombstone{TrackID: track, Original: orig, Reason: "sin licencia"}
	only := objects.Tombstone{TrackID: track, Reason: "título mal escrito"}
	put(t, c, objects.EncodeTombstone(recording))
	put(t, c, objects.EncodeTombstone(only))

	ts, err := c.as(t, identity.Listener).Tombstones(ctx, call("op"), track, orig)
	if err != nil || len(ts) != 2 || (ts[0] != recording && ts[1] != recording) || (ts[0] != only && ts[1] != only) {
		t.Fatalf("tombstones: %+v, %v", ts, err)
	}
	res, err := c.as(t, identity.Listener).Search(ctx, call("op"), "mar")
	if err != nil || len(res.Manifests) != 1 || res.Manifests[0].TrackID != track || len(res.Tombstoned) != 2 {
		t.Fatalf("search: %+v, %v", res, err)
	}
	sv, err := c.Survey(ctx, call("op"))
	if err != nil || len(sv.Inventory) != 5 || len(sv.Manifests) != 2 || len(sv.Tombstoned) != 2 {
		t.Fatalf("survey: %+v, %v", sv, err)
	}
	inv, err := c.Inventory(ctx, call("op"))
	kinds := map[store.Kind]int{}
	for _, i := range inv {
		kinds[i.Kind]++
		if i.ID == seg && i.Bytes != int64(len(data)) {
			t.Errorf("wrong size: %+v", i)
		}
	}
	if err != nil || kinds[store.KindData] != 1 || kinds[store.KindManifest] != 2 || kinds[store.KindTombstone] != 2 {
		t.Fatalf("inventory: %v, %v", kinds, err)
	}
	info, err := c.Handshake(ctx, call("op"))
	if err != nil || info.Store != "store-1" || info.Incarnation != 1 || info.StartID == "" || info.Objects != 5 {
		t.Fatalf("handshake: %+v, %v", info, err)
	}
}

func TestSurveyLargerThanOneMessage(t *testing.T) {
	const n = 60_000 // about 5 MB, over the 4 MiB limit of one message
	b := &fake{survey: func(context.Context) (store.Survey, error) {
		sv := store.Survey{Inventory: make([]store.InventoryItem, n)}
		for i := range sv.Inventory {
			sv.Inventory[i] = store.InventoryItem{ID: fmt.Sprintf("%064d", i), Bytes: 1, Kind: store.KindData}
		}
		return sv, nil
	}}
	c, _ := connect(t, b)
	sv, err := c.Survey(within(t, 10*time.Second), call("op"))
	if err != nil || len(sv.Inventory) != n || sv.Inventory[n-1].ID != fmt.Sprintf("%064d", n-1) {
		t.Fatalf("%d items, %v", len(sv.Inventory), err)
	}
}

func TestErrorsKeepTheirClassAndFields(t *testing.T) {
	var next error
	c, _ := connect(t, &fake{survey: func(context.Context) (store.Survey, error) { return store.Survey{}, next }})
	for class := range classCodes {
		sent := &dtnerr.Error{Class: class, Message: "ñ 50%", OpID: "op-9", Withdrawn: true, Saturated: class == dtnerr.ClassUnavailable}
		next = sent
		_, err := c.Survey(within(t, 5*time.Second), call("op-9"))
		var got *dtnerr.Error
		if !errors.As(err, &got) || *got != *sent {
			t.Errorf("sent %+v, got %+v", sent, err)
		}
	}
}

func TestStoreErrorsArriveWithTheirClass(t *testing.T) {
	c, _ := connect(t, openStore(t, io.Discard))
	ctx := within(t, 5*time.Second)
	_, err := c.Get(ctx, call("op"), ids.Of([]byte("missing")))
	wantClass(t, err, dtnerr.ClassNotFound)
	_, err = c.Get(ctx, call("op"), "nonsense")
	wantClass(t, err, dtnerr.ClassInvalid)
	big := bytes.Repeat([]byte("x"), 3*store.ChunkBytes)
	_, err = c.Put(ctx, call("op"), ids.Of([]byte("something else")), bytes.NewReader(big))
	wantClass(t, err, dtnerr.ClassInvalid)
}

func TestTheStoreLogsTheCallersOperation(t *testing.T) {
	var logs bytes.Buffer
	s := openStore(t, &logs)
	c, g := connect(t, s)
	c.Get(within(t, 5*time.Second), Call{OpID: "op-42", Attempt: 3, Priority: store.Background}, ids.Of([]byte("x")))
	g.GracefulStop()
	for _, want := range []string{`"op_id":"op-42"`, `"attempt":3`, `"priority":"background"`, `"result":"NotFound"`, `"incarnation":1`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no %s in the log:\n%s", want, &logs)
		}
	}
}

// ---------------------------------------------------------------------------
// Who is at the other end

func TestAStoreRefusesRequestsMeantForAnother(t *testing.T) {
	_, addr := serve(t, openStore(t, io.Discard), "127.0.0.1:0")
	for what, c := range map[string]*Conn{
		"certificate": dial(t, "store-2", addr, params),
		"S":           dial(t, "store-1", addr, Params{NumStores: 6, Replicas: 3}),
		"N":           dial(t, "store-1", addr, Params{NumStores: 5, Replicas: 2}),
	} {
		ctx := within(t, 5*time.Second)
		data := []byte("data")
		_, err := c.Put(ctx, call("op"), ids.Of(data), bytes.NewReader(data))
		wantClass(t, err, dtnerr.ClassUnavailable)
		var mismatch *MismatchError
		if _, err := c.Handshake(ctx, call("op")); !errors.As(err, &mismatch) || !strings.Contains(err.Error(), what) {
			t.Errorf("%s: handshake gave %v", what, err)
		}
	}
	right := dial(t, "store-1", addr, params)
	if info, err := right.Handshake(within(t, 5*time.Second), call("op")); err != nil || info.Objects != 0 {
		t.Fatalf("a refused put left something behind: %+v, %v", info, err)
	}
}

func TestRequestsNeedADeadlineAndAnOperation(t *testing.T) {
	c, _ := connect(t, openStore(t, io.Discard))
	_, err := c.Survey(context.Background(), call("op"))
	wantClass(t, err, dtnerr.ClassInvalid)
	_, err = c.Survey(within(t, 5*time.Second), Call{})
	wantClass(t, err, dtnerr.ClassInvalid)
	// The store checks it too, whatever the caller's code does.
	_, err = c.api.Ping(call("op").outgoing(context.Background(), "store-1", params), &dtnv1.PingRequest{})
	wantClass(t, fromStatus(err, "store-1", "op"), dtnerr.ClassInvalid)
}

// ---------------------------------------------------------------------------
// gRPC behaviour the design relies on

// fake is a store whose survey does what the test says.
type fake struct {
	Backend
	survey func(context.Context) (store.Survey, error)
}

func (*fake) Name() string { return "store-1" }
func (f *fake) Survey(ctx context.Context, _ store.Priority, _ string) (store.Survey, error) {
	return f.survey(ctx)
}

// hanging returns a store that never answers, and what it sees: a value on
// started when a request arrives and its context's error when it ends.
func hanging() (b *fake, started chan struct{}, ended chan error) {
	started, ended = make(chan struct{}, 1), make(chan error, 1)
	return &fake{survey: func(ctx context.Context) (store.Survey, error) {
		started <- struct{}{}
		<-ctx.Done()
		ended <- ctx.Err()
		return store.Survey{}, ctx.Err()
	}}, started, ended
}

func TestCancellingReachesTheStore(t *testing.T) {
	b, started, ended := hanging()
	c, _ := connect(t, b)
	ctx, cancel := context.WithCancel(within(t, 30*time.Second))
	go func() { <-started; cancel() }()
	_, err := c.Survey(ctx, call("op"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the store is still working for a caller that left")
	}
}

func TestAnExpiredDeadlineEndsBothSides(t *testing.T) {
	b, _, ended := hanging()
	c, _ := connect(t, b)
	begin := time.Now()
	_, err := c.Survey(within(t, 200*time.Millisecond), call("op"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	if d := time.Since(begin); d > 2*time.Second {
		t.Fatalf("the caller waited %v", d)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the store is still working past the deadline")
	}
}

func TestAStoreThatDiesMidRequestGivesUnavailableAtOnce(t *testing.T) {
	b, started, _ := hanging()
	c, g := connect(t, b)
	go func() { <-started; g.Stop() }()
	begin := time.Now()
	_, err := c.Survey(within(t, 30*time.Second), call("op"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	if d := time.Since(begin); d > 5*time.Second {
		t.Fatalf("noticed only after %v", d)
	}
}

func TestAFailedRequestIsNotRepeated(t *testing.T) {
	var arrived atomic.Int32
	c, _ := connect(t, &fake{survey: func(context.Context) (store.Survey, error) {
		arrived.Add(1)
		return store.Survey{}, dtnerr.Unavailable("no")
	}})
	_, err := c.Survey(within(t, 5*time.Second), call("op"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	time.Sleep(300 * time.Millisecond)
	if n := arrived.Load(); n != 1 {
		t.Fatalf("one request arrived %d times", n)
	}
}

func TestAStoppedStoreFailsFastAndIsUsableSoonAfterItReturns(t *testing.T) {
	s := openStore(t, io.Discard)
	c, g := connect(t, s)
	addr := strings.TrimPrefix(c.cc.Target(), "passthrough:///")
	if _, err := c.Handshake(within(t, 5*time.Second), call("op")); err != nil {
		t.Fatal(err)
	}
	g.Stop()
	time.Sleep(2 * time.Second) // long enough for gRPC to have backed off
	begin := time.Now()
	_, err := c.Ping(within(t, 10*time.Second), call("op"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	if d := time.Since(begin); d > 3*time.Second {
		t.Errorf("a refused connection took %v to report", d)
	}
	serve(t, s, addr)
	for begin = time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if _, err := c.Ping(within(t, time.Second), call("op")); err == nil {
			break
		}
		if time.Since(begin) > 3*time.Second {
			t.Fatal("not usable 3 s after it returned")
		}
	}
}

func TestAnAddressThatAcceptsButNeverAnswersCostsOneDeadline(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0") // the kernel accepts for it
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	c := dial(t, "store-1", lis.Addr().String(), params)
	begin := time.Now()
	_, err = c.Ping(within(t, 300*time.Millisecond), call("op"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	if d := time.Since(begin); d > 2*time.Second {
		t.Fatalf("waited %v", d)
	}
}

func TestAProxyInTheEnvironmentIsIgnored(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	c, _ := connect(t, openStore(t, io.Discard))
	if _, err := c.Handshake(within(t, 5*time.Second), call("op")); err != nil {
		t.Fatal(err)
	}
}

func TestStatsTravelWhole(t *testing.T) {
	st := openStore(t, io.Discard)
	c, _ := connect(t, st)
	put(t, c, []byte("data"))
	st.RecordRepair(store.RepairStats{Rounds: 1, Copied: 2, CopiedBytes: 3, Failed: 4, Unused: 5, Extra: 6, Pending: 7})
	want, err := st.Stats(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.as(t, identity.Admin).Stats(within(t, 5*time.Second), call("op"))
	if err != nil {
		t.Fatal(err)
	}
	want.Uptime, got.Uptime = 0, 0
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
