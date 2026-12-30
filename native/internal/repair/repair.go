// Package repair gives the system back its lost replicas and removes the
// copies nobody needs. It runs inside every store, so there is no process
// that recovery depends on: while one store lives, somebody repairs.
//
// It is anti-entropy by comparing inventories. In each round the store asks
// all the others, in one request each, for their inventory, manifests and
// tombstones, decides what falls to it (plan) and does it. Two loops drive it:
//
//   - probe pings the others, to notice who went, who came back and who has
//     been silent for so long that it counts as lost;
//   - rounds runs one every Interval, and soon after probe notices something.
//
// Copying an immutable object is idempotent, so rounds of several stores and
// uploads overlap without coordination. All of it is background work: a
// saturated store rejects it before it rejects a client.
package repair

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// Config are the times and limits of the repair.
type Config struct {
	Interval      time.Duration // between rounds
	ProbeInterval time.Duration
	StoreLost     time.Duration // silence after which a store counts as lost
	Grace         time.Duration // least age of a copy to be removed
	Timeout       time.Duration // of a request, besides what its size takes
	MinWriteRate  float64       // bytes per second a healthy store writes at least
	Parallel      int           // copies at once
}

// Repairer repairs on behalf of one store.
type Repairer struct {
	cfg      Config
	store    *store.Store
	names    []string
	replicas int
	log      *slog.Logger
	trigger  chan string // why a round should run soon

	mu    sync.Mutex
	peers map[string]*peer     // every member but this store
	short map[string]time.Time // own objects that lack copies, and since when
}

// peer is what this store remembers of another one.
type peer struct {
	conn        *rpc.Conn
	startID     string          // of its last answer; empty if it never gave one
	silentSince time.Time       // of the first unanswered probe; zero if it answers
	lost        bool            // silent for StoreLost
	inventory   map[string]bool // the last one it gave; nil if it never did
}

// New prepares the repair of st. Close frees its connections.
func New(st *store.Store, m members.Members, params rpc.Params, creds *identity.Credentials, cfg Config, log *slog.Logger) (*Repairer, error) {
	r := &Repairer{
		cfg: cfg, store: st, names: m.Names(), replicas: params.Replicas, log: log,
		trigger: make(chan string, 1), peers: map[string]*peer{},
	}
	for _, s := range m.Stores {
		if s.Name == st.Name() {
			continue
		}
		conn, err := rpc.Dial(s.Name, s.Address, params, creds)
		if err != nil {
			r.Close()
			return nil, err
		}
		r.peers[s.Name] = &peer{conn: conn}
	}
	return r, nil
}

// Close ends the connections to the other stores.
func (r *Repairer) Close() {
	for _, p := range r.peers {
		p.conn.Close()
	}
}

// Run repairs until ctx ends.
func (r *Repairer) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		tick := time.NewTicker(r.cfg.ProbeInterval)
		defer tick.Stop()
		for {
			r.Probe(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	// The first one at a random moment, and the rest not quite periodic, so
	// that stores started together do not all work at once.
	wait := time.Duration(mrand.Float64() * float64(r.cfg.Interval))
	for {
		reason := "periodic"
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case reason = <-r.trigger:
			// Every store has noticed the same thing at about the same time.
			if !sleep(ctx, time.Duration(mrand.Float64()*float64(r.cfg.Timeout))) {
				return
			}
		}
		r.Round(ctx, reason)
		wait = time.Duration((0.75 + mrand.Float64()/2) * float64(r.cfg.Interval))
	}
}

// ---------------------------------------------------------------------------
// Who is there

// Probe pings every other store once, and asks for a round if one went, came
// back, restarted or has just been silent for StoreLost. This decision is
// separate from the suspicion of the clients: it is slow, because it moves
// data.
func (r *Repairer) Probe(ctx context.Context) {
	var wg sync.WaitGroup
	for name, p := range r.peers {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
			defer cancel()
			info, err := p.conn.Handshake(ctx, rpc.Call{OpID: "probe", Attempt: 1, Priority: store.Background})
			if errors.Is(ctx.Err(), context.Canceled) {
				return // this store is stopping
			}
			r.probed(name, info, err)
		})
	}
	wg.Wait()
}

func (r *Repairer) probed(name string, info store.PingInfo, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.peers[name]
	if err != nil {
		if p.silentSince.IsZero() {
			p.silentSince = time.Now()
			r.notice("store silent", name, "error", err.Error())
		} else if silent := time.Since(p.silentSince); !p.lost && silent >= r.cfg.StoreLost {
			p.lost = true
			r.notice("store lost", name, "silent_s", silent.Seconds())
		}
		return
	}
	switch {
	case !p.silentSince.IsZero():
		r.notice("store back", name, "peer_incarnation", info.Incarnation, "silent_s", time.Since(p.silentSince).Seconds())
	case p.startID != "" && p.startID != info.StartID:
		// It went and came back between two probes: it may have missed writes,
		// or lost its disk, and then its incarnation can be the same as before.
		r.notice("store restarted", name, "peer_incarnation", info.Incarnation)
	}
	p.startID, p.silentSince, p.lost = info.StartID, time.Time{}, false
}

