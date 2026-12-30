package tests

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

// The measurements behind four values of the table of parameters in
// docs/decisions.md. They check little and take about two hours: make tune, with
// DTN_RESULTS to keep the numbers. See docs/experiments/E5-ajuste-de-plazos.md.

// delays are what every answer of a node is held back: nodes side by side, in
// one region and in two continents.
var delays = []time.Duration{0, 20 * time.Millisecond, 80 * time.Millisecond}

const slowBy = 300 * time.Millisecond

func tuning(t *testing.T, settings map[string]string) (map[string]*rpc.Conn, []string) {
	t.Helper()
	if os.Getenv("DTN_TUNE") == "" {
		t.Skip("takes about two hours in all; run make tune")
	}
	return disposable(t, settings)
}

// slowDown gives every node a delay, and one of them slowBy more.
func slowDown(t *testing.T, names []string, delay time.Duration, slow string) {
	t.Helper()
	cluster(t, "heal")
	for _, name := range names {
		d := delay
		if name == slow {
			d += slowBy
		}
		if d > 0 {
			cluster(t, "netem", name, "delay", fmt.Sprintf("%dms", d.Milliseconds()))
		}
	}
}

// segmentsOf uploads a track and returns what a player reads of it.
func segmentsOf(t *testing.T, seconds int) (segments []string) {
	t.Helper()
	uploader := newUser(t, "uploader", nil)
	track, err := uploader.Upload(t.Context(), tone(t, t.TempDir(), seconds), metadata("tuning"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	raw, err := uploader.stores.Get(ctx, "e2e-manifest", track)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range objects.DecodeObject(raw).Manifest.Segments {
		segments = append(segments, s.ID)
	}
	return segments
}

// readAll reads every object once with one client, eight at a time and in
// order, as a playback that begins.
func readAll(t *testing.T, u user, objectIDs []string) (took []time.Duration, failed int) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, id := range objectIDs {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			started := time.Now()
			_, err := u.stores.Get(ctx, "e2e-tune", id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed++
				return
			}
			took = append(took, time.Since(started))
		})
	}
	wg.Wait()
	return took, failed
}

func sums(users []user) (first, extra, rejections, suspects int) {
	time.Sleep(slowBy + 200*time.Millisecond) // the requests that lost end too
	for _, u := range users {
		u.attempts.mu.Lock()
		first += u.attempts.first
		extra += u.attempts.extra
		rejections += len(u.attempts.rejections)
		suspects += total(u.attempts.suspects)
		u.attempts.mu.Unlock()
	}
	return first, extra, rejections, suspects
}

// How long to wait at the least before asking another replica too.
func TestTuneHedgeMin(t *testing.T) {
	_, names := tuning(t, nil)
	segments := segmentsOf(t, 60)
	for _, delay := range delays {
		for _, slow := range []string{"", names[2]} {
			for _, together := range []int{1, 8} {
				const clients = 24 // of each value
				type sum struct {
					took                                    []time.Duration
					first, extra, rejected, suspect, failed int
				}
				values := []int{0, 5, 10, 20, 50, 100}
				got := map[int]*sum{}
				for _, v := range values {
					got[v] = &sum{}
				}
				// They connect before the store turns slow: a client that finds
				// it slow on arrival avoids it from the first read.
				slowDown(t, names, delay, "")
				connected := map[int][]user{}
				for _, v := range values {
					t.Setenv("DTN_HEDGE_MIN_MS", fmt.Sprint(v))
					for range clients {
						connected[v] = append(connected[v], newUser(t, "listener", nil))
					}
				}
				slowDown(t, names, delay, slow)
				for range clients / 8 { // the values take turns
					for _, v := range values {
						for range 8 / together {
							users := connected[v][:together]
							connected[v] = connected[v][together:]
							var mu sync.Mutex
							var wg sync.WaitGroup
							for _, u := range users {
								wg.Go(func() {
									took, failed := readAll(t, u, segments)
									mu.Lock()
									defer mu.Unlock()
									got[v].took = append(got[v].took, took...)
									got[v].failed += failed
								})
							}
							wg.Wait()
							f, e, r, s := sums(users)
							got[v].first, got[v].extra, got[v].rejected, got[v].suspect = got[v].first+f, got[v].extra+e, got[v].rejected+r, got[v].suspect+s
							for _, u := range users {
								u.stores.Close()
							}
						}
					}
				}
				for _, v := range values {
					g := got[v]
					report(t, map[string]any{
						"case": "hedge_min", "value": v, "delay_ms": delay.Milliseconds(), "slow_store": slow != "", "clients_together": together,
						"reads": g.first, "extra_per_read": float64(g.extra) / float64(g.first), "rejections": g.rejected, "suspects": g.suspect, "failed": g.failed,
						"ms_p50": quantile(g.took, 0.5), "ms_p90": quantile(g.took, 0.9), "ms_p99": quantile(g.took, 0.99), "ms_max": quantile(g.took, 1),
					})
				}
			}
		}
	}
}

