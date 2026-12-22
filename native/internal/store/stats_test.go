package store

import (
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
)

func TestHistogramQuantilesAreUpperBounds(t *testing.T) {
	var h Histogram
	if h.Quantile(.99) != 0 {
		t.Error("a quantile of nothing")
	}
	for range 98 {
		h.Observe(900 * time.Microsecond)
	}
	h.Observe(30 * time.Millisecond)
	h.Observe(time.Hour)
	if got := []time.Duration{h.Quantile(.5), h.Quantile(.99)}; got[0] != time.Millisecond || got[1] != 32*time.Millisecond {
		t.Errorf("p50 and p99: %v", got)
	}
	if h.Count() != 100 {
		t.Errorf("count %d", h.Count())
	}
}

func TestStatsCountRequestsAndRejections(t *testing.T) {
	s, _, _ := newStore(t)
	id := put(t, s, []byte("data"))
	s.Get(t.Context(), Foreground, "op", id)
	s.Get(t.Context(), Foreground, "op", ids.Of([]byte("absent")))
	var held []func()
	for {
		release, err := s.admit(Background, "test", "op")
		if err != nil {
			break
		}
		held = append(held, release)
	}
	s.RecordRepair(RepairStats{Rounds: 1, Copied: 2, Pending: 5})
	s.RecordRepair(RepairStats{Rounds: 1, Copied: 1})
	st, err := s.Stats(t.Context(), "op") // answered with no background slot left
	if err != nil {
		t.Fatal(err)
	}
	get := st.Calls["get"]
	if get.Results["ok"] != 1 || get.Results["NotFound"] != 1 || get.Latency.Count() != 2 || st.Calls["put"].Results["ok"] != 1 {
		t.Errorf("%+v", st.Calls)
	}
	if st.RejectedBackground != 1 || st.RejectedForeground != 0 || st.InBackground != len(held) || st.InFlight != len(held) {
		t.Errorf("%+v", st)
	}
	if st.Objects != 1 || st.Bytes != 4 || st.Incarnation != 1 || st.Repair != (RepairStats{Rounds: 2, Copied: 3}) {
		t.Errorf("%+v", st)
	}
}
