package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcluster"
)

func within(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func connect(t *testing.T, stores *testcluster.Cluster, env map[string]string) *Cluster {
	t.Helper()
	c, _, err := Connect(within(t, 5*time.Second), stores.Config(env), stores.Members, testcerts.For(t, identity.Uploader, "ana"), "connect", testLog(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func setup(t *testing.T, env map[string]string) (*Cluster, *testcluster.Cluster) {
	stores := testcluster.New(t)
	return connect(t, stores, env), stores
}

func put(t *testing.T, c *Cluster, text string) (Object, []string) {
	t.Helper()
	obj := Bytes([]byte(text))
	if err := c.Put(within(t, 10*time.Second), "op-put", obj); err != nil {
		t.Fatal(err)
	}
	return obj, placement.Order(obj.ID, c.names)
}

func wantClass(t *testing.T, err error, class dtnerr.Class) {
	t.Helper()
	if dtnerr.ClassOf(err) != class {
		t.Fatalf("got %v, want %s", err, class)
	}
	var e *dtnerr.Error
	if errors.As(err, &e) && e.OpID == "" {
		t.Errorf("%v has no op_id", err)
	}
}

func sorted(names []string) []string { return slices.Sorted(slices.Values(names)) }

// ---------------------------------------------------------------------------
// Writes

func TestPutPlacesNReplicasOnTheFirstStoresOfTheOrder(t *testing.T) {
	c, stores := setup(t, nil)
	obj, order := put(t, c, "segment")
	if got := stores.Holders(obj.ID); !slices.Equal(got, sorted(order[:3])) {
		t.Errorf("copies in %v, order %v", got, order)
	}
}

func TestPutReplacesDeadStores(t *testing.T) {
	c, stores := setup(t, nil)
	obj := Bytes([]byte("survives two failures"))
	order := placement.Order(obj.ID, c.names)
	stores.Stop(order[0], order[1])
	if err := c.Put(within(t, 10*time.Second), "op", obj); err != nil {
		t.Fatal(err)
	}
	if got := stores.Holders(obj.ID); !slices.Equal(got, sorted(order[2:])) {
		t.Errorf("copies in %v, order %v", got, order)
	}
	if got, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil || string(got) != "survives two failures" {
		t.Errorf("get: %q, %v", got, err)
	}
}

func TestPutReplacesAFrozenStoreAfterItsWriteTimeout(t *testing.T) {
	c, stores := setup(t, nil)
	obj := Bytes([]byte("one store hangs"))
	order := placement.Order(obj.ID, c.names)
	stores.Freeze(order[1])
	started := time.Now()
	if err := c.Put(within(t, 30*time.Second), "op", obj); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("took %v", took)
	}
	if got, want := stores.Holders(obj.ID), sorted([]string{order[0], order[2], order[3]}); !slices.Equal(got, want) {
		t.Errorf("copies in %v, want %v", got, want)
	}
	if !c.detector.IsSuspect(order[1]) {
		t.Error("the frozen store is not suspect")
	}
}

func TestPutRetriesASaturatedStoreInPlace(t *testing.T) {
	c, stores := setup(t, nil)
	obj := Bytes([]byte("busy"))
	order := placement.Order(obj.ID, c.names)
	stores.Saturate(order[0], 3)
	if err := c.Put(within(t, 10*time.Second), "op", obj); err != nil {
		t.Fatal(err)
	}
	if got := stores.Holders(obj.ID); !slices.Equal(got, sorted(order[:3])) {
		t.Errorf("copies in %v, order %v", got, order)
	}
	if c.detector.IsSuspect(order[0]) {
		t.Error("saturation made a store suspect")
	}
}

func TestPutWithFewerThanNStoresIsUnavailable(t *testing.T) {
	c, stores := setup(t, nil)
	stores.Stop("store-1", "store-2", "store-3")
	wantClass(t, c.Put(within(t, 10*time.Second), "op", Bytes([]byte("x"))), dtnerr.ClassUnavailable)
}

func TestPutHonoursTheDeadlineOfTheOperation(t *testing.T) {
	c, stores := setup(t, nil)
	for _, s := range []string{"store-1", "store-2", "store-3"} {
		stores.Freeze(s)
	}
	started := time.Now()
	wantClass(t, c.Put(within(t, 300*time.Millisecond), "op", Bytes([]byte("x"))), dtnerr.ClassUnavailable)
	if took := time.Since(started); took > time.Second {
		t.Errorf("took %v", took)
	}
}

func TestAFileIsReadOncePerCopyAndCheckedByTheStore(t *testing.T) {
	c, stores := setup(t, nil)
	data := bytes.Repeat([]byte("audio"), 700_000)
	path := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	obj := File(path, ids.Of(data), int64(len(data)))
	if err := c.Put(within(t, 10*time.Second), "op", obj); err != nil {
		t.Fatal(err)
	}
	wantClass(t, c.Put(within(t, 5*time.Second), "op", File(path, ids.Of([]byte("other")), obj.Size)), dtnerr.ClassInvalid)
	wantClass(t, c.Put(within(t, 5*time.Second), "op", File(path+"-gone", obj.ID, obj.Size)), dtnerr.ClassUnavailable)
	for _, s := range c.names {
		if c.detector.IsSuspect(s) {
			t.Errorf("a local failure made %s suspect", s)
		}
	}
	if len(stores.Holders(obj.ID)) != 3 {
		t.Errorf("copies in %v", stores.Holders(obj.ID))
	}
	if got, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
}

func TestPutEverywhereReachesEveryStoreThatAnswers(t *testing.T) {
	c, stores := setup(t, nil)
	stores.Saturate("store-2", 2)
	obj := Bytes([]byte("tombstone"))
	if err := c.PutEverywhere(within(t, 10*time.Second), "op", obj); err != nil {
		t.Fatal(err)
	}
	if got := stores.Holders(obj.ID); len(got) != 5 {
		t.Errorf("copies in %v", got)
	}
	stores.Stop("store-1")
	stores.Freeze("store-2")
	obj = Bytes([]byte("another"))
	if err := c.PutEverywhere(within(t, 10*time.Second), "op", obj); err != nil {
		t.Fatal(err)
	}
	if got := stores.Holders(obj.ID); !slices.Equal(got, []string{"store-3", "store-4", "store-5"}) {
		t.Errorf("copies in %v", got)
	}
	stores.Stop("store-3")
	wantClass(t, c.PutEverywhere(within(t, time.Second), "op", Bytes([]byte("no"))), dtnerr.ClassUnavailable)
}

// ---------------------------------------------------------------------------
// Reads

func TestReadsSpreadOverTheReplicas(t *testing.T) {
	c, stores := setup(t, map[string]string{"DTN_HEDGE_DELAY_MS": "2000"})
	obj, order := put(t, c, "a popular segment")
	for _, s := range order[:3] {
		stores.Delay(s, 100*time.Millisecond)
	}
	var wg sync.WaitGroup
	for range 9 {
		wg.Go(func() {
			if _, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i, s := range order {
		want := 3
		if i >= 3 {
			want = 0
		}
		if got := stores.Calls(s, "get"); got != want {
			t.Errorf("%s, number %d of the order, served %d reads, want %d", s, i+1, got, want)
		}
	}
}

func TestASlowStoreIsHedgedAndTheReadIsTraced(t *testing.T) {
	c, stores := setup(t, nil)
	obj, order := put(t, c, "segment")
	if _, trace, err := c.GetTraced(within(t, 5*time.Second), "op", obj.ID); err != nil || trace != (ReadTrace{order[0], order[0], ""}) {
		t.Fatalf("%+v, %v", trace, err)
	}
	stores.Delay(order[0], 150*time.Millisecond)
	started := time.Now()
	_, trace, err := c.GetTraced(within(t, 5*time.Second), "op", obj.ID)
	if err != nil || trace != (ReadTrace{order[1], order[0], "hedged"}) {
		t.Fatalf("%+v, %v", trace, err)
	}
	if took := time.Since(started); took > 120*time.Millisecond {
		t.Errorf("took %v: it waited for the slow store", took)
	}
	if c.detector.IsSuspect(order[0]) {
		t.Error("slower than the hedge delay is not a failure")
	}
}

// The hedge wins long before the frozen store's timeout, so the read must not
// be what decides: the loser is waited for.
func TestAFrozenStoreThatLosesAHedgeEndsUpSuspect(t *testing.T) {
	c, stores := setup(t, nil)
	obj, order := put(t, c, "segment")
	get := func() time.Duration {
		started := time.Now()
		if _, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil {
			t.Fatal(err)
		}
		return time.Since(started)
	}
	get()
	stores.Freeze(order[0])
	if took := get(); took > 150*time.Millisecond {
		t.Errorf("took %v: it waited for the frozen store", took)
	}
	asked := stores.Calls(order[0], "get")
	get() // the request still out keeps the next read away
	if got := stores.Calls(order[0], "get"); got != asked {
		t.Errorf("the frozen store was asked %d more times", got-asked)
	}
	for limit := time.Now().Add(time.Second); !c.detector.IsSuspect(order[0]); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("it was never suspected")
		}
	}
}

func TestASlowLoserThatAnswersInTimeIsNotSuspect(t *testing.T) {
	c, stores := setup(t, nil)
	obj, order := put(t, c, "segment")
	if _, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
	stores.Delay(order[0], 80*time.Millisecond)
	if _, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if c.detector.IsSuspect(order[0]) {
		t.Error("it answered within its timeout")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.inFlight[order[0]]; n != 0 {
		t.Errorf("%d requests still counted", n)
	}
}

func TestALoserCutByTheDeadlineOfTheOperationIsNotSuspect(t *testing.T) {
	c, stores := setup(t, nil)
	obj, order := put(t, c, "segment")
	if _, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
	stores.Freeze(order[0])
	if _, err := c.Get(within(t, 100*time.Millisecond), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if c.detector.IsSuspect(order[0]) {
		t.Error("it had not used up its timeout")
	}
}

func TestCloseDoesNotWaitForAHungLoser(t *testing.T) {
	stores := testcluster.New(t)
	c, _, err := Connect(within(t, 5*time.Second), stores.Config(map[string]string{"DTN_HEDGE_DELAY_MS": "0"}), stores.Members, testcerts.For(t, identity.Uploader, "ana"), "op", testLog(t))
	if err != nil {
		t.Fatal(err)
	}
	obj, order := put(t, c, "segment")
	stores.Freeze(order[0])
	c.detector.Readmit(order[0])
	if _, err := c.Get(within(t, 30*time.Second), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	c.Close()
	if took := time.Since(started); took > time.Second {
		t.Errorf("Close took %v", took)
	}
}

func TestWithoutBudgetAReadIsNotHedgedButStillMovesOn(t *testing.T) {
	c, stores := setup(t, map[string]string{"DTN_RETRY_BUDGET": "0"})
	obj, order := put(t, c, "segment")
	for range budgetFloor {
		c.budget.spent()
	}
	stores.Freeze(order[0])
	started := time.Now()
	if _, err := c.Get(within(t, 10*time.Second), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took < 200*time.Millisecond || took > 3*time.Second {
		t.Errorf("took %v: it had to wait for the timeout, and no longer", took)
	}
	// A failure is no reason to give up either.
	stores.Stop(order[1])
	if _, err := c.Get(within(t, 10*time.Second), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
}

func TestTheTraceSaysWhyTheSourceChanged(t *testing.T) {
	c, stores := setup(t, nil)
	obj, order := put(t, c, "segment")
	stores.Corrupt(order[0], obj.ID)
	_, trace, err := c.GetTraced(within(t, 5*time.Second), "op", obj.ID)
	if err != nil || trace != (ReadTrace{order[1], order[0], "corrupt"}) {
		t.Errorf("%+v, %v", trace, err)
	}
	_, trace, err = c.GetTraced(within(t, 5*time.Second), "op", obj.ID)
	if err != nil || trace != (ReadTrace{order[1], order[0], "suspect"}) {
		t.Errorf("%+v, %v", trace, err)
	}
	c.detector.Readmit(order[0])
	stores.Stop(order[0])
	_, trace, err = c.GetTraced(within(t, 5*time.Second), "op", obj.ID)
	if err != nil || trace != (ReadTrace{order[1], order[0], "error"}) {
		t.Errorf("%+v, %v", trace, err)
	}
}

func TestReadRetriesWhenEveryReplicaIsSaturated(t *testing.T) {
	c, stores := setup(t, nil)
	obj, order := put(t, c, "segment")
	for _, s := range order {
		stores.Saturate(s, 1)
	}
	if _, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil {
		t.Fatal(err)
	}
}

func TestAbsenceIsOnlyClaimedWhenItIsCertain(t *testing.T) {
	c, stores := setup(t, nil)
	never := ids.Of([]byte("never stored"))
	get := func() error {
		_, err := c.Get(within(t, 10*time.Second), "op", never)
		return err
	}
	wantClass(t, get(), dtnerr.ClassNotFound)
	stores.Stop("store-1")
	// A frozen store must not hold the answer until the deadline.
	stores.Freeze("store-2")
	started := time.Now()
	wantClass(t, get(), dtnerr.ClassNotFound)
	if took := time.Since(started); took > 4*time.Second {
		t.Errorf("took %v", took)
	}
	stores.Stop("store-3")
	_, err := c.Get(within(t, time.Second), "op", never)
	wantClass(t, err, dtnerr.ClassUnavailable)
	_, err = c.Get(within(t, time.Second), "op", "nonsense")
	wantClass(t, err, dtnerr.ClassInvalid)
}

// ---------------------------------------------------------------------------
// Asking everyone

func TestScatterReportsWhoDidNotAnswer(t *testing.T) {
	c, stores := setup(t, nil)
	stores.Stop("store-1")
	stores.Freeze("store-2")
	stores.Saturate("store-3", 2)
	started := time.Now()
	answers, unreachable, err := c.Search(within(t, time.Second), "op", "")
	if err != nil || len(answers) != 3 || !slices.Equal(unreachable, []string{"store-1", "store-2"}) {
		t.Errorf("%d answers, unreachable %v, %v", len(answers), unreachable, err)
	}
	if took := time.Since(started); took > 1500*time.Millisecond {
		t.Errorf("took %v", took)
	}
}

// ---------------------------------------------------------------------------
// Suspicion and connection

func TestAStoreThatComesBackIsReadmitted(t *testing.T) {
	c, stores := setup(t, map[string]string{"DTN_TIMEOUT_MAX_MS": "300"})
	obj, order := put(t, c, "segment")
	stores.Stop(order[0])
	if _, err := c.Get(within(t, 5*time.Second), "op", obj.ID); err != nil || !c.detector.IsSuspect(order[0]) {
		t.Fatalf("suspect %v, %v", c.detector.IsSuspect(order[0]), err)
	}
	stores.Start(order[0])
	for limit := time.Now().Add(5 * time.Second); c.detector.IsSuspect(order[0]); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("it is still suspect")
		}
	}
}

func TestConnectSparesTheFirstOperationTheDeadStores(t *testing.T) {
	stores := testcluster.New(t)
	stores.Stop("store-1")
	stores.Freeze("store-2")
	started := time.Now()
	c, reachable, err := Connect(within(t, 5*time.Second), stores.Config(nil), stores.Members, testcerts.For(t, identity.Uploader, "ana"), "op", testLog(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if took := time.Since(started); took > time.Second {
		t.Errorf("a frozen store delayed the connection %v", took)
	}
	if reachable != 3 || !c.detector.IsSuspect("store-1") || !c.detector.IsSuspect("store-2") || c.detector.IsSuspect("store-3") {
		t.Errorf("%d reachable", reachable)
	}
}

func TestConnectRefusesStoresWithOtherParameters(t *testing.T) {
	stores := testcluster.New(t)
	_, _, err := Connect(within(t, 5*time.Second), stores.Config(map[string]string{"DTN_REPLICAS": "2"}), stores.Members, testcerts.For(t, identity.Uploader, "ana"), "op", testLog(t))
	var mismatch *rpc.MismatchError
	if !errors.As(err, &mismatch) {
		t.Errorf("got %v", err)
	}
}

// ---------------------------------------------------------------------------
// Budget

func TestTheBudgetIsAFractionOfRecentRequests(t *testing.T) {
	now := time.Now()
	b := newBudget(0.2)
	b.now = func() time.Time { return now }
	for range 100 {
		b.sent()
	}
	extras := 0
	for b.allows() {
		b.spent()
		extras++
	}
	if extras != budgetFloor+20 {
		t.Errorf("%d extras for 100 requests", extras)
	}
	now = now.Add(budgetWindow)
	if !b.allows() {
		t.Error("what was spent a whole window ago still counts")
	}
}

func TestBackoffGrowsWithJitterAndHasACap(t *testing.T) {
	for n, want := range []time.Duration{20, 40, 80, 160, 320, 640, 1000, 1000} {
		want *= time.Millisecond
		if d := backoff(n); d < want/2 || d > want {
			t.Errorf("retry %d waits %v, want between %v and %v", n, d, want/2, want)
		}
	}
	if backoff(200) > backoffMax {
		t.Error("no cap")
	}
}

// Many operations at once while a store dies and returns: none fails.
func TestOperationsGoOnWhileAStoreDiesAndReturns(t *testing.T) {
	c, stores := setup(t, nil)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 6 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				obj := Bytes(fmt.Appendf(nil, "worker %d object %d", w, i))
				if err := c.Put(within(t, 10*time.Second), "op", obj); err != nil {
					t.Error(err)
					return
				}
				if _, err := c.Get(within(t, 10*time.Second), "op", obj.ID); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	time.Sleep(200 * time.Millisecond)
	stores.Stop("store-3")
	time.Sleep(300 * time.Millisecond)
	stores.Start("store-3")
	time.Sleep(500 * time.Millisecond)
	close(stop)
	wg.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, n := range c.inFlight {
		if n < 0 || n > 6 {
			t.Errorf("%s has %d requests in flight", name, n)
		}
	}
}

// testLog shows the client's log with -v or when the test fails.
func testLog(t *testing.T) *slog.Logger { return slog.New(slog.NewTextHandler(t.Output(), nil)) }