func (r *Repairer) notice(event, name string, attrs ...any) {
	r.log.Info(event, append([]any{"peer", name}, attrs...)...)
	select {
	case r.trigger <- event:
	default: // one is already due
	}
}

// presumption returns whether each store that did not answer still counts as
// a holder of an object. Until it is lost, the replicas of its last inventory
// do, so a store that restarts or is away for a moment causes no copies. If
// this store has never had an inventory of it, because it started later, it
// presumes the objects are where placement puts them: otherwise starting the
// whole system would copy everything again.
func (r *Repairer) presumption() func(name, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	known := map[string]map[string]bool{}
	for name, p := range r.peers {
		if !p.lost {
			known[name] = p.inventory
		}
	}
	return func(name, id string) bool {
		inventory, counts := known[name]
		if !counts {
			return false
		}
		if inventory == nil {
			return slices.Contains(placement.Order(id, r.names)[:r.replicas], name)
		}
		return inventory[id]
	}
}

// ---------------------------------------------------------------------------
// A round

// Report is what a round saw and did.
type Report struct {
	OpID     string
	Reason   string
	Silent   []string // did not answer; their last inventory counts
	Lost     []string // did not answer and count no more
	Objects  int      // in this store
	Copied   int
	Relieved int // of those copied, the ones another store had to make
	Failed   int // copies that will be tried again in the next round
	Unused   int // own copies removed because no track uses them
	Extra    int // own copies removed because there were too many
	Duration time.Duration
}

// Round compares inventories once and does what falls to this store.
func (r *Repairer) Round(ctx context.Context, reason string) (Report, error) {
	started := time.Now()
	report := Report{OpID: opID(), Reason: reason}
	surveys, err := r.survey(ctx, report.OpID)
	if err != nil {
		r.log.Info("repair round failed", "op_id", report.OpID, "reason", reason, "error", err.Error())
		return report, err
	}
	r.mu.Lock()
	for _, name := range r.names {
		if _, ok := surveys[name]; ok {
			continue
		}
		if r.peers[name].lost {
			report.Lost = append(report.Lost, name)
		} else {
			report.Silent = append(report.Silent, name)
		}
	}
	r.mu.Unlock()

	report.Objects = len(surveys[r.store.Name()].Inventory)
	restore, remove, short := plan(view{
		self: r.store.Name(), names: r.names, replicas: r.replicas, grace: r.cfg.Grace,
		surveys: surveys, presumed: r.presumption(), relief: reliefRounds * r.cfg.Interval,
		overdue: func(id string) time.Duration {
			if since, ok := r.shortSince(id); ok {
				return started.Sub(since)
			}
			return 0
		},
	})
	r.noteShort(short, started)
	bytes := r.restore(ctx, restore, &report)
	r.remove(ctx, remove, &report)
	report.Duration = time.Since(started)
	r.store.RecordRepair(store.RepairStats{
		Rounds: 1, Copied: int64(report.Copied), CopiedBytes: bytes, Failed: int64(report.Failed),
		Unused: int64(report.Unused), Extra: int64(report.Extra), Pending: int64(report.Failed),
	})
	r.log.Info("repair round", "op_id", report.OpID, "reason", reason, "silent", report.Silent, "lost", report.Lost,
		"objects", report.Objects, "copied", report.Copied, "copied_bytes", bytes, "relieved", report.Relieved, "failed", report.Failed,
		"unused", report.Unused, "extra", report.Extra, "ms", report.Duration.Milliseconds())
	return report, nil
}

// reliefRounds is how many intervals a store lets another one try before it
// makes its copies. A round may take 1.25 intervals to come, so in two the
// other has had one for sure.
const reliefRounds = 2

func (r *Repairer) shortSince(id string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	since, ok := r.short[id]
	return since, ok
}

// noteShort remembers since when each object lacks copies, and forgets those
// that no longer do.
func (r *Repairer) noteShort(ids []string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	short := make(map[string]time.Time, len(ids))
	for _, id := range ids {
		since, ok := r.short[id]
		if !ok {
			since = now
		}
		short[id] = since
	}
	r.short = short
}

// survey asks every store at once, itself included. The answer of a store is
// one request, so one that hangs costs a timeout and leaves out only itself.
func (r *Repairer) survey(ctx context.Context, op string) (map[string]store.Survey, error) {
	var mu sync.Mutex
	surveys := map[string]store.Survey{}
	var wg sync.WaitGroup
	for name, p := range r.peers {
		wg.Go(func() {
			s, err := patiently(ctx, func(attempt int) (store.Survey, error) {
				ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
				defer cancel()
				return p.conn.Survey(ctx, rpc.Call{OpID: op, Attempt: attempt, Priority: store.Background})
			})
			if err != nil {
				return
			}
			inventory := make(map[string]bool, len(s.Inventory))
			for _, i := range s.Inventory {
				inventory[i.ID] = true
			}
			mu.Lock()
			surveys[name] = s
			mu.Unlock()
			r.mu.Lock()
			p.inventory = inventory
			r.mu.Unlock()
		})
	}
	own, err := patiently(ctx, func(int) (store.Survey, error) { return r.store.Survey(ctx, store.Background, op) })
	wg.Wait()
	surveys[r.store.Name()] = own
	return surveys, err
}

