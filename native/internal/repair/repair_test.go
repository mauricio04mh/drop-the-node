package repair

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcluster"
)

var params = rpc.Params{NumStores: testcluster.NumStores, Replicas: testcluster.Replicas}

func quick() Config {
	return Config{
		Interval: 100 * time.Millisecond, ProbeInterval: 30 * time.Millisecond, StoreLost: 400 * time.Millisecond,
		Grace: time.Hour, Timeout: 300 * time.Millisecond, MinWriteRate: 10e6, Parallel: 2,
	}
}

// healthy is for the tests where every store answers: with a long timeout, a
// busy machine does not make one look silent.
func healthy() Config {
	cfg := quick()
	cfg.Timeout = 10 * time.Second
	return cfg
}

type fixture struct {
	*testcluster.Cluster
	t   *testing.T
	cfg Config
}

func setup(t *testing.T, cfg Config) fixture {
	return fixture{testcluster.New(t), t, cfg}
}

// repairer of a running store; a restarted store needs a new one.
func (f fixture) repairer(name string) *Repairer {
	f.t.Helper()
	r, err := New(f.Store(name), f.Members, params, testcerts.For(f.t, identity.Store, name), f.cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(r.Close)
	return r
}

// run starts the repair of a store; the result ends it.
func (f fixture) run(name string) (stop func()) {
	r := f.repairer(name)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	f.t.Cleanup(stop)
	return stop
}

func (f fixture) put(data []byte, stores ...string) string {
	f.t.Helper()
	for _, name := range stores {
		if _, err := f.Store(name).Put(f.t.Context(), store.Foreground, "test", ids.Of(data), data); err != nil {
			f.t.Fatal(err)
		}
	}
	return ids.Of(data)
}

// track stores one track, each object in its first three stores, and returns
// its ids, the manifest first.
func (f fixture) track() []string {
	audio := [][]byte{[]byte("original"), []byte("init"), bytes.Repeat([]byte("segment"), 400_000)}
	m := objects.MakeManifest(objects.Metadata{Title: "T", Artist: "A", License: "CC0-1.0"}, ids.Of(audio[1]), ids.Of(audio[0]),
		[]objects.Segment{{ID: ids.Of(audio[2]), DurationMS: 2000}})
	var out []string
	for _, data := range append([][]byte{objects.EncodeManifest(m)}, audio...) {
		out = append(out, f.put(data, f.home(ids.Of(data))...))
	}
	return out
}

func (f fixture) home(id string) []string {
	return placement.Order(id, f.Members.Names())[:testcluster.Replicas]
}

func (f fixture) eventually(what string, ok func() bool) {
	f.t.Helper()
	for limit := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(limit) {
			f.t.Fatalf("never: %s", what)
		}
	}
}

func sorted(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }

func TestLostReplicasComeBackWithTwoStoresDown(t *testing.T) {
	t.Parallel()
	f := setup(t, quick())
	objs := f.track()
	order := placement.Order(objs[0], f.Members.Names())
	stops := map[string]func(){}
	for _, name := range f.Members.Names() {
		stops[name] = f.run(name)
	}
	time.Sleep(300 * time.Millisecond) // every one has seen the rest
	if n := f.Objects(); n != 12 {
		t.Fatalf("%d copies before any failure, want 12", n)
	}
	for _, name := range order[:2] {
		stops[name]()
		f.Stop(name)
	}
	live := order[2:]
	for _, id := range objs {
		f.eventually(id+" in the three that live", func() bool {
			h := f.Holders(id)
			return !slices.ContainsFunc(live, func(name string) bool { return !slices.Contains(h, name) })
		})
	}
	if s, err := f.Store(live[0]).Stats(t.Context(), ""); err != nil || s.Repair.Rounds == 0 {
		t.Errorf("%+v, %v", s.Repair, err)
	}
}

