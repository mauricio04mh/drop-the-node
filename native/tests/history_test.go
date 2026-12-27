package tests

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// call is one operation of a history, from when a client asked for it until
// it was told how it ended. A client that never knew has no end.
type call struct {
	op         string
	start, end time.Time
	failed     string // class of the error
	file       string // upload
	track      string // upload that ended well, withdraw
	onlyTrack  bool   // withdraw
	found      []string
	complete   bool // search
}

func (c call) ok() bool { return !c.end.IsZero() && c.failed == "" }

// parseHistory joins the two lines of each operation in what clients of this
// same machine wrote to DTN_HISTORY_FILE. One machine means one clock.
func parseHistory(lines []string) ([]call, error) {
	calls := map[string]*call{}
	var order []string
	for _, line := range lines {
		var r struct {
			Time      time.Time
			Event     string
			OpID      string `json:"op_id"`
			Operation string
			Error     string
			Args      struct {
				File      string
				TrackID   string `json:"track_id"`
				OnlyTrack bool   `json:"only_track"`
			}
			Result json.RawMessage
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("%w: %s", err, line)
		}
		if r.Event == "invoke" {
			calls[r.OpID] = &call{op: r.Operation, start: r.Time, file: r.Args.File, track: r.Args.TrackID, onlyTrack: r.Args.OnlyTrack}
			order = append(order, r.OpID)
			continue
		}
		c := calls[r.OpID]
		if c == nil {
			return nil, fmt.Errorf("an end without a beginning: %s", line)
		}
		c.end, c.failed = r.Time, r.Error
		if c.failed != "" {
			continue
		}
		switch c.op {
		case "upload":
			var v struct {
				TrackID string `json:"track_id"`
			}
			if err := json.Unmarshal(r.Result, &v); err != nil {
				return nil, err
			}
			c.track = v.TrackID
		case "search":
			var v struct {
				Tracks   []string
				Complete bool
			}
			if err := json.Unmarshal(r.Result, &v); err != nil {
				return nil, err
			}
			c.found, c.complete = v.Tracks, v.Complete
		}
	}
	out := make([]call, len(order))
	for i, id := range order {
		out[i] = *calls[id]
	}
	return out, nil
}

// violations checks a history against what docs/decisions.md promises with
// at most two stores down. Every search in it must be for everything.
// Operations that overlap may be seen in either order, so only what ended
// before something else began says anything about it:
//
//   - a complete search does not return a track whose withdrawal was already
//     confirmed, nor another one of the same recording if that was withdrawn;
//   - it does return every track already confirmed that nobody has tried to
//     withdraw;
//   - an upload is not confirmed if the withdrawal of its recording, or of
//     that same track, was confirmed before it began.
func violations(history []call) (bad []string) {
	recording := map[string]string{} // of each track: the file it was uploaded from
	for _, c := range history {
		if c.op == "upload" && c.ok() {
			recording[c.track] = c.file
		}
	}
	covers := func(w call, track string) bool {
		return w.track == track || !w.onlyTrack && recording[w.track] != "" && recording[w.track] == recording[track]
	}
	var withdrawals, uploads []call
	for _, c := range history {
		switch {
		case c.op == "withdraw":
			withdrawals = append(withdrawals, c)
		case c.op == "upload" && c.ok():
			uploads = append(uploads, c)
		}
	}
	for _, s := range history {
		if s.op != "search" || !s.ok() || !s.complete {
			continue
		}
		for _, w := range withdrawals {
			for _, track := range s.found {
				if w.ok() && w.end.Before(s.start) && covers(w, track) {
					bad = append(bad, fmt.Sprintf("a search at %v returned %s, withdrawn %v before", s.start, track, s.start.Sub(w.end)))
				}
			}
		}
		for _, u := range uploads {
			if !u.end.Before(s.start) || slices.Contains(s.found, u.track) {
				continue
			}
			if !slices.ContainsFunc(withdrawals, func(w call) bool { return w.start.Before(s.end) && covers(w, u.track) }) {
				bad = append(bad, fmt.Sprintf("a search at %v missed %s, confirmed %v before", s.start, u.track, s.start.Sub(u.end)))
			}
		}
	}
	for _, u := range uploads {
		for _, w := range withdrawals {
			if w.ok() && w.end.Before(u.start) && covers(w, u.track) {
				bad = append(bad, fmt.Sprintf("an upload at %v confirmed %s, withdrawn %v before", u.start, u.track, u.start.Sub(w.end)))
			}
		}
	}
	return bad
}

// The checker finds each kind of violation, and does not see any where the
// order of the operations is not known. It needs no nodes.
func TestTheHistoryCheckerSeesViolations(t *testing.T) {
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	up := func(from, to int, file, track string) call {
		return call{op: "upload", start: at(from), end: at(to), file: file, track: track}
	}
	withdraw := func(from, to int, track string, only bool) call {
		return call{op: "withdraw", start: at(from), end: at(to), track: track, onlyTrack: only}
	}
	search := func(from, to int, found ...string) call {
		return call{op: "search", start: at(from), end: at(to), found: found, complete: true}
	}
	incomplete := search(5, 6)
	incomplete.complete = false
	uncertain := withdraw(3, 4, "a", false)
	uncertain.failed = "Unavailable"
	for name, c := range map[string]struct {
		history []call
		want    string // in the only violation, or "" for none
	}{
		"withdrawn and gone":              {[]call{up(1, 2, "f", "a"), withdraw(3, 4, "a", false), search(5, 6)}, ""},
		"withdrawn and found":             {[]call{up(1, 2, "f", "a"), withdraw(3, 4, "a", false), search(5, 6, "a")}, "returned a"},
		"found while it is withdrawn":     {[]call{up(1, 2, "f", "a"), withdraw(3, 6, "a", false), search(4, 5, "a")}, ""},
		"missing while it is withdrawn":   {[]call{up(1, 2, "f", "a"), withdraw(3, 6, "a", false), search(4, 5)}, ""},
		"another track of the recording":  {[]call{up(1, 2, "f", "a"), up(1, 2, "f", "b"), withdraw(3, 4, "a", false), search(5, 6, "b")}, "returned b"},
		"only the track":                  {[]call{up(1, 2, "f", "a"), up(1, 2, "f", "b"), withdraw(3, 4, "a", true), search(5, 6, "b")}, ""},
		"only the track, and both gone":   {[]call{up(1, 2, "f", "a"), up(1, 2, "f", "b"), withdraw(3, 4, "a", true), search(5, 6)}, "missed b"},
		"confirmed and missing":           {[]call{up(1, 2, "f", "a"), search(3, 4)}, "missed a"},
		"missing before it is confirmed":  {[]call{up(1, 4, "f", "a"), search(2, 3)}, ""},
		"missing in an incomplete search": {[]call{up(1, 2, "f", "a"), incomplete}, ""},
		"an uncertain withdrawal, found":  {[]call{up(1, 2, "f", "a"), uncertain, search(5, 6, "a")}, ""},
		"an uncertain withdrawal, gone":   {[]call{up(1, 2, "f", "a"), uncertain, search(5, 6)}, ""},
		"uploaded after the withdrawal":   {[]call{up(1, 2, "f", "a"), withdraw(3, 4, "a", false), up(5, 6, "f", "b")}, "confirmed b"},
		"uploaded during the withdrawal":  {[]call{up(1, 2, "f", "a"), withdraw(3, 5, "a", false), up(4, 6, "f", "b")}, ""},
	} {
		got := violations(c.history)
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
