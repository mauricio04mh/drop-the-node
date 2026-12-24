package playback

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// Event is one thing that happened in a session. Kind is started,
// segment_received, source_switch, stall_start, stall_end, paused, resumed,
// finished, failed or stopped. T is seconds since the session began, on the
// monotonic clock. Segment is the 0-based index in the manifest, or -1.
type Event struct {
	Kind    string
	T       float64
	Segment int
	OpID    string
	Data    map[string]any
}

// MarshalJSON writes the data fields next to the fixed ones.
func (e Event) MarshalJSON() ([]byte, error) {
	out := map[string]any{"event": e.Kind, "t": millis(e.T), "segment": nil, "op_id": e.OpID}
	if e.Segment >= 0 {
		out["segment"] = e.Segment
	}
	maps.Copy(out, e.Data)
	return json.Marshal(out)
}

// String is the line dtn play prints.
func (e Event) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%8.3fs  %s", e.T, e.Kind)
	if e.Segment >= 0 {
		fmt.Fprintf(&b, " segment %d", e.Segment)
	}
	sep := "  "
	for _, k := range slices.Sorted(maps.Keys(e.Data)) {
		fmt.Fprintf(&b, "%s%s=%v", sep, k, e.Data[k])
		sep = " "
	}
	return b.String()
}

// millis rounds seconds to milliseconds.
func millis(s float64) float64 { return math.Round(s*1000) / 1000 }

// Summary is what a session leaves when it ends: the evidence of an experiment.
type Summary struct {
	TrackID           string         `json:"track_id"`
	OpID              string         `json:"op_id"`
	Outcome           string         `json:"outcome"` // finished, failed or stopped
	WithdrawalChecked bool           `json:"withdrawal_checked"`
	TimeToStart       *float64       `json:"time_to_start"`
	Stalls            int            `json:"stalls"`
	StallSeconds      float64        `json:"stall_seconds"`
	SourceSwitches    int            `json:"source_switches"`
	SegmentsByStore   map[string]int `json:"segments_by_store"`
	SegmentsDelivered int            `json:"segments_delivered"`
	SegmentsTotal     int            `json:"segments_total"`
	Error             string         `json:"error,omitempty"` // class of the error of a failed session
	Message           string         `json:"message,omitempty"`
}
