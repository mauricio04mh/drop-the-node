// Package detector decides, inside one client, which stores to avoid for now.
//
// A missed deadline is a local decision, not proof of a remote fact: a store
// that does not answer in time may be dead, cut off or just slow. The
// detector turns observed latencies into two numbers per store, following
// Jacobson and Karels (the TCP retransmission timer):
//
//	hedge delay = SRTT + 2·RTTVAR, about the 95th percentile of normal latency
//	timeout     = SRTT + 4·RTTVAR, clamped to [min, max]
//
// A store that exceeds its timeout or whose request fails is suspect: it
// drops to the end of every preference order until it answers again. A store
// that rejects a request as saturated is alive, so saturation never makes it
// suspect. Suspicion moves no data; that is decided elsewhere, slowly.
package detector

import (
	"sync"
	"time"
)

const (
	alpha = 1.0 / 8 // weight of a new sample in SRTT
	beta  = 1.0 / 4 // weight of a new deviation in RTTVAR
)

// Config sets the bounds of the estimates.
type Config struct {
	TimeoutMin, TimeoutMax time.Duration
	HedgeMin               time.Duration  // floor of the adaptive hedge delay
	HedgeDelay             *time.Duration // if not nil, replaces the adaptive one
}

type estimate struct {
	measured     bool
	srtt, rttvar float64 // nanoseconds
	suspect      bool
}

// Detector is safe for concurrent use.
type Detector struct {
	cfg Config
	mu  sync.Mutex
	est map[string]*estimate
}

// New returns a detector that has measured nothing and suspects nobody.
func New(stores []string, cfg Config) *Detector {
	d := &Detector{cfg: cfg, est: map[string]*estimate{}}
	for _, s := range stores {
		d.est[s] = &estimate{}
	}
	return d
}

// Observe records how long store took to answer.
func (d *Detector) Observe(store string, took time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, x := d.est[store], float64(took)
	if !e.measured {
		e.measured, e.srtt, e.rttvar = true, x, x/2
		return
	}
	e.rttvar = (1-beta)*e.rttvar + beta*max(e.srtt-x, x-e.srtt)
	e.srtt = (1-alpha)*e.srtt + alpha*x
}

// Timeout is how long to wait for store before suspecting it.
func (d *Detector) Timeout(store string) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.timeout(store)
}

func (d *Detector) timeout(store string) time.Duration {
	e := d.est[store]
	if !e.measured {
		return d.cfg.TimeoutMax // nothing measured yet: be patient
	}
	return min(max(time.Duration(e.srtt+4*e.rttvar), d.cfg.TimeoutMin), d.cfg.TimeoutMax)
}

// HedgeDelay is how long to wait for store before asking another replica too.
func (d *Detector) HedgeDelay(store string) time.Duration {
	if d.cfg.HedgeDelay != nil {
		return *d.cfg.HedgeDelay
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.est[store]
	if !e.measured {
		return d.cfg.TimeoutMin
	}
	return min(max(time.Duration(e.srtt+2*e.rttvar), d.cfg.HedgeMin), d.timeout(store))
}

// Suspect marks store and reports whether it was not suspect before.
func (d *Detector) Suspect(store string) bool { return d.set(store, true) }

// Readmit clears the suspicion and reports whether there was one.
func (d *Detector) Readmit(store string) bool { return d.set(store, false) }

func (d *Detector) set(store string, suspect bool) (changed bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.est[store]
	changed = e.suspect != suspect
	e.suspect = suspect
	return changed
}

// IsSuspect reports whether store is suspect now.
func (d *Detector) IsSuspect(store string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.est[store].suspect
}

// Prefer returns order with the suspect stores moved to the end, otherwise
// unchanged, and how many at the front are not suspect.
func (d *Detector) Prefer(order []string) (preferred []string, healthy int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var doubtful []string
	for _, s := range order {
		if d.est[s].suspect {
			doubtful = append(doubtful, s)
		} else {
			preferred = append(preferred, s)
		}
	}
	return append(preferred, doubtful...), len(order) - len(doubtful)
}