// restore makes the copies, a few at a time, and returns their bytes.
func (r *Repairer) restore(ctx context.Context, all []restoration, report *Report) (bytes int64) {
	type job struct {
		id       string
		size     int64
		target   string
		relieves string
	}
	jobs := make(chan job)
	var mu sync.Mutex
	down := map[string]bool{} // failed in this round: do not wait for it again
	var wg sync.WaitGroup
	for range r.cfg.Parallel {
		wg.Go(func() {
			for j := range jobs {
				mu.Lock()
				skip := down[j.target]
				mu.Unlock()
				var err error
				if !skip && ctx.Err() == nil {
					err = r.copy(ctx, report.OpID, j.id, j.size, j.target, j.relieves)
				}
				mu.Lock()
				switch {
				case skip || ctx.Err() != nil:
					report.Failed++
				case err != nil:
					report.Failed++
					var local *localError
					if !errors.As(err, &local) && !dtnerr.IsSaturated(err) {
						down[j.target] = true
					}
				default:
					report.Copied++
					if j.relieves != "" {
						report.Relieved++
					}
					bytes += j.size
				}
				mu.Unlock()
			}
		})
	}
	for _, o := range all {
		for _, target := range o.targets {
			jobs <- job{o.id, o.size, target, o.relieves}
		}
	}
	close(jobs)
	wg.Wait()
	return bytes
}

// localError is a failure of this store's own copy; the target is not to blame.
type localError struct{ error }

func (e *localError) Unwrap() error { return e.error }

// copy sends this store's copy to target, which checks its hash like any
// other write. The object goes through in parts and never whole in memory.
func (r *Repairer) copy(ctx context.Context, op, id string, size int64, target, relieves string) error {
	timeout := r.cfg.Timeout + time.Duration(float64(size)/r.cfg.MinWriteRate*float64(time.Second))
	stored, err := patiently(ctx, func(attempt int) (store.Stored, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		src, w := io.Pipe()
		read := make(chan error, 1)
		go func() {
			err := r.store.GetTo(ctx, store.Background, op, id, w)
			w.CloseWithError(err) // nil gives io.EOF
			read <- err
		}()
		stored, err := r.peers[target].conn.Put(ctx, rpc.Call{OpID: op, Attempt: attempt, Priority: store.Background}, id, src)
		src.CloseWithError(errTaken) // the target may not have needed all of it
		rerr := <-read
		if err != nil && rerr != nil && (dtnerr.IsSaturated(rerr) || dtnerr.ClassOf(rerr) == dtnerr.ClassCorrupt || dtnerr.ClassOf(rerr) == dtnerr.ClassNotFound) {
			return "", &localError{rerr}
		}
		return stored, err
	})
	result := string(stored)
	if err != nil {
		result = err.Error()
	}
	attrs := []any{"op_id", op, "id", id, "to", target, "bytes", size, "result", result}
	if relieves != "" {
		attrs = append(attrs, "relieves", relieves)
	}
	r.log.Info("copy", attrs...)
	return err
}

var errTaken = errors.New("the target has answered")

// remove deletes this store's own copies. The store checks the age again
// under its lock, so a copy written since the inventory stays.
func (r *Repairer) remove(ctx context.Context, all []removal, report *Report) {
	for _, x := range all {
		reason, err := patiently(ctx, func(int) (store.DeleteReason, error) {
			return r.store.DeleteIfOlder(ctx, store.Background, report.OpID, x.id, r.cfg.Grace)
		})
		if err != nil || reason != store.Deleted {
			continue
		}
		r.log.Info("removed", "op_id", report.OpID, "id", x.id, "reason", string(x.reason))
		if x.reason == unused {
			report.Unused++
		} else {
			report.Extra++
		}
	}
}

// ---------------------------------------------------------------------------

const (
	patience   = 8 // attempts
	firstPause = 50 * time.Millisecond
	maxPause   = 2 * time.Second
)

// patiently repeats f while it is rejected as saturated: background work has
// few slots in each store, and several stores repair at once.
func patiently[T any](ctx context.Context, f func(attempt int) (T, error)) (T, error) {
	for attempt := 1; ; attempt++ {
		v, err := f(attempt)
		if err == nil || !dtnerr.IsSaturated(err) || attempt == patience {
			return v, err
		}
		pause := min(maxPause, firstPause<<(attempt-1))
		if !sleep(ctx, time.Duration((0.5+mrand.Float64()/2)*float64(pause))) {
			return v, err
		}
	}
}

// sleep reports whether it slept to the end.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func opID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "repair-" + hex.EncodeToString(b)
}