// What part of its requests a client may add with retries and hedges.
func TestTuneRetryBudget(t *testing.T) {
	_, names := tuning(t, nil)
	segments := segmentsOf(t, 60)
	for _, delay := range delays[:2] {
		for _, c := range []struct {
			name    string
			clients int
			slow    string
		}{{"overload", 32, ""}, {"slow store", 1, names[2]}} {
			for repetition := range 3 {
				for _, v := range []string{"0", "0.1", "0.2", "0.5", "1"} {
					t.Setenv("DTN_RETRY_BUDGET", v)
					slowDown(t, names, delay, "")
					users := make([]user, c.clients)
					for i := range users {
						users[i] = newUser(t, "listener", nil)
					}
					slowDown(t, names, delay, c.slow)
					r := hammer(t, users, 8, segments, 12*time.Second)
					first, extra, rejections, suspects := sums(users)
					report(t, map[string]any{
						"case": "retry_budget", "load": c.name, "value": v, "delay_ms": delay.Milliseconds(), "repetition": repetition,
						"served_per_s": r.perSecond(), "attempts_per_read": float64(first+extra) / float64(first), "rejections": rejections,
						"suspects": suspects, "errors": r.errors, "ms_p50": quantile(r.latencies, 0.5), "ms_p95": quantile(r.latencies, 0.95),
						"ms_p99": quantile(r.latencies, 0.99),
					})
					for _, u := range users {
						u.stores.Close()
					}
				}
			}
		}
	}
}

// How long a write takes by the size of the object, to know which of them a
// timeout would give for lost.
func TestTuneMinWrite(t *testing.T) {
	conns, names := tuning(t, nil)
	write := func(name string, size int) time.Duration {
		data := make([]byte, size)
		rand.Read(data)
		id := ids.Of(data)
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		for {
			started := time.Now()
			_, err := conns[name].Put(ctx, rpc.Call{OpID: "e2e-tune", Attempt: 1}, id, bytes.NewReader(data))
			if dtnerr.IsSaturated(err) {
				time.Sleep(20 * time.Millisecond) // only what is admitted counts
				continue
			}
			if err != nil {
				t.Error(err)
			}
			return time.Since(started)
		}
	}
	const kib, mib = 1 << 10, 1 << 20
	for _, delay := range delays {
		slowDown(t, names, delay, "")
		for _, c := range []struct{ size, together, writes int }{
			{32 * kib, 1, 200}, {mib, 1, 60}, {10 * mib, 1, 20}, {50 * mib, 1, 20}, {10 * mib, 8, 40}, {50 * mib, 3, 18}, {32 * kib, 64, 1920},
		} {
			var mu sync.Mutex
			var took []time.Duration
			var wg sync.WaitGroup
			slots := make(chan struct{}, c.together)
			for i := range c.writes {
				slots <- struct{}{}
				wg.Go(func() {
					defer func() { <-slots }()
					d := write(names[i%len(names)], c.size)
					mu.Lock()
					took = append(took, d)
					mu.Unlock()
				})
			}
			wg.Wait()
			late := map[string]int{}
			for _, rate := range []float64{0.5, 1, 2.5, 5, 10, 20, 40} {
				for _, base := range []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second} {
					limit := base + time.Duration(float64(c.size)/(rate*1e6)*float64(time.Second))
					n := 0
					for _, d := range took {
						if d > limit {
							n++
						}
					}
					late[fmt.Sprintf("%v MB/s + %v", rate, base)] = n
				}
			}
			report(t, map[string]any{
				"case": "min_write", "delay_ms": delay.Milliseconds(), "bytes": c.size, "together": c.together, "writes": len(took),
				"ms_p50": quantile(took, 0.5), "ms_p99": quantile(took, 0.99), "ms_max": quantile(took, 1), "late": late,
				"mb_per_s_p50": float64(c.size) / 1e3 / quantile(took, 0.5),
			})
		}
	}
}

