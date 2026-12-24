// Package cluster turns S separate stores into one storage that tolerates
// failures. Everything that makes it so is here, in the client: choosing
// replicas, noticing failures, asking a second replica when the first is
// slow, retrying saturated stores and telling NotFound from Unavailable. The
// network layer below sends one request to one store and decides nothing.
//
// The context of every method carries the deadline of the whole operation.
package cluster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/detector"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// Object is something to store. Open is called once per copy sent, so a
// large file is read from disk each time instead of being held in memory.
type Object struct {
	ID   string
	Size int64
	Open func() (io.ReadCloser, error)
}

// Bytes is an object held in memory; its id is computed here.
func Bytes(data []byte) Object {
	return Object{ID: ids.Of(data), Size: int64(len(data)), Open: func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	}}
}

// File is an object read from path, whose id and size the caller knows. If
// the file no longer matches the id, every store refuses it with Invalid.
func File(path, id string, size int64) Object {
	return Object{ID: id, Size: size, Open: func() (io.ReadCloser, error) { return os.Open(path) }}
}

// Cluster is one client's view of the stores. It is safe for concurrent use.
type Cluster struct {
	names    []string
	replicas int
	conns    map[string]*rpc.Conn
	detector *detector.Detector
	budget   *budget
	minRate  float64 // bytes per second a healthy store writes at least
	cfg      config.Client
	log      *slog.Logger

	mu       sync.Mutex
	inFlight map[string]int
	// probeID is, for a suspect store, the object it was asked for when it
	// fell under suspicion. Probing with a real read of it, and not just a
	// ping, keeps a store with a slow disk from being readmitted still slow.
	probeID map[string]string

	stop    context.CancelFunc
	closing <-chan struct{} // closed by Close
	wg      sync.WaitGroup
}

// Connect prepares the connections of who creds say and asks every store who
// it is. A store that answers with another name, S or N is a
// *rpc.MismatchError: this process would place and count replicas differently.
// One without a valid certificate is not a member: it counts as not answering,
// so that taking one address does not stop every client, unless no store is
// trusted, and then it is this process that is wrong. One that does not answer
// only becomes suspect, which spares the first operation the wait of finding
// out; reachable tells how many did answer.
func Connect(ctx context.Context, cfg config.Client, m members.Members, creds *identity.Credentials, opID string, log *slog.Logger) (c *Cluster, reachable int, err error) {
	params := rpc.Params{NumStores: cfg.NumStores, Replicas: cfg.Replicas}
	background, stop := context.WithCancel(context.Background())
	c = &Cluster{
		names: m.Names(), replicas: cfg.Replicas, conns: map[string]*rpc.Conn{},
		detector: detector.New(m.Names(), detector.Config{
			TimeoutMin: cfg.TimeoutMin, TimeoutMax: cfg.TimeoutMax,
			HedgeMin: cfg.HedgeMin, HedgeDelay: cfg.HedgeDelay,
		}),
		budget: newBudget(cfg.RetryBudget), minRate: cfg.MinWriteMBps * 1e6, cfg: cfg, log: log,
		inFlight: map[string]int{}, probeID: map[string]string{}, stop: stop, closing: background.Done(),
	}
	for _, s := range m.Stores {
		conn, err := rpc.Dial(s.Name, s.Address, params, creds)
		if err != nil {
			c.Close()
			return nil, 0, err
		}
		c.conns[s.Name] = conn
	}
	if reachable, err = c.handshake(ctx, opID); err != nil {
		c.Close()
		return nil, 0, err
	}
	c.wg.Go(func() { c.probeSuspects(background) })
	return c, reachable, nil
}

