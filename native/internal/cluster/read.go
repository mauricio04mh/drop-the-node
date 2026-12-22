package cluster

import (
	"context"
	"slices"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

// ReadTrace says which store delivered an object and, if it is not the one
// this read would have used with every store healthy, why.
type ReadTrace struct {
	Store     string
	Preferred string
	Reason    string // "", "suspect", "error", "corrupt" or "hedged"
}

// Get returns the object.
func (c *Cluster) Get(ctx context.Context, opID, id string) ([]byte, error) {
	data, _, err := c.GetTraced(ctx, opID, id)
	return data, err
}

// GetTraced reads the object from one replica: among the first N stores not
// under suspicion, the one with the fewest requests in flight from this
// client. If it is slow, a second one is asked too and the first valid answer
// wins; if it fails, the next one is asked, down the whole placement order,
// because a copy written while a store was down lives further along.
//
// The timeouts do not depend on the size, which the reader does not know: they
// suit manifests and segments, the only objects a client reads. A large one
// arrives too, but makes healthy stores suspect meanwhile.
//
// NotFound means that enough stores answered "I do not have it" to be sure;
// otherwise the error is Unavailable.
func (c *Cluster) GetTraced(ctx context.Context, opID, id string) ([]byte, ReadTrace, error) {
	if err := ids.Require(id); err != nil {
		return nil, ReadTrace{}, dtnerr.Invalid("not a SHA-256 identifier: %q", id).WithOp(opID)
	}
	ctx, cancel := context.WithCancel(ctx) // on return, the losers are cancelled
	defer cancel()
	order := placement.Order(id, c.names)
	untried, healthy := c.detector.Prefer(order)
	window := min(c.replicas, healthy) // how many of untried are candidates for load balancing
	trace := ReadTrace{}
	if name := c.leastBusy(order[:c.replicas]); c.detector.IsSuspect(name) {
		trace = ReadTrace{Preferred: name, Reason: "suspect"}
	}

	results := make(chan answer[[]byte], len(c.names))
	pending := map[string]time.Time{}
	retries := map[string]retry{}
	absent := 0
	attempt := 0
	// advance is when to ask the next untried store although one is pending or
	// has failed. hedging tells whether that is an extra the budget can veto.
	var advance time.Time
	hedging := false

	send := func(name string) {
		attempt++
		if attempt == 1 {
			c.budget.sent()
		} else {
			c.budget.spent()
		}
		pending[name] = time.Now()
		go run(ctx, c, name, rpc.Call{OpID: opID, Attempt: attempt}, "get", results,
			func(ctx context.Context, conn *rpc.Conn, call rpc.Call) ([]byte, error) {
				return conn.Get(ctx, call, id)
			})
		advance, hedging = time.Now().Add(c.detector.HedgeDelay(name)), true
	}
	next := func() string {
		name := c.reserveLeastBusy(untried[:max(1, window)])
		if i := slices.Index(untried, name); i < window {
			window--
		}
		untried = slices.DeleteFunc(untried, func(s string) bool { return s == name })
		send(name)
		return name
	}
	// certain: if a confirmed object existed, one of the stores that answered
	// would have it.
	certain := func() bool { return len(untried) == 0 && len(c.names)-absent < c.replicas }
	missing := func() error { return dtnerr.NotFound("no store has %s", id).WithOp(opID) }

	if first := next(); trace.Preferred == "" {
		trace.Preferred = first
	}
	for {
		now := time.Now()
		var wake alarm
		for name, r := range retries {
			if !r.at.After(now) {
				delete(retries, name)
				c.reserve(name)
				send(name)
				continue
			}
			wake.add(r.at)
		}
		waiting := false // for some store that is still within its timeout
		for name, since := range pending {
			if limit := since.Add(c.detector.Timeout(name)); !limit.After(now) {
				c.suspect(name, "timeout", opID, id)
			} else {
				waiting = true
				wake.add(limit)
			}
		}
		if len(untried) > 0 {
			switch {
			case advance.After(now):
				wake.add(advance)
			case hedging && !c.budget.allows():
				// No budget to hedge: wait until this store is overdue. Then
				// moving on is not an optimisation but the way out.
				advance, hedging = now, false
				for name, since := range pending {
					if limit := since.Add(c.detector.Timeout(name)); limit.After(advance) {
						advance = limit
					}
				}
				continue
			default:
				next()
				continue
			}
		} else if len(retries) == 0 && !waiting {
			if certain() {
				return nil, trace, missing()
			}
			if len(pending) == 0 {
				return nil, trace, dtnerr.Unavailable("%s not found in the stores that answered, but %d did not",
					id, len(c.names)-absent).WithOp(opID)
			}
		}

		select {
		case <-ctx.Done():
			if certain() {
				return nil, trace, missing()
			}
			return nil, trace, dtnerr.Unavailable("%s reading %s", ended(ctx), id).WithOp(opID)
		case <-wake.channel():
		case a := <-results:
			delete(pending, a.store)
			if a.err == nil {
				c.detector.Observe(a.store, a.took)
				c.readmit(a.store, "answered", opID)
				trace.Store = a.store
				if a.store == trace.Preferred {
					trace.Reason = ""
				} else if trace.Reason == "" {
					trace.Reason = "hedged"
				}
				return a.value, trace, nil
			}
			if ctx.Err() != nil {
				continue // the deadline, not the store
			}
			reason := "error"
			switch {
			case refused(a.err):
				return nil, trace, a.err
			case dtnerr.IsSaturated(a.err):
				retries[a.store] = retry{time.Now().Add(backoff(a.attempt - 1)), a.attempt}
			case dtnerr.ClassOf(a.err) == dtnerr.ClassNotFound:
				absent++
				c.detector.Observe(a.store, a.took)
				c.readmit(a.store, "answered", opID)
			case dtnerr.ClassOf(a.err) == dtnerr.ClassCorrupt:
				reason = "corrupt"
				c.suspect(a.store, "corrupt", opID, id)
			default:
				c.suspect(a.store, a.err.Error(), opID, id)
			}
			if a.store == trace.Preferred && trace.Reason == "" {
				trace.Reason = reason
			}
			// The next store takes its place: at once if the budget allows it,
			// and after a wait if not.
			advance, hedging = time.Now(), false
			if !c.budget.allows() {
				advance = advance.Add(backoff(attempt))
			}
		}
	}
}
