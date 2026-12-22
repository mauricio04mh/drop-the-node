package cluster

import (
	"context"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

// scatter asks every store the same thing and returns what came back before
// the deadline. A saturated store is asked again while there is time: its
// answer matters to know whether the result is complete.
func scatter[T any](ctx context.Context, c *Cluster, opID, what string,
	do func(context.Context, *rpc.Conn, rpc.Call) (T, error)) (map[string]T, []string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan answer[T], len(c.names))
	pending := map[string]time.Time{}
	retries := map[string]retry{}
	answers := map[string]T{}
	launch := func(name string, attempt int) {
		pending[name] = time.Now()
		c.reserve(name)
		go run(ctx, c, name, rpc.Call{OpID: opID, Attempt: attempt}, what, results, do)
	}
	for _, name := range c.names {
		c.budget.sent()
		launch(name, 1)
	}

	for (len(pending) > 0 || len(retries) > 0) && ctx.Err() == nil {
		var wake alarm
		now := time.Now()
		for name, r := range retries {
			if !r.at.After(now) {
				delete(retries, name)
				c.budget.spent()
				launch(name, r.n+1)
				continue
			}
			wake.add(r.at)
		}
		for name, since := range pending {
			if limit := since.Add(c.detector.Timeout(name)); !limit.After(now) {
				c.suspect(name, "timeout", opID, "")
			} else {
				wake.add(limit)
			}
		}
		select {
		case <-ctx.Done():
		case <-wake.channel():
		case a := <-results:
			delete(pending, a.store)
			switch {
			case a.err == nil:
				answers[a.store] = a.value
				c.detector.Observe(a.store, a.took)
				c.readmit(a.store, "answered", opID)
			case refused(a.err):
				return nil, nil, a.err
			case dtnerr.IsSaturated(a.err):
				retries[a.store] = retry{time.Now().Add(backoff(a.attempt - 1)), a.attempt}
			case ctx.Err() == nil:
				c.suspect(a.store, a.err.Error(), opID, "")
			}
		}
	}
	unreachable := []string{}
	for _, name := range c.names {
		if _, ok := answers[name]; !ok {
			unreachable = append(unreachable, name)
		}
	}
	return answers, unreachable, nil
}