func TestAShortAbsenceCausesNoCopies(t *testing.T) {
	t.Parallel()
	cfg := quick()
	cfg.StoreLost = time.Hour
	f := setup(t, cfg)
	objs := f.track()
	home := f.home(objs[0])
	r := f.repairer(home[1])
	if _, err := r.Round(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	f.Freeze(home[0])
	r.Probe(t.Context())
	report, err := r.Round(t.Context(), "test")
	if err != nil || report.Copied != 0 || !slices.Equal(report.Silent, home[:1]) || len(report.Lost) != 0 {
		t.Errorf("%+v, %v", report, err)
	}
	// One that has just started never saw the frozen store, and does not
	// copy everything either.
	late := f.repairer(home[1])
	late.Probe(t.Context())
	if report, err := late.Round(t.Context(), "test"); err != nil || report.Copied != 0 {
		t.Errorf("%+v, %v", report, err)
	}
	if f.Objects() != 12 {
		t.Errorf("%d copies", f.Objects())
	}
}

func TestAStoreThatReturnsGetsWhatItMissed(t *testing.T) {
	t.Parallel()
	f := setup(t, quick())
	tomb := objects.EncodeTombstone(objects.Tombstone{Reason: "r", TrackID: ids.Of([]byte("t")), Original: ids.Of([]byte("o"))})
	f.Stop("store-5")
	id := f.put(tomb, "store-1", "store-2", "store-3", "store-4")
	for _, name := range []string{"store-1", "store-2", "store-3", "store-4"} {
		f.run(name)
	}
	time.Sleep(200 * time.Millisecond)
	f.Start("store-5")
	f.eventually("the tombstone in the store that was down", func() bool { return len(f.Holders(id)) == 5 })
}

// The store is back before anyone misses it, and counts its starts from 1
// again. The next periodic round is far away: only noticing it helps. If a
// probe does fall while it is down, it is noticed as one that came back.
func TestADiskLostBetweenTwoProbesIsNoticed(t *testing.T) {
	t.Parallel()
	cfg := quick()
	cfg.Interval = time.Hour
	cfg.Timeout = 10 * time.Second // a busy machine must not look like a silent store
	f := setup(t, cfg)
	id := f.put([]byte("audio"), f.home(ids.Of([]byte("audio")))...)
	lost, r := f.home(id)[1], f.repairer(f.home(id)[0])
	r.Probe(t.Context())
	select {
	case why := <-r.trigger:
		t.Fatalf("a round for nothing: %s", why)
	default:
	}
	f.LoseDisk(lost)
	f.eventually("a round because the store restarted", func() bool {
		r.Probe(t.Context())
		select {
		case why := <-r.trigger:
			return why == "store restarted" || why == "store back"
		default:
			return false
		}
	})
}

func TestEachObjectIsCopiedByOneStore(t *testing.T) {
	t.Parallel()
	f := setup(t, healthy())
	data := objects.EncodeTombstone(objects.Tombstone{Reason: "r", TrackID: ids.Of([]byte("t")), Original: ids.Of([]byte("o"))})
	id := ids.Of(data)
	order := placement.Order(id, f.Members.Names())
	f.put(data, order[1], order[3], order[4])
	for i, name := range order {
		report, err := f.repairer(name).Round(t.Context(), "test")
		if err != nil {
			t.Fatal(err)
		}
		// Asked in order: the first has none and the second makes both.
		if want := map[int]int{1: 2}[i]; report.Copied != want {
			t.Errorf("%s copied %d, want %d", name, report.Copied, want)
		}
	}
	if len(f.Holders(id)) != 5 {
		t.Errorf("holders %v", f.Holders(id))
	}
}

// The store that has to make a copy is alive and answers, but its repair never
// gets to do it, as behind a slow network: another holder does.
func TestAnotherHolderMakesACopyThatStaysMissing(t *testing.T) {
	t.Parallel()
	f := setup(t, healthy())
	tomb := objects.EncodeTombstone(objects.Tombstone{Reason: "r", TrackID: ids.Of([]byte("t"))})
	order := placement.Order(ids.Of(tomb), f.Members.Names())
	id := f.put(tomb, order[0], order[1]) // order[0] runs no repair
	second := f.repairer(order[1])
	if r, err := second.Round(t.Context(), "test"); err != nil || r.Copied != 0 {
		t.Fatalf("it did not wait for its turn: %+v, %v", r, err)
	}
	time.Sleep(reliefRounds*f.cfg.Interval + 10*time.Millisecond)
	if r, err := second.Round(t.Context(), "test"); err != nil || r.Copied != 3 || r.Relieved != 3 {
		t.Fatalf("it did not help: %+v, %v", r, err)
	}
	if got := f.Holders(id); len(got) != 5 {
		t.Errorf("only in %v", got)
	}
	if r, err := second.Round(t.Context(), "test"); err != nil || r.Copied != 0 || len(second.short) != 0 {
		t.Errorf("it goes on: %+v, %v, %v", r, second.short, err)
	}
}

func TestADamagedCopyIsNotSpread(t *testing.T) {
	t.Parallel()
	f := setup(t, healthy())
	id := f.track()[3]
	order := placement.Order(id, f.Members.Names())
	f.Corrupt(order[0], id)
	if err := deleteCopy(f, order[1], id); err != nil {
		t.Fatal(err)
	}
	// The responsible store finds that its copy is damaged...
	first, _ := f.repairer(order[0]).Round(t.Context(), "test")
	if first.Copied != 0 || first.Failed != 1 {
		t.Errorf("%+v", first)
	}
	// ... and the next one takes over.
	if second, err := f.repairer(order[2]).Round(t.Context(), "test"); err != nil || second.Copied != 2 {
		t.Errorf("%+v, %v", second, err)
	}
	if h := f.Holders(id); !slices.Equal(h, sorted(order[:3])) {
		t.Errorf("holders %v", h)
	}
	if got, err := f.Store(order[0]).Get(t.Context(), store.Foreground, "test", id); err != nil || ids.Of(got) != id {
		t.Errorf("the restored copy: %v", err)
	}
}

func deleteCopy(f fixture, name, id string) error {
	time.Sleep(2 * time.Millisecond)
	_, err := f.Store(name).DeleteIfOlder(context.Background(), store.Background, "test", id, time.Millisecond)
	return err
}

func TestASaturatedStoreIsAskedAgain(t *testing.T) {
	t.Parallel()
	f := setup(t, healthy())
	id := f.track()[1]
	order := placement.Order(id, f.Members.Names())
	if err := deleteCopy(f, order[1], id); err != nil {
		t.Fatal(err)
	}
	f.Saturate(order[1], 3)
	report, err := f.repairer(order[0]).Round(t.Context(), "test")
	if err != nil || len(report.Silent) != 0 || len(f.Holders(id)) != 3 {
		t.Errorf("%+v, %v, holders %v", report, err, f.Holders(id))
	}
}

func TestCollectionRemovesOnlyWhatNobodyUses(t *testing.T) {
	t.Parallel()
	cfg := quick()
	cfg.Grace = 50 * time.Millisecond
	f := setup(t, cfg)
	objs := f.track()
	garbage := []byte("left by an upload that never finished")
	g := f.put(garbage, f.home(ids.Of(garbage))...)
	order := placement.Order(objs[3], f.Members.Names())
	f.put(bytes.Repeat([]byte("segment"), 400_000), order[4]) // one copy too many
	time.Sleep(100 * time.Millisecond)

	everyone := func() (unused, extra int) {
		for _, name := range f.Members.Names() {
			report, err := f.repairer(name).Round(t.Context(), "test")
			if err != nil {
				t.Fatal(err)
			}
			unused, extra = unused+report.Unused, extra+report.Extra
		}
		return unused, extra
	}
	// With one store silent nothing can be known to be unused.
	f.Freeze(order[0])
	for _, name := range order[1:] {
		if r, err := f.repairer(name).Round(t.Context(), "test"); err != nil || r.Unused+r.Extra != 0 {
			t.Errorf("%+v, %v", r, err)
		}
	}
	f.Delay(order[0], 0)

	time.Sleep(100 * time.Millisecond)
	if unused, extra := everyone(); unused != 3 || extra != 1 {
		t.Errorf("%d unused and %d extra copies removed, want 3 and 1", unused, extra)
	}
	if len(f.Holders(g)) != 0 {
		t.Error("the garbage is still there")
	}
	for _, id := range objs {
		if h := f.Holders(id); !slices.Equal(h, sorted(f.home(id))) {
			t.Errorf("%s in %v", id, h)
		}
	}
}
