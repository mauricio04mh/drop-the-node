package tests

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/playback"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

const storeConcurrency = 8 // the default of DTN_STORE_CONCURRENCY

// metadata is that of a track nobody has to look at.
func metadata(title string) objects.Metadata {
	return objects.Metadata{Title: title, Artist: "e2e", License: "CC0-1.0"}
}

// listen plays a track to its end without sound.
func listen(ctx context.Context, u user, track string) (playback.Summary, error) {
	s, err := u.OpenPlayback(ctx, track, &playback.Headless{})
	if err != nil {
		return playback.Summary{}, err
	}
	s.Start()
	return s.Wait(), nil
}

// usage is what the stores did between two moments, all together except for
// the reads.
type usage struct {
	peak             int // requests that one store had at once, sampled
	rejected, copied int64
	reads            map[string]int64 // objects served by each store
}

// busiest is the part of the reads that the most loaded store served.
func (u usage) busiest() float64 {
	var most, total int64
	for _, n := range u.reads {
		most, total = max(most, n), total+n
	}
	return float64(most) / float64(max(1, total))
}

// watch samples the stores until stop is called. It leaves out those that the
// test is going to turn off.
func watch(t *testing.T, except ...string) (stop func() usage) {
	t.Helper()
	conns, _ := connectAs(t, "admin")
	all := func() usage {
		u := usage{reads: map[string]int64{}}
		for name, conn := range conns {
			if slices.Contains(except, name) {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			st, err := conn.Stats(ctx, rpc.Call{OpID: "e2e-stats", Attempt: 1})
			cancel()
			if err != nil {
				t.Errorf("stats of %s: %v", name, err) // answered even when saturated
				continue
			}
			u.peak = max(u.peak, st.InFlight)
			u.rejected += st.RejectedForeground
			u.copied += st.Repair.Copied
			u.reads[name] = st.Calls["get"].Results["ok"]
		}
		return u
	}
	before := all()
	peak := 0
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-quit:
				return
			case <-time.After(50 * time.Millisecond):
				peak = max(peak, all().peak)
			}
		}
	}()
	return func() usage {
		close(quit)
		<-done
		u := all()
		u.peak = peak
		u.rejected -= before.rejected
		u.copied -= before.copied
		for name := range u.reads {
			u.reads[name] -= before.reads[name]
		}
		return u
	}
}

// takeAway adds 20 ms to everything the nodes send, as if they were in another
// city, until the test ends.
func takeAway(t *testing.T, names []string) {
	t.Helper()
	t.Cleanup(func() { cluster(t, "heal") })
	for _, name := range names {
		cluster(t, "netem", name, "delay", "20ms")
	}
}

