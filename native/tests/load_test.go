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

// counters are those of the five stores together.
type counters struct{ rejected, copied, rounds int64 }

// watch samples the stores until stop is called, which returns the most
// requests one of them had at once and what the counters grew meanwhile.
func watch(t *testing.T) (stop func() (peak int, grown counters)) {
	t.Helper()
	conns, _ := connectAs(t, "admin")
	all := func() (peak int, c counters) {
		for name, conn := range conns {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			st, err := conn.Stats(ctx, rpc.Call{OpID: "e2e-stats", Attempt: 1})
			cancel()
			if err != nil {
				t.Errorf("stats of %s: %v", name, err) // answered even when saturated
				continue
			}
			peak = max(peak, st.InFlight)
			c.rejected += st.RejectedForeground
			c.copied += st.Repair.Copied
			c.rounds += st.Repair.Rounds
		}
		return peak, c
	}
	_, before := all()
	var peak int
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-quit:
				return
			case <-time.After(50 * time.Millisecond):
				p, _ := all()
				peak = max(peak, p)
			}
		}
	}()
	return func() (int, counters) {
		close(quit)
		<-done
		_, after := all()
		return peak, counters{after.rejected - before.rejected, after.copied - before.copied, after.rounds - before.rounds}
	}
}

// Many listen to the same track at once, while someone uploads and someone
// searches: nobody notices the others.
func TestLoad(t *testing.T) {
	disposable(t, nil)
	uploader, searcher := newUser(t, "uploader", nil), newUser(t, "listener", nil)
	track, err := uploader.Upload(t.Context(), tone(t, t.TempDir(), 24), metadata("popular"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 8, 32} {
		t.Run(fmt.Sprintf("L%d", n), func(t *testing.T) {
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
					if _, err := uploader.Upload(t.Context(), song, metadata(fmt.Sprintf("background %d %d", n, i))); err != nil {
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
			peak, grown := stop()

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
				first += listeners[i].attempts.first
				extra += listeners[i].attempts.extra
			}
			report(t, map[string]any{
				"case": t.Name(), "listeners": n, "finished": finished, "stalls": stalls,
				"start_ms_p50": quantile(starts, 0.5), "start_ms_max": quantile(starts, 1),
				"reads": first, "extra_attempts": extra, "rejected": grown.rejected, "peak_in_flight": peak,
				"uploads": len(uploads), "upload_ms_p50": quantile(uploads, 0.5), "upload_ms_max": quantile(uploads, 1),
				"searches": len(searches), "search_ms_p50": quantile(searches, 0.5), "search_ms_p95": quantile(searches, 0.95),
			})
			if finished != n || stalls != 0 {
				t.Errorf("%d of %d finished, with %d stalls", finished, n, stalls)
			}
			if peak > storeConcurrency {
				t.Errorf("a store had %d requests at once", peak)
			}
		})
	}
}

// reading is what a group of clients got from asking without pause.
type reading struct {
	latencies []time.Duration
	errors    map[string]int
	took      time.Duration
	attempts  *attempts
}

func (r reading) perSecond() float64 { return float64(len(r.latencies)) / r.took.Seconds() }

func (r reading) amplification() float64 {
	return float64(r.attempts.first+r.attempts.extra) / float64(max(1, r.attempts.first))
}

// hammer keeps parallel reads per client under way, each with the time that
// playback gives to one attempt.
func hammer(t *testing.T, clients []user, parallel int, ids []string, d time.Duration) reading {
	t.Helper()
	out := reading{errors: map[string]int{}, attempts: &attempts{suspects: map[string]int{}}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	started := time.Now()
	for _, u := range clients {
		for range parallel {
			wg.Go(func() {
				for time.Since(started) < d {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					one := time.Now()
					_, err := u.stores.Get(ctx, "e2e-overload", ids[rand.IntN(len(ids))])
					cancel()
					took := time.Since(one)
					mu.Lock()
					if err != nil {
						out.errors[string(dtnerr.ClassOf(err))]++
					} else {
						out.latencies = append(out.latencies, took)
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
		out.attempts.saturated += a.saturated
		for why, n := range a.suspects {
			out.attempts.suspects[why] += n
		}
		a.mu.Unlock()
	}
	return out
}

// Clients ask for more than the stores admit. The work stays bounded, a busy
// store is not taken for a lost one, whoever is listening does not notice, and
// afterwards everything is as before (F16 and F17).
func TestOverload(t *testing.T) {
	disposable(t, nil)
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
	const parallel, during = 8, 15 * time.Second
	show := func(name string, clients int, r reading, more map[string]any) {
		line := map[string]any{
			"case": name, "clients": clients, "reads_in_flight": clients * parallel, "served": len(r.latencies),
			"served_per_s": r.perSecond(), "errors": r.errors, "ms_p50": quantile(r.latencies, 0.5),
			"ms_p95": quantile(r.latencies, 0.95), "ms_p99": quantile(r.latencies, 0.99),
			"amplification": r.amplification(), "saturated_answers": r.attempts.saturated, "suspects": r.attempts.suspects,
		}
		for k, v := range more {
			line[k] = v
		}
		report(t, line)
	}

	for _, n := range []int{1, 8, 32} {
		t.Run(fmt.Sprintf("S%d", n), func(t *testing.T) {
			clients := make([]user, n)
			for i := range clients {
				clients[i] = newUser(t, "listener", nil)
			}
			listener := newUser(t, "listener", nil)
			stop := watch(t)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			var heard playback.Summary
			var wg sync.WaitGroup
			wg.Go(func() {
				var err error
				if heard, err = listen(ctx, listener, track); err != nil {
					t.Errorf("listening: %v", err)
				}
			})
			r := hammer(t, clients, parallel, segments, during)
			calm := hammer(t, []user{newUser(t, "listener", nil)}, parallel, segments, 5*time.Second)
			wg.Wait()
			peak, grown := stop()
			show(t.Name(), n, r, map[string]any{
				"rejected": grown.rejected, "peak_in_flight": peak, "repair_copies": grown.copied, "repair_rounds": grown.rounds,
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
			if peak > storeConcurrency {
				t.Errorf("a store had %d requests at once", peak)
			}
			if grown.copied != 0 {
				t.Errorf("%d copies: a busy store was given for lost", grown.copied)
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
	peak, grown := stop()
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
		for why, k := range u.attempts.suspects {
			suspects[why] += k
		}
	}
	report(t, map[string]any{
		"case": t.Name(), "uploads": n, "failed": failed.Load(), "ms_p50": quantile(took, 0.5), "ms_max": quantile(took, 1),
		"objects": len(all), "short_of_replicas": short, "misplaced": misplaced,
		"rejected": grown.rejected, "peak_in_flight": peak, "suspects": suspects,
	})
	if short != 0 {
		t.Errorf("%d of %d objects lack replicas", short, len(all))
	}
	if misplaced != 0 && len(suspects) == 0 {
		t.Errorf("%d of %d objects are out of place and no store was suspect", misplaced, len(all))
	}
	if peak > storeConcurrency {
		t.Errorf("a store had %d requests at once", peak)
	}
}
