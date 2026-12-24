package cluster

import (
	"math/rand/v2"
	"sync"
	"time"
)

const (
	budgetWindow = 10 * time.Second
	// budgetFloor is what every client may spend per window whatever its
	// traffic. A client that has sent three requests could otherwise never
	// hedge, and it is not the one that keeps a store saturated.
	budgetFloor = 10
)

// budget limits the extra requests of a client (retries and hedges) to a
// fraction of its first requests over the last window. Without it, many
// clients retrying at once can keep saturated a store that was recovering.
type budget struct {
	fraction float64
	now      func() time.Time

	mu     sync.Mutex
	first  []time.Time
	extras []time.Time
}

func newBudget(fraction float64) *budget { return &budget{fraction: fraction, now: time.Now} }

// sent records a first request.
func (b *budget) sent() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trim()
	b.first = append(b.first, b.now())
}

// spent records an extra request that goes ahead whatever the budget says.
func (b *budget) spent() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trim()
	b.extras = append(b.extras, b.now())
}

// allows reports whether there is room for one more extra request.
func (b *budget) allows() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trim()
	return float64(len(b.extras)+1) <= budgetFloor+b.fraction*float64(len(b.first))
}

func (b *budget) trim() {
	limit := b.now().Add(-budgetWindow)
	for _, q := range []*[]time.Time{&b.first, &b.extras} {
		i := 0
		for i < len(*q) && !(*q)[i].After(limit) {
			i++
		}
		*q = (*q)[i:]
	}
}

const (
	backoffFirst = 20 * time.Millisecond
	backoffMax   = time.Second
)

// backoff is the wait before retry n (from 0): exponential, with jitter so
// that clients rejected together do not come back together.
func backoff(n int) time.Duration {
	d := backoffMax
	if n < 6 {
		d = min(backoffMax, backoffFirst<<n)
	}
	return time.Duration(float64(d) * (0.5 + rand.Float64()/2))
}
