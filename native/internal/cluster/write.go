package cluster

import (
	"context"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// writeTimeout is how long writing size bytes to a store may take before it
// is suspected: its adaptive timeout plus the time the disk needs at the
// least rate expected of a healthy one. A fixed timeout would suspect every
// store on large objects, or wait far too long on small ones.
func (c *Cluster) writeTimeout(name string, size int64) time.Duration {
	return c.detector.Timeout(name) + time.Duration(float64(size)/c.minRate*float64(time.Second))
}

func (c *Cluster) sendObject(ctx context.Context, opID string, obj Object, name string, attempt int, results chan<- answer[store.Stored]) {
	c.reserve(name)
	go run(ctx, c, name, rpc.Call{OpID: opID, Attempt: attempt}, "put", results,
		func(ctx context.Context, conn *rpc.Conn, call rpc.Call) (store.Stored, error) {
			src, err := obj.Open()
			if err != nil {
				return "", &localError{err}
			}
			defer src.Close()
			return conn.Put(ctx, call, obj.ID, src)
		})
}

// localError is a failure to read what was going to be sent. No store is to
// blame, and no other store would help.
type localError struct{ error }

func fatal(err error, opID string) error {
	if local, ok := err.(*localError); ok {
		return dtnerr.Unavailable("reading the object to send: %v", local.error).WithOp(opID)
	}
	if refused(err) {
		return err
	}
	return nil
}

// Put stores the object in the first N stores of its placement order that are
// not suspect, and returns when N have confirmed it. A store that fails or
// exceeds its write timeout is replaced by the next one; the late write goes
// on and still counts if it finishes first. A saturated store is alive, so it
// is retried: written elsewhere, the replica would be where nobody looks
// first. Unavailable leaves the outcome uncertain.
func (c *Cluster) Put(ctx context.Context, opID string, obj Object) error {
	if err := ids.Require(obj.ID); err != nil {
		return dtnerr.Invalid("not a SHA-256 identifier: %q", obj.ID).WithOp(opID)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	candidates, _ := c.detector.Prefer(placement.Order(obj.ID, c.names))
	results := make(chan answer[store.Stored], len(c.names))
	pending := map[string]time.Time{} // when its write timeout runs out
	late := map[string]bool{}         // past it, and already replaced
	retries := map[string]retry{}
	saturated := map[string]int{}
	confirmed := 0
	extra := 1
	var replaceAt []time.Time // replacements the budget has put off

	send := func(name string, first bool) {
		attempt := 1
		if first {
			c.budget.sent()
		} else {
			extra++
			attempt = extra
			c.budget.spent()
		}
		pending[name] = time.Now().Add(c.writeTimeout(name, obj.Size))
		c.sendObject(ctx, opID, obj, name, attempt, results)
	}
	next := func(first bool) {
		if len(candidates) > 0 {
			name := candidates[0]
			candidates = candidates[1:]
			send(name, first)
		}
	}
	replace := func() {
		at := time.Now()
		if !c.budget.allows() {
			at = at.Add(backoff(extra))
		}
		replaceAt = append(replaceAt, at)
	}

	for range c.replicas {
		next(true)
	}
	for confirmed < c.replicas {
		now := time.Now()
		var wake alarm
		for name, r := range retries {
			if !r.at.After(now) {
				delete(retries, name)
				send(name, false)
				continue
			}
			wake.add(r.at)
		}
		for name, limit := range pending {
			if late[name] {
				continue
			}
			if !limit.After(now) {
				late[name] = true
				c.suspect(name, "write timeout", opID, "")
				replace()
				continue
			}
			wake.add(limit)
		}
		put := replaceAt[:0]
		for _, at := range replaceAt {
			if at.After(now) {
				put = append(put, at)
				wake.add(at)
			} else {
				next(false)
			}
		}
		replaceAt = put
		if len(pending) == 0 && len(retries) == 0 && len(replaceAt) == 0 {
			return dtnerr.Unavailable("only %d of %d replicas of %s confirmed", confirmed, c.replicas, obj.ID).WithOp(opID)
		}

		select {
		case <-ctx.Done():
			return dtnerr.Unavailable("%s with %d of %d replicas of %s", ended(ctx), confirmed, c.replicas, obj.ID).WithOp(opID)
		case <-wake.channel():
		case a := <-results:
			delete(pending, a.store)
			if a.err == nil {
				confirmed++
				c.readmit(a.store, "answered", opID)
				continue
			}
			if err := fatal(a.err, opID); err != nil {
				return err
			}
			switch {
			case ctx.Err() != nil, late[a.store]:
				// Not the store's fault, or already replaced.
			case dtnerr.IsSaturated(a.err):
				retries[a.store] = retry{at: time.Now().Add(backoff(saturated[a.store]))}
				saturated[a.store]++
			default:
				c.suspect(a.store, a.err.Error(), opID, "")
				replace()
			}
		}
	}
	return nil
}

// PutEverywhere sends the object to all the stores. It returns once every one
// has answered, or once N have confirmed it and the rest have had one more
// timeout to do so. Unavailable leaves the outcome uncertain.
func (c *Cluster) PutEverywhere(ctx context.Context, opID string, obj Object) error {
	if err := ids.Require(obj.ID); err != nil {
		return dtnerr.Invalid("not a SHA-256 identifier: %q", obj.ID).WithOp(opID)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan answer[store.Stored], len(c.names))
	retries := map[string]retry{}
	pending, confirmed := 0, 0
	for _, name := range c.names {
		c.budget.sent()
		pending++
		c.sendObject(ctx, opID, obj, name, 1, results)
	}
	var grace <-chan time.Time
	for done := false; !done && (pending > 0 || len(retries) > 0); {
		var wake alarm
		now := time.Now()
		for name, r := range retries {
			if !r.at.After(now) {
				delete(retries, name)
				c.budget.spent()
				pending++
				c.sendObject(ctx, opID, obj, name, r.n+1, results)
				continue
			}
			wake.add(r.at)
		}
		if confirmed >= c.replicas && grace == nil {
			grace = time.After(c.cfg.TimeoutMax)
		}
		select {
		case <-ctx.Done():
			done = true
		case <-grace:
			done = true
		case <-wake.channel():
		case a := <-results:
			pending--
			if a.err == nil {
				confirmed++
				c.readmit(a.store, "answered", opID)
				continue
			}
			if err := fatal(a.err, opID); err != nil {
				return err
			}
			if dtnerr.IsSaturated(a.err) {
				retries[a.store] = retry{time.Now().Add(backoff(a.attempt - 1)), a.attempt}
			} else if ctx.Err() == nil {
				c.suspect(a.store, a.err.Error(), opID, "")
			}
		}
	}
	if confirmed < c.replicas {
		return dtnerr.Unavailable("only %d of %d copies of %s confirmed", confirmed, c.replicas, obj.ID).WithOp(opID)
	}
	return nil
}
