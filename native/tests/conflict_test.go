package tests

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/client"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/playback"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

// Several clients upload, repeat and withdraw the same recording at once,
// while others search and one listens to it. Whatever the order, all of them
// see a history that keeps every promise, and the stores end up agreeing (F12).
func TestConflictingOperations(t *testing.T) {
	conns, names := disposable(t, nil)
	readers, _ := connectAs(t, "listener")
	var history safeBuffer
	log := client.NewHistory(&history)
	seed := uint64(time.Now().UnixNano())
	random := rand.New(rand.NewPCG(seed, 0))
	t.Logf("seed %d", seed)

	var uploaders, curators [3]user
	for i := range uploaders {
		uploaders[i], curators[i] = newUser(t, "uploader", log), newUser(t, "curator", log)
	}
	listener := newUser(t, "listener", log)

	ctx, stopSearching := context.WithCancel(t.Context())
	defer stopSearching()
	var searchers sync.WaitGroup
	for range 3 {
		u := newUser(t, "listener", log)
		searchers.Go(func() {
			for ctx.Err() == nil {
				if r, err := u.List(t.Context()); err != nil || !r.Complete {
					t.Errorf("search: complete %v, %v", r.Complete, err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}

	rounds := 12
	if v := os.Getenv("DTN_CONFLICT_ROUNDS"); v != "" {
		if n, err := strconv.Atoi(v); err != nil || n < 3 {
			t.Fatalf("DTN_CONFLICT_ROUNDS=%s is not 3 rounds or more", v)
		} else {
			rounds = n
		}
	}
	outcomes := map[string]int{}
	var slowest time.Duration // for a tombstone to be in the five stores
	for round := range rounds {
		file := tone(t, t.TempDir(), 6)
		same, other := metadata(fmt.Sprintf("same %d", round)), metadata(fmt.Sprintf("other %d", round))
		track, err := uploaders[0].Upload(t.Context(), file, same)
		if err != nil {
			t.Fatal(err)
		}
		withdrawals := []bool{false, false} // onlyTrack of each
		switch round % 3 {
		case 1:
			withdrawals[1] = true
		case 2:
			withdrawals = nil
		}
		var mu sync.Mutex
		count := func(what string, err error) {
			mu.Lock()
			defer mu.Unlock()
			if withdrawals == nil {
				what = "alone: " + what
			}
			outcomes[what+" "+outcome(err)]++
		}
		var wg sync.WaitGroup
		at := func(limit int, f func()) {
			wait := time.Duration(random.IntN(limit)) * time.Millisecond
			wg.Go(func() { time.Sleep(wait); f() })
		}
		session, err := listener.OpenPlayback(t.Context(), track, &playback.Headless{})
		if err != nil {
			t.Fatal(err)
		}
		session.Start()
		select { // what is left of the last round
		case <-uploaders[2].attempts.wrote:
		default:
		}
		uploaded := make(chan struct{})
		for i, m := range []string{same.Title, same.Title, other.Title} {
			at(400, func() {
				if i == 2 {
					defer close(uploaded)
				}
				id, err := uploaders[i].Upload(t.Context(), file, metadata(m))
				count("upload", err)
				if err != nil && dtnerr.ClassOf(err) != dtnerr.ClassConflict {
					t.Errorf("round %d, upload: %v", round, err)
				}
				if err == nil && (id == track) != (m == same.Title) {
					t.Errorf("round %d: %q is %s, and the first one was %s", round, m, id, track)
				}
			})
		}
		for i, only := range withdrawals {
			// One comes at any time and the other when the third upload, which
			// has already looked for tombstones, is writing: too late for it to
			// see the withdrawal and too early for its track to be visible.
			limit := 1500
			if i == 0 {
				limit = 1
			}
			at(limit, func() {
				if i == 0 {
					select {
					case <-uploaders[2].attempts.wrote:
					case <-uploaded:
					}
				}
				err := curators[i].Withdraw(t.Context(), track, fmt.Sprintf("reason %d", i), only)
				count("withdraw", err)
				if err != nil {
					t.Errorf("round %d, withdraw: %v", round, err)
				}
			})
		}
		wg.Wait()
		if s := session.Wait(); s.Outcome != "finished" || s.Stalls != 0 {
			t.Errorf("round %d: who was already listening: %+v", round, s)
		}
		_, again := uploaders[0].Upload(t.Context(), file, same)
		_, replay := listener.OpenPlayback(t.Context(), track, &playback.Headless{})
		if withdrawals == nil {
			if again != nil || replay != nil {
				t.Errorf("round %d, not withdrawn: upload %v, play %v", round, again, replay)
			}
			continue
		}
		if dtnerr.ClassOf(again) != dtnerr.ClassConflict || dtnerr.ClassOf(replay) != dtnerr.ClassNotFound {
			t.Errorf("round %d, withdrawn: upload %v, play %v", round, again, replay)
		}
		slowest = max(slowest, eventually(t, 10*time.Second, "the tombstone in the five stores", func() bool {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			for _, c := range readers {
				ts, err := c.Tombstones(ctx, rpc.Call{OpID: "e2e-tombstones", Attempt: 1}, track, track)
				if err != nil || len(ts) == 0 {
					return false
				}
			}
			return true
		}))
	}
	stopSearching()
	searchers.Wait()

	calls, err := parseHistory(history.lines())
	if err != nil {
		t.Fatal(err)
	}
	bad := violations(calls)
	for _, b := range bad[:min(len(bad), 10)] {
		t.Error(b)
	}
	kinds := map[string]int{}
	overlapped := 0 // uploads confirmed although their recording was withdrawn meanwhile
	recording := map[string]string{}
	for _, c := range calls {
		if c.op == "upload" && c.ok() {
			recording[c.track] = c.file
		}
	}
	for _, c := range calls {
		kinds[c.op]++
		if c.op == "upload" && c.ok() && slices.ContainsFunc(calls, func(w call) bool {
			return w.op == "withdraw" && !w.onlyTrack && recording[w.track] == c.file && w.start.Before(c.end) && w.end.After(c.start)
		}) {
			overlapped++
		}
	}
	// What two clients upload at once is stored once: three copies, no more.
	has := holders(t, conns)
	wrong := 0
	seen := map[string]bool{}
	for _, h := range has {
		for id := range h {
			if n := copies(has, id); !seen[id] && n != replicas && n != len(names) { // tombstones are everywhere
				wrong++
			}
			seen[id] = true
		}
	}
	report(t, map[string]any{
		"case": t.Name(), "seed": seed, "rounds": rounds, "operations": kinds, "outcomes": outcomes, "confirmed_while_withdrawn": overlapped,
		"violations": len(bad), "objects": len(seen), "wrong_number_of_copies": wrong,
		"tombstone_everywhere_ms_max": float64(slowest.Microseconds()) / 1000,
	})
	if wrong != 0 {
		t.Errorf("%d objects do not have exactly %d copies", wrong, replicas)
	}
	if overlapped == 0 || outcomes["upload Conflict"] == 0 {
		t.Errorf("the operations did not meet in both orders: %v", outcomes)
	}
}

func outcome(err error) string {
	if err == nil {
		return "ok"
	}
	return string(dtnerr.ClassOf(err))
}
