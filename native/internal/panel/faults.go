package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
)

// faultTimeout is how long one fault may take to be caused: those of the
// network start a container per node.
const faultTimeout = time.Minute

// faults causes the faults of the fault model with the orders of cluster.sh,
// one at a time, and remembers those that last, for the page to show. It does
// not know about the faults caused from a terminal.
type faults struct {
	run   func(ctx context.Context, args ...string) error // nil: this panel causes none
	names []string

	turn   sync.Mutex // one order at a time
	mu     sync.Mutex
	active map[string][]string // store: off, frozen, isolated, slow
}

func (f *faults) view() map[string][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]string{}
	for name, marks := range f.active {
		out[name] = slices.Clone(marks)
	}
	return out
}

func (f *faults) mark(store, what string) {
	f.unmark(store, what)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active[store] = append(f.active[store], what)
}

func (f *faults) unmark(store string, what ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active[store] = slices.DeleteFunc(f.active[store], func(m string) bool { return slices.Contains(what, m) })
}

// groups are those of a partition that leaves each of these stores alone, and
// the client with the rest.
func (f *faults) groups(alone []string) []string {
	rest := []string{"client"}
	for _, name := range f.names {
		if !slices.Contains(alone, name) {
			rest = append(rest, name)
		}
	}
	return append([]string{strings.Join(rest, ",")}, alone...)
}

func (f *faults) isolated() (out []string) {
	for name, marks := range f.view() {
		if slices.Contains(marks, "isolated") {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (p *Panel) fault(r *http.Request) (any, error) {
	f := p.faults
	if f.run == nil {
		return nil, dtnerr.Forbidden("this panel does not cause faults: start it with --faults")
	}
	var body struct {
		Order string `json:"order"`
		Store string `json:"store"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&body); err != nil {
		return nil, dtnerr.Invalid("the body must be {\"order\": ..., \"store\": ...}")
	}
	if body.Order != "heal" && !slices.Contains(f.names, body.Store) {
		return nil, dtnerr.Invalid("no such store: %q", body.Store)
	}
	f.turn.Lock()
	defer f.turn.Unlock()
	// Half a partition would be worse than one the page did not wait for.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), faultTimeout)
	defer cancel()

	store, result := body.Store, map[string]any{"ok": true}
	args := []string{body.Order, store}
	switch body.Order {
	case "crash", "kill", "start", "lose-disk", "freeze", "resume":
	case "slow":
		args = []string{"netem", store, "delay", "300ms"}
	case "isolate":
		alone := f.isolated()
		if !slices.Contains(alone, store) {
			alone = append(alone, store)
		}
		slices.Sort(alone)
		args = append([]string{"partition"}, f.groups(alone)...)
	case "heal":
		args = []string{"heal"}
	case "corrupt":
		segment, id, ok := p.nextFrom(store)
		if !ok {
			return nil, dtnerr.NotFound("%s is not the preferred store of any segment still to be read", store)
		}
		args = append(args, id)
		result["segment"] = segment
	default:
		return nil, dtnerr.Invalid("unknown fault: %q", body.Order)
	}
	p.o.Log.Info("fault", "args", args)
	if err := f.run(ctx, args...); err != nil {
		return nil, dtnerr.Unavailable("%v", err)
	}
	switch body.Order {
	case "kill":
		f.unmark(store, "frozen", "slow")
		f.mark(store, "off")
	case "start", "lose-disk": // a new network: without its delay, but still ignored by the others
		f.unmark(store, "off", "frozen", "slow")
	case "crash", "resume":
		f.unmark(store, "frozen")
	case "freeze":
		f.mark(store, "frozen")
	case "slow":
		f.mark(store, "slow")
	case "isolate":
		f.mark(store, "isolated")
	case "heal":
		for _, name := range f.names {
			f.unmark(name, "isolated", "slow")
		}
	}
	return result, nil
}

// nextFrom is the next segment to be read that prefers a store: damaging that
// copy shows how the player notices and takes another.
func (p *Panel) nextFrom(store string) (index int, id string, ok bool) {
	p.mu.Lock()
	s := p.session
	p.mu.Unlock()
	if s == nil {
		return 0, "", false
	}
	if st := s.Status().State; st == "finished" || st == "failed" || st == "stopped" {
		return 0, "", false
	}
	next := 0
	for _, e := range s.Events() {
		if e.Kind == "segment_received" {
			next = max(next, e.Segment+1)
		}
	}
	for i, seg := range s.Manifest().Segments {
		if i >= next && placement.Order(seg.ID, p.names)[0] == store {
			return i, seg.ID, true
		}
	}
	return 0, "", false
}
