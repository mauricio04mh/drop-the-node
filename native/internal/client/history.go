package client

import (
	"encoding/json"
	"io"
	"sync"
	"time"
)

// History records what this client asked and what it was told: one JSON line
// when an operation is invoked and one when it completes. Joining the
// histories of several clients shows whether the guarantees held, for example
// that no complete search returned a track already withdrawn. An invocation
// without completion is an operation the client died with: its outcome is
// unknown.
type History struct {
	mu sync.Mutex
	w  io.Writer
}

// NewHistory appends to w, which gets each line in a single write, so several
// processes can share a file opened for appending. A nil *History records
// nothing.
func NewHistory(w io.Writer) *History { return &History{w: w} }

type record struct {
	Time      string `json:"time"` // system clock, comparable only within a machine
	Event     string `json:"event"`
	OpID      string `json:"op_id"`
	Operation string `json:"operation"`
	Args      any    `json:"args,omitempty"`
	Result    any    `json:"result,omitempty"`
	Error     string `json:"error,omitempty"` // class; Unavailable is an unknown outcome
	Withdrawn bool   `json:"withdrawn,omitempty"`
}

func (h *History) add(r record) {
	if h == nil {
		return
	}
	r.Time = time.Now().Format(time.RFC3339Nano)
	line, err := json.Marshal(r)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.w.Write(append(line, '\n')) // losing the record must not stop the operation
}