// handshake waits for every store, but once one has answered it gives the
// rest only the shortest timeout: a frozen store must not delay every
// command. Skipping one is safe, because stores check the same parameters on
// every request.
func (c *Cluster) handshake(ctx context.Context, opID string) (reachable int, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TimeoutMax)
	defer cancel()
	results := make(chan answer[store.PingInfo], len(c.names))
	pending := map[string]bool{}
	for _, name := range c.names {
		pending[name] = true
		c.budget.sent()
		c.reserve(name)
		go run(ctx, c, name, rpc.Call{OpID: opID, Attempt: 1}, "handshake", results,
			func(ctx context.Context, conn *rpc.Conn, call rpc.Call) (store.PingInfo, error) {
				return conn.Handshake(ctx, call)
			})
	}
	var grace <-chan time.Time
	var untrusted error
wait:
	for len(pending) > 0 {
		select {
		case a := <-results:
			delete(pending, a.store)
			var mismatch *rpc.MismatchError
			if errors.As(a.err, &mismatch) {
				if !mismatch.Untrusted {
					return 0, mismatch
				}
				untrusted = mismatch
				c.log.Warn("untrusted store", "op_id", opID, "store", a.store, "error", mismatch.Message)
			}
			if a.err != nil {
				c.suspect(a.store, "no handshake", opID, "")
				continue
			}
			reachable++
			c.detector.Observe(a.store, a.took)
			if grace == nil {
				grace = time.After(c.cfg.TimeoutMin)
			}
		case <-grace:
			break wait
		case <-ctx.Done():
			break wait
		}
	}
	for name := range pending {
		c.suspect(name, "no handshake", opID, "")
	}
	if reachable == 0 && untrusted != nil {
		return 0, untrusted
	}
	return reachable, nil
}

// Close ends the connections and any request in progress.
func (c *Cluster) Close() {
	c.stop()
	c.wg.Wait()
	for _, conn := range c.conns {
		conn.Close()
	}
}

// Replicas is N.
func (c *Cluster) Replicas() int { return c.replicas }

// Search asks every store for the manifests that match query and for all its
// tombstones. unreachable lists the stores that gave no answer in time.
func (c *Cluster) Search(ctx context.Context, opID, query string) (answers map[string]store.SearchResult, unreachable []string, err error) {
	return scatter(ctx, c, opID, "search", func(ctx context.Context, conn *rpc.Conn, call rpc.Call) (store.SearchResult, error) {
		return conn.Search(ctx, call, query)
	})
}

// Tombstones asks every store for the tombstones of a track or its original.
func (c *Cluster) Tombstones(ctx context.Context, opID, trackID, original string) (answers map[string][]objects.Tombstone, unreachable []string, err error) {
	return scatter(ctx, c, opID, "tombstones", func(ctx context.Context, conn *rpc.Conn, call rpc.Call) ([]objects.Tombstone, error) {
		return conn.Tombstones(ctx, call, trackID, original)
	})
}

// ---------------------------------------------------------------------------
// One request

type answer[T any] struct {
	store   string
	attempt int
	value   T
	err     error
	took    time.Duration
}

// run sends one request to one store and delivers its outcome to results,
// unless ctx ends first and nobody is waiting any more. The caller has
// reserved the store.
func run[T any](ctx context.Context, c *Cluster, name string, call rpc.Call, what string, results chan<- answer[T],
	do func(context.Context, *rpc.Conn, rpc.Call) (T, error)) {
	started := time.Now()
	v, err := do(ctx, c.conns[name], call)
	took := time.Since(started)
	c.release(name)
	outcome := "ok"
	if err != nil {
		if ctx.Err() == context.Canceled {
			outcome = "cancelled"
		} else if outcome = string(dtnerr.ClassOf(err)); outcome == "" {
			outcome = err.Error()
		} else if dtnerr.IsSaturated(err) {
			outcome = "Saturated"
		}
	}
	c.log.Info("attempt", "op_id", call.OpID, "attempt", call.Attempt, "call", what, "store", name,
		"result", outcome, "ms", float64(took.Microseconds())/1000)
	select {
	case results <- answer[T]{name, call.Attempt, v, err, took}:
	case <-ctx.Done():
	}
}