// What a long write timeout costs: an upload waits for it if a store hangs
// while it is being written to. (One that hung before is already suspect when
// the upload looks for tombstones, and costs nothing.) The original of the
// track, of 26 MB, goes to that store, slowly enough to be caught halfway.
func TestTuneMinWriteWithAHungStore(t *testing.T) {
	_, names := tuning(t, nil)
	slowDown(t, names, 80*time.Millisecond, "")
	for repetition := range 3 {
		for _, rate := range []string{"10", "5", "2.5", "1"} {
			t.Setenv("DTN_MIN_WRITE_MBPS", rate)
			song := tone(t, t.TempDir(), 300)
			original, err := os.ReadFile(song)
			if err != nil {
				t.Fatal(err)
			}
			hung := placement.Order(ids.Of(original), names)[0]
			u := newUser(t, "uploader", nil)
			started := time.Now()
			done := make(chan error, 1)
			go func() {
				_, err := u.Upload(t.Context(), song, metadata(fmt.Sprintf("hung %s %d", rate, repetition)))
				done <- err
			}()
			<-u.attempts.wrote
			cluster(t, "freeze", hung)
			froze := time.Now()
			err = <-done
			took := time.Since(froze)
			cluster(t, "resume", hung)
			if err != nil {
				t.Errorf("%s MB/s: %v", rate, err)
			}
			report(t, map[string]any{"case": "min_write_hung", "value": rate, "bytes": len(original), "repetition": repetition,
				"froze_at_s": froze.Sub(started).Seconds(), "from_freeze_to_end_s": took.Seconds(), "suspects": u.attempts.suspects})
			u.stores.Close()
			time.Sleep(2 * time.Second)
		}
	}
}

// How long a store may be silent before its objects are copied elsewhere.
func TestTuneStoreLost(t *testing.T) {
	const never = time.Hour
	for _, lost := range []int{15, 30, 60, 120} {
		for _, away := range []time.Duration{0, 10 * time.Second, 40 * time.Second, never} {
			name := fmt.Sprintf("lost%d/away%v", lost, away)
			if away == 0 {
				name = fmt.Sprintf("lost%d/restart", lost)
			}
			t.Run(name, func(t *testing.T) {
				outage(t, lost, away, never, 0, "10")
			})
		}
	}
	// Whether the copies arrive at all, for each DTN_MIN_WRITE_MBPS. Both ends
	// are nodes, so a round trip takes twice the delay.
	for _, delay := range delays[1:] {
		for _, rate := range []string{"10", "5", "2.5", "1"} {
			t.Run(fmt.Sprintf("copies%v/%sMBps", delay, rate), func(t *testing.T) { outage(t, 15, never, never, delay, rate) })
		}
	}
}

// The same repair with every DTN_MIN_WRITE_MBPS: the store that goes always
// holds three originals of 26 MB, so all of them have as much to copy. The
// values take turns.
func TestTuneRepairWithTheSameLoad(t *testing.T) {
	for round := range 3 {
		for _, rate := range []string{"10", "5", "2.5", "1"} {
			t.Run(fmt.Sprintf("%sMBps/%d", rate, round+1), func(t *testing.T) {
				outage(t, 15, time.Hour, time.Hour, 80*time.Millisecond, rate)
			})
		}
	}
}

