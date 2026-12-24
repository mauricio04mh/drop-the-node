package store

import (
	"context"
	"maps"
	"time"
)

// Stats is how a store is doing, counted since it started. Operation ids do
// not appear here: they are in the log.
type Stats struct {
	Store        string
	Incarnation  uint64
	Uptime       time.Duration
	Objects      int
	Bytes        int64
	InFlight     int // now, background included
	InBackground int // now
	// Rejected as saturated, by the priority of the request.
	RejectedForeground, RejectedBackground int64
	Calls                                  map[string]CallStats // by kind of request
	Repair                                 RepairStats
}

// CallStats are the requests of one kind that were admitted and have ended.
type CallStats struct {
	Results map[string]int64 // "ok", or the class of the error
	Latency Histogram
}

// RepairStats is what the repair of this store has done.
type RepairStats struct {
	Rounds      int64
	Copied      int64 // copies made in other stores
	CopiedBytes int64
	Failed      int64 // copies that could not be made
	Unused      int64 // own copies removed because no track used them
	Extra       int64 // own copies removed because there were too many
	Pending     int64 // copies the last round could not make
}

// histogramBuckets reach from 0.25 ms to more than two minutes.
const histogramBuckets = 20

// Histogram counts latencies in buckets that double: bucket i holds those up
// to 0.25 ms · 2^i, and the last one everything above.
type Histogram [histogramBuckets]int64

func bucketLimit(i int) time.Duration { return 250 * time.Microsecond << i }

// Observe counts one latency.
func (h *Histogram) Observe(d time.Duration) {
	i := 0
	for i < histogramBuckets-1 && d > bucketLimit(i) {
		i++
	}
	h[i]++
}

// Count is how many latencies there are.
func (h Histogram) Count() (n int64) {
	for _, c := range h {
		n += c
	}
	return n
}

// Quantile returns a latency that at least a fraction q of the requests did
// not exceed: the limit of their bucket, so at most twice the real one. It is
// 0 if there are none.
func (h Histogram) Quantile(q float64) time.Duration {
	total := h.Count()
	if total == 0 {
		return 0
	}
	var seen int64
	for i, c := range h {
		if seen += c; float64(seen) >= q*float64(total) {
			return bucketLimit(i)
		}
	}
	return bucketLimit(histogramBuckets - 1)
}

// Stats is answered even by a saturated store, which is when it matters most.
func (s *Store) Stats(ctx context.Context, _ string) (Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{
		Store: s.cfg.Name, Incarnation: s.incarnation, Uptime: time.Since(s.started), Objects: len(s.entries),
		InFlight: s.inFlight, InBackground: s.inBackground,
		RejectedForeground: s.rejected[Foreground], RejectedBackground: s.rejected[Background],
		Calls: make(map[string]CallStats, len(s.calls)), Repair: s.repair,
	}
	for _, e := range s.entries {
		st.Bytes += e.size
	}
	for call, c := range s.calls {
		st.Calls[call] = CallStats{Results: maps.Clone(c.Results), Latency: c.Latency}
	}
	return st, ctx.Err()
}

// RecordRepair adds the outcome of one round of repair.
func (s *Store) RecordRepair(r RepairStats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &s.repair
	t.Rounds += r.Rounds
	t.Copied += r.Copied
	t.CopiedBytes += r.CopiedBytes
	t.Failed += r.Failed
	t.Unused += r.Unused
	t.Extra += r.Extra
	t.Pending = r.Pending
}

func (s *Store) record(call, result string, took time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calls[call]
	if c == nil {
		c = &CallStats{Results: map[string]int64{}}
		s.calls[call] = c
	}
	c.Results[result]++
	c.Latency.Observe(took)
}