func (c *Cluster) reserve(name string) {
	c.mu.Lock()
	c.inFlight[name]++
	c.mu.Unlock()
}

func (c *Cluster) release(name string) {
	c.mu.Lock()
	c.inFlight[name]--
	c.mu.Unlock()
}

// leastBusy returns the candidate with the fewest requests in flight from
// this client; on a tie, the first one.
func (c *Cluster) leastBusy(candidates []string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.leastBusyLocked(candidates)
}

func (c *Cluster) leastBusyLocked(candidates []string) string {
	best := candidates[0]
	for _, name := range candidates[1:] {
		if c.inFlight[name] < c.inFlight[best] {
			best = name
		}
	}
	return best
}

// reserveLeastBusy chooses and reserves in one step, so that simultaneous
// reads do not all choose the same store.
func (c *Cluster) reserveLeastBusy(candidates []string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	name := c.leastBusyLocked(candidates)
	c.inFlight[name]++
	return name
}

// refused reports whether err says the request itself is wrong, so that no
// other store would answer differently.
func refused(err error) bool {
	switch dtnerr.ClassOf(err) {
	case dtnerr.ClassInvalid, dtnerr.ClassForbidden, dtnerr.ClassNotImplemented:
		return true
	}
	return false
}

func (c *Cluster) suspect(name, why, opID, objID string) {
	if !c.detector.Suspect(name) {
		return
	}
	c.mu.Lock()
	c.probeID[name] = objID
	c.mu.Unlock()
	c.log.Info("suspect", "op_id", opID, "store", name, "reason", why)
}

func (c *Cluster) readmit(name, why, opID string) {
	if c.detector.Readmit(name) {
		c.log.Info("readmitted", "op_id", opID, "store", name, "reason", why)
	}
}

// probeSuspects readmits the suspect stores that answer a probe in time. Any
// answer counts, even "not found" or "saturated": the store is alive.
func (c *Cluster) probeSuspects(ctx context.Context) {
	tick := time.NewTicker(c.cfg.TimeoutMax)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var wg sync.WaitGroup
		for _, name := range c.names {
			if c.detector.IsSuspect(name) {
				wg.Go(func() { c.probe(ctx, name) })
			}
		}
		wg.Wait()
	}
}

func (c *Cluster) probe(ctx context.Context, name string) {
	ctx, cancel := context.WithTimeout(ctx, c.detector.Timeout(name))
	defer cancel()
	call := rpc.Call{OpID: "probe", Attempt: 1}
	c.mu.Lock()
	id := c.probeID[name]
	c.mu.Unlock()
	var err error
	if id == "" {
		_, err = c.conns[name].Ping(ctx, call)
	} else {
		_, err = c.conns[name].Get(ctx, call, id)
	}
	if err == nil || dtnerr.IsSaturated(err) || dtnerr.ClassOf(err) == dtnerr.ClassNotFound || dtnerr.ClassOf(err) == dtnerr.ClassCorrupt {
		c.readmit(name, "probe", call.OpID)
	}
}

// ---------------------------------------------------------------------------
// Waiting

// alarm is a timer for the next of several instants.
type alarm struct{ at time.Time }

func (a *alarm) add(t time.Time) {
	if !t.IsZero() && (a.at.IsZero() || t.Before(a.at)) {
		a.at = t
	}
}

// channel fires at the earliest instant added, or never if there is none.
func (a *alarm) channel() <-chan time.Time {
	if a.at.IsZero() {
		return nil
	}
	return time.After(max(0, time.Until(a.at)))
}

// retry is a request to a saturated store, to be repeated at an instant.
type retry struct {
	at time.Time
	n  int
}

// ended explains why the context of an operation finished.
func ended(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.Canceled) {
		return "interrupted"
	}
	return "deadline passed"
}