func outage(t *testing.T, lost int, away, never, delay time.Duration, minWrite string) {
	conns, names := tuning(t, map[string]string{"DTN_STORE_LOST_SECONDS": fmt.Sprint(lost), "DTN_MIN_WRITE_MBPS": minWrite})
	uploader := newUser(t, "uploader", nil)
	for i := range 4 { // originals of about 26 MB each: three in the store that will go
		if _, err := uploader.Upload(t.Context(), songIn(t, names, names[0], i < 3), metadata(fmt.Sprintf("outage %d", i))); err != nil {
			t.Fatal(err)
		}
	}
	slowDown(t, names, delay, "")
	time.Sleep(35 * time.Second) // everyone has an inventory of the rest
	victim := names[0]
	has := inventoriesOf(t, conns)
	want := map[string]bool{}
	for _, h := range has {
		for id := range h {
			want[id] = true
		}
	}
	admin, _ := connectAs(t, "admin")
	copied := func() (objects, bytes, failed int64) {
		for name, c := range admin {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			if st, err := c.Stats(ctx, rpc.Call{OpID: "e2e-stats", Attempt: 1}); err == nil {
				objects, bytes, failed = objects+st.Repair.Copied, bytes+st.Repair.CopiedBytes, failed+st.Repair.Failed
			} else if name != victim {
				t.Errorf("stats of %s: %v", name, err)
			}
			cancel()
		}
		return objects, bytes, failed
	}
	objectsBefore, bytesBefore, failedBefore := copied()
	down := time.Now()
	if away == 0 {
		cluster(t, "crash", victim)
	} else {
		cluster(t, "kill", victim)
	}
	redundant := func() bool {
		now := inventoriesOf(t, conns)
		for id := range want {
			if copies(now, id) < replicas {
				return false
			}
		}
		return true
	}
	recovered, firstCopy := -1.0, -1.0
	limit := time.Duration(lost)*time.Second + 90*time.Second
	if away < never {
		time.Sleep(away)
		if away > 0 {
			cluster(t, "start", victim)
		}
		limit = away + 60*time.Second
	}
	for time.Since(down) < limit {
		if firstCopy < 0 {
			if n, _, _ := copied(); n > objectsBefore {
				firstCopy = time.Since(down).Seconds()
			}
		}
		if redundant() {
			recovered = time.Since(down).Seconds()
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if away < never {
		time.Sleep(time.Until(down.Add(limit))) // a copy could still come
	}
	objectsAfter, bytesAfter, failedAfter := copied()
	report(t, map[string]any{
		"case": "store_lost", "value": lost, "min_write_mbps": minWrite, "away_s": map[bool]float64{true: away.Seconds(), false: -1}[away < never], "delay_ms": delay.Milliseconds(),
		"objects_of_store": len(has[victim]), "objects": len(want), "recovered_s": recovered, "first_copy_s": firstCopy,
		"copied_objects": objectsAfter - objectsBefore, "failed_copies": failedAfter - failedBefore, "copied_mb": float64(bytesAfter-bytesBefore) / 1e6,
	})
	if recovered < 0 {
		t.Errorf("not everything has %d copies after %v", replicas, limit)
	}
}

// songIn makes songs until the original of one belongs, or not, in a store.
func songIn(t *testing.T, names []string, name string, belongs bool) string {
	for {
		song := tone(t, t.TempDir(), 300)
		data, err := os.ReadFile(song)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(placement.Order(ids.Of(data), names)[:replicas], name) == belongs {
			return song
		}
		os.Remove(song)
	}
}

// inventoriesOf asks all the stores at once: one that is off does not use up
// the time of the rest.
func inventoriesOf(t *testing.T, conns map[string]*rpc.Conn) map[string]map[string]bool {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out := map[string]map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, c := range conns {
		wg.Go(func() {
			inv, err := c.Inventory(ctx, rpc.Call{OpID: "e2e-inventory", Attempt: 1})
			if err != nil {
				return
			}
			has := map[string]bool{}
			for _, i := range inv {
				has[i.ID] = true
			}
			mu.Lock()
			defer mu.Unlock()
			out[name] = has
		})
	}
	wg.Wait()
	return out
}
