package detector

import (
	"slices"
	"testing"
	"time"
)

const ms = time.Millisecond

func newDetector(change func(*Config)) *Detector {
	cfg := Config{TimeoutMin: 200 * ms, TimeoutMax: 2000 * ms, HedgeMin: 20 * ms}
	if change != nil {
		change(&cfg)
	}
	return New([]string{"a", "b", "c"}, cfg)
}

func TestWithoutMeasurementsItIsPatient(t *testing.T) {
	d := newDetector(nil)
	if d.Timeout("a") != 2000*ms || d.HedgeDelay("a") != 200*ms {
		t.Errorf("timeout %v, hedge delay %v", d.Timeout("a"), d.HedgeDelay("a"))
	}
}

func TestEstimatesFollowJacobsonAndKarels(t *testing.T) {
	d := newDetector(nil)
	d.Observe("a", 100*ms) // srtt 100, rttvar 50
	if got := d.HedgeDelay("a"); got != 200*ms {
		t.Errorf("hedge delay %v, want 100 + 2·50", got)
	}
	if got := d.Timeout("a"); got != 300*ms {
		t.Errorf("timeout %v, want 100 + 4·50", got)
	}
	d.Observe("a", 180*ms) // rttvar 0.75·50 + 0.25·80 = 57.5, srtt 110
	if got := d.Timeout("a"); got != 340*ms {
		t.Errorf("timeout %v, want 110 + 4·57.5", got)
	}
	if d.Timeout("b") != 2000*ms {
		t.Error("measuring one store changed another")
	}
}

func TestBothDelaysStayInTheirBounds(t *testing.T) {
	d := newDetector(nil)
	for range 50 {
		d.Observe("a", ms)
		d.Observe("b", 10*time.Second)
	}
	if d.Timeout("a") != 200*ms || d.HedgeDelay("a") != 20*ms {
		t.Errorf("fast store: timeout %v, hedge delay %v", d.Timeout("a"), d.HedgeDelay("a"))
	}
	if d.Timeout("b") != 2000*ms || d.HedgeDelay("b") != 2000*ms {
		t.Errorf("slow store: timeout %v, hedge delay %v", d.Timeout("b"), d.HedgeDelay("b"))
	}
}

func TestAFixedHedgeDelayReplacesTheAdaptiveOne(t *testing.T) {
	zero := time.Duration(0)
	d := newDetector(func(c *Config) { c.HedgeDelay = &zero })
	d.Observe("a", 100*ms)
	if d.HedgeDelay("a") != 0 {
		t.Errorf("hedge delay %v", d.HedgeDelay("a"))
	}
}

func TestSuspectsGoLastUntilReadmitted(t *testing.T) {
	d := newDetector(nil)
	if !d.Suspect("a") || d.Suspect("a") {
		t.Error("only the first suspicion is news")
	}
	if got, healthy := d.Prefer([]string{"a", "b", "c"}); !slices.Equal(got, []string{"b", "c", "a"}) || healthy != 2 {
		t.Errorf("order %v, %d healthy", got, healthy)
	}
	if !d.Readmit("a") || d.Readmit("a") || d.IsSuspect("a") {
		t.Error("readmission did not clear the suspicion once")
	}
	if got, _ := d.Prefer([]string{"a", "b", "c"}); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("order %v", got)
	}
}