// Many listen at once, all to the same track (L) or each to a different one
// (D), while someone uploads and someone searches: nobody notices the others,
// and no store carries much more than its part.
func TestLoad(t *testing.T) {
	_, names := disposable(t, nil)
	uploader, searcher := newUser(t, "uploader", nil), newUser(t, "listener", nil)
	const most = 32
	tracks := make([]string, most) // the first one is the popular one
	for i := range tracks {
		title := fmt.Sprintf("catalogue %d", i)
		if i == 0 {
			title = "popular"
		}
		var err error
		if tracks[i], err = uploader.Upload(t.Context(), tone(t, t.TempDir(), 24), metadata(title)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name     string
		n        int
		distinct bool
		far      bool // the nodes take 20 ms more to answer
	}{{"L1", 1, false, false}, {"L8", 8, false, false}, {"D8", 8, true, false}, {"L32", most, false, false},
		{"D32", most, true, false}, {"L32N", most, false, true}} {
		n := c.n
		t.Run(c.name, func(t *testing.T) {
			if c.far {
				takeAway(t, names)
			}
			listeners := make([]user, n)
			for i := range listeners {
				listeners[i] = newUser(t, "listener", nil)
			}
			songs := make([]string, 40)
			for i := range songs {
				songs[i] = tone(t, t.TempDir(), 6)
			}
			stop := watch(t)
			ctx, cancel := context.WithCancel(t.Context())
			var others sync.WaitGroup
			var uploads, searches []time.Duration
			others.Go(func() {
				for i, song := range songs {
					if ctx.Err() != nil {
						return
					}
					started := time.Now()
					// Not ctx: an upload under way is finished, not cut.
					if _, err := uploader.Upload(t.Context(), song, metadata(fmt.Sprintf("background %s %d", c.name, i))); err != nil {
						t.Errorf("upload under load: %v", err)
						return
					}
					uploads = append(uploads, time.Since(started))
					time.Sleep(500 * time.Millisecond)
				}
			})
			others.Go(func() {
				for ctx.Err() == nil {
					started := time.Now()
					r, err := searcher.Search(t.Context(), "popular")
					if err != nil || !r.Complete || len(r.Tracks) != 1 {
						t.Errorf("search under load: %+v, %v", r, err)
						return
					}
					searches = append(searches, time.Since(started))
					time.Sleep(100 * time.Millisecond)
				}
			})

			var wg sync.WaitGroup
			summaries := make([]playback.Summary, n)
			for i, u := range listeners {
				track := tracks[0]
				if c.distinct {
					track = tracks[i]
				}
				wg.Go(func() {
					s, err := listen(t.Context(), u, track)
					if err != nil {
						t.Errorf("listener %d: %v", i, err)
					}
					summaries[i] = s
				})
			}
			wg.Wait()
			cancel()
			others.Wait()
			did := stop()

			finished, stalls, first, extra := 0, 0, 0, 0
			var starts []time.Duration
			for i, s := range summaries {
				if s.Outcome == "finished" && s.SegmentsDelivered == s.SegmentsTotal {
					finished++
				}
				stalls += s.Stalls
				if s.TimeToStart != nil {
					starts = append(starts, time.Duration(*s.TimeToStart*float64(time.Second)))
				}
				a := listeners[i].attempts
				a.mu.Lock() // the requests that lost may still be ending
				first += a.first
				extra += a.extra
				a.mu.Unlock()
			}
			report(t, map[string]any{
				"case": t.Name(), "listeners": n, "distinct_tracks": c.distinct, "far": c.far,
				"reads_by_store": did.reads, "busiest_store": did.busiest(), "finished": finished, "stalls": stalls,
				"start_ms_p50": quantile(starts, 0.5), "start_ms_max": quantile(starts, 1),
				"reads": first, "extra_attempts": extra, "rejected": did.rejected, "peak_in_flight": did.peak,
				"uploads": len(uploads), "upload_ms_p50": quantile(uploads, 0.5), "upload_ms_max": quantile(uploads, 1),
				"searches": len(searches), "search_ms_p50": quantile(searches, 0.5), "search_ms_p95": quantile(searches, 0.95),
			})
			if finished != n || stalls != 0 {
				t.Errorf("%d of %d finished, with %d stalls", finished, n, stalls)
			}
			if part := did.busiest(); n == most && part > 0.3 {
				t.Errorf("one store served %.0f%% of the reads", 100*part)
			}
			if did.peak > storeConcurrency {
				t.Errorf("a store had %d requests at once", did.peak)
			}
		})
	}
}

// reading is what a group of clients got from asking without pause.
type reading struct {
	latencies []time.Duration
	errors    map[string]int
	wrong     int // served, with bytes that are not those of the object
	took      time.Duration
	attempts  *attempts
}

func (r reading) perSecond() float64 { return float64(len(r.latencies)) / r.took.Seconds() }

func (r reading) amplification() float64 {
	return float64(r.attempts.first+r.attempts.extra) / float64(max(1, r.attempts.first))
}

// hammer keeps parallel reads per client under way, each with the time that
// playback gives to one attempt.
func hammer(t *testing.T, clients []user, parallel int, objectIDs []string, d time.Duration) reading {
	t.Helper()
	out := reading{errors: map[string]int{}, attempts: &attempts{suspects: map[string]int{}, outcomes: map[string]int{}}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	started := time.Now()
	for _, u := range clients {
		for range parallel {
			wg.Go(func() {
				for time.Since(started) < d {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					one := time.Now()
					id := objectIDs[rand.IntN(len(objectIDs))]
					data, err := u.stores.Get(ctx, "e2e-overload", id)
					cancel()
					took := time.Since(one)
					mu.Lock()
					if err != nil {
						out.errors[string(dtnerr.ClassOf(err))]++
					} else {
						out.latencies = append(out.latencies, took)
						if ids.Of(data) != id {
							out.wrong++
						}
					}
					mu.Unlock()
				}
			})
		}
	}
	wg.Wait()
	out.took = time.Since(started)
	for _, u := range clients {
		a := u.attempts
		a.mu.Lock()
		out.attempts.first += a.first
		out.attempts.extra += a.extra
		out.attempts.rejections = append(out.attempts.rejections, a.rejections...)
		for why, n := range a.suspects {
			out.attempts.suspects[why] += n
		}
		for how, n := range a.outcomes {
			out.attempts.outcomes[how] += n
		}
		a.mu.Unlock()
	}
	return out
}

// Clients ask for more than the stores admit. The work stays bounded, a busy
// store is not taken for a lost one, whoever is listening does not notice, and
// afterwards everything is as before (F16 and F17).
func TestOverload(t *testing.T) {
	_, names := disposable(t, nil)
	uploader := newUser(t, "uploader", nil)
	track, err := uploader.Upload(t.Context(), tone(t, t.TempDir(), 60), metadata("overload"))
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	raw, err := uploader.stores.Get(short, "e2e-manifest", track)
	if err != nil {
		t.Fatal(err)
	}
	var segments []string
	for _, s := range objects.DecodeObject(raw).Manifest.Segments {
		segments = append(segments, s.ID)
	}
	held := map[string]int{} // segments that each store has to have
	for _, id := range segments {
		for _, name := range placement.Order(id, names)[:replicas] {
			held[name]++
		}
	}
	victims := slices.SortedFunc(slices.Values(names), func(a, b string) int { return held[b] - held[a] })
	const parallel, during = 8, 15 * time.Second
	show := func(name string, clients int, r reading, more map[string]any) {
		line := map[string]any{
			"case": name, "clients": clients, "reads_in_flight": clients * parallel, "served": len(r.latencies),
			"served_per_s": r.perSecond(), "errors": r.errors, "ms_p50": quantile(r.latencies, 0.5),
			"ms_p95": quantile(r.latencies, 0.95), "ms_p99": quantile(r.latencies, 0.99),
			"wrong": r.wrong, "amplification": r.amplification(), "extra_attempts": r.attempts.extra, "suspects": r.attempts.suspects, "outcomes": r.attempts.outcomes,
			"rejections": len(r.attempts.rejections), "rejection_ms_p50": quantile(r.attempts.rejections, 0.5),
			"rejection_ms_p95": quantile(r.attempts.rejections, 0.95), "rejection_ms_p99": quantile(r.attempts.rejections, 0.99),
		}
		for k, v := range more {
			line[k] = v
		}
		report(t, line)
	}

	for _, c := range []struct {
		name   string
		n      int
		budget string // DTN_RETRY_BUDGET, if not the default
		kill   int    // nodes that are off all along
		far    bool   // the nodes take 20 ms more to answer
	}{{"S1", 1, "", 0, false}, {"S8", 8, "", 0, false}, {"S32", 32, "", 0, false},
		{"S8B", 8, "100", 0, false}, {"S32B", 32, "100", 0, false}, {"S32K", 32, "", 1, false}, {"S32KK", 32, "", 2, false},
		{"S1N", 1, "", 0, true}, {"S32N", 32, "", 0, true}} {
		n := c.n
		t.Run(c.name, func(t *testing.T) {
			if c.budget != "" {
				t.Setenv("DTN_RETRY_BUDGET", c.budget)
			}
			if c.far {
				takeAway(t, names)
			}
			clients := make([]user, n)
			for i := range clients {
				clients[i] = newUser(t, "listener", nil)
			}
			listener := newUser(t, "listener", nil)
			after := newUser(t, "listener", nil)
			// Back in less than DTN_STORE_LOST_SECONDS: nothing to repair.
			off := victims[:c.kill]
			stop := watch(t, off...)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			for _, victim := range off {
				cluster(t, "kill", victim)
			}
			var heard playback.Summary
			var wg sync.WaitGroup
			wg.Go(func() {
				var err error
				if heard, err = listen(ctx, listener, track); err != nil {
					t.Errorf("listening: %v", err)
				}
			})
			r := hammer(t, clients, parallel, segments, during)
			for _, victim := range off {
				cluster(t, "start", victim)
			}
			calm := hammer(t, []user{after}, parallel, segments, 5*time.Second)
			wg.Wait()
			did := stop()
			show(t.Name(), n, r, map[string]any{
				"rejected": did.rejected, "peak_in_flight": did.peak, "repair_copies": did.copied, "off": off, "far": c.far,
				"reads_by_store": did.reads, "busiest_store": did.busiest(),
				"listener": heard.Outcome, "listener_stalls": heard.Stalls, "listener_start_s": heard.TimeToStart,
			})
			show(t.Name()+"/after", 1, calm, nil)

			for class := range r.errors {
				if class != string(dtnerr.ClassUnavailable) {
					t.Errorf("%d reads ended in %q", r.errors[class], class)
				}
			}
			if len(calm.errors) != 0 {
				t.Errorf("after the overload: %v", calm.errors)
			}
			if did.peak > storeConcurrency {
				t.Errorf("a store had %d requests at once", did.peak)
			}
			if r.wrong+calm.wrong != 0 {
				t.Errorf("%d reads with the wrong bytes", r.wrong+calm.wrong)
			}
			if c.kill == 0 && did.copied != 0 {
				t.Errorf("%d copies: a busy store was given for lost", did.copied)
			}
			// What the budget promises: only a store that rejects the request,
			// does not have the object or does not answer adds attempts beyond it.
			if limit := n*20 + len(r.latencies)/5 + len(r.attempts.rejections) + r.attempts.outcomes[string(dtnerr.ClassNotFound)] + total(r.attempts.suspects); c.budget == "" && r.attempts.extra > limit {
				t.Errorf("%d attempts more than reads, and the budget allows %d", r.attempts.extra, limit)
			}
			if heard.Outcome != "finished" || heard.Stalls != 0 {
				t.Errorf("the listener: %+v", heard)
			}
		})
	}
}

// Eight tracks are uploaded at once. The stores refuse part of the writes, and
// that alone never moves a replica away from where every reader looks first. A
// write that exceeds its timeout does, by design: its store becomes suspect.
func TestUploadBurst(t *testing.T) {
	conns, names := disposable(t, nil)
	const n = 8
	users, songs := make([]user, n), make([]string, n)
	for i := range users {
		users[i], songs[i] = newUser(t, "uploader", nil), tone(t, t.TempDir(), 12)
	}
	stop := watch(t)
	var wg sync.WaitGroup
	var failed atomic.Int32
	took := make([]time.Duration, n)
	started := time.Now()
	for i, u := range users {
		wg.Go(func() {
			if _, err := u.Upload(t.Context(), songs[i], metadata(fmt.Sprintf("burst %d", i))); err != nil {
				failed.Add(1)
				t.Errorf("upload %d: %v", i, err)
			}
			took[i] = time.Since(started)
		})
	}
	wg.Wait()
	did := stop()
	has := holders(t, conns)
	if len(has) != len(names) {
		t.Fatalf("only %d inventories", len(has))
	}
	all := map[string]bool{}
	for _, h := range has {
		for id := range h {
			all[id] = true
		}
	}
	short, misplaced := 0, 0
	for id := range all {
		if copies(has, id) < replicas {
			short++
		}
		if slices.ContainsFunc(placement.Order(id, names)[:replicas], func(name string) bool { return !has[name][id] }) {
			misplaced++
		}
	}
	suspects := map[string]int{}
	for _, u := range users {
		u.attempts.mu.Lock()
		for why, k := range u.attempts.suspects {
			suspects[why] += k
		}
		u.attempts.mu.Unlock()
	}
	report(t, map[string]any{
		"case": t.Name(), "uploads": n, "failed": failed.Load(), "ms_p50": quantile(took, 0.5), "ms_max": quantile(took, 1),
		"objects": len(all), "short_of_replicas": short, "misplaced": misplaced,
		"rejected": did.rejected, "peak_in_flight": did.peak, "suspects": suspects,
	})
	if short != 0 {
		t.Errorf("%d of %d objects lack replicas", short, len(all))
	}
	if misplaced != 0 && len(suspects) == 0 {
		t.Errorf("%d of %d objects are out of place and no store was suspect", misplaced, len(all))
	}
	if did.peak > storeConcurrency {
		t.Errorf("a store had %d requests at once", did.peak)
	}
}

func total(counts map[string]int) (n int) {
	for _, c := range counts {
		n += c
	}
	return n
}
