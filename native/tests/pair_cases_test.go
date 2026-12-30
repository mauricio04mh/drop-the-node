package tests

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// What the fifteen pairs of pairs_test.go leave out: the default times, more
// data, a second fault in the middle of the repair of the first, and a bad
// network. The clients and the checks are those of the pairs. See
// docs/experiments/E3-pares-de-fallos.md.

// pairCase is one pair of faults and the conditions it happens in.
type pairCase struct {
	name          string
	first, second string
	settings      map[string]string
	settle        time.Duration // so that every store has the inventory of the rest
	playback      int           // seconds
	catalogue     int           // objects stored before the faults, about
	limit         time.Duration // to wait for three copies of everything
}

// atCopier is the second fault of a node that is not chosen beforehand: the
// one seen copying what the first took away.
const atCopier = "kill-copier"

// badNetwork are the faults that leave a store alive behind a bad network, in
// the words of cluster.sh netem.
var badNetwork = map[string][]string{
	"slow":  {"delay", "400ms", "100ms"},
	"lossy": {"loss", "10%"},
}

// With no setting at all, so every parameter has its default value. A store
// only counts as lost after 60 s, and the objective is that plus two repair
// intervals, 120 s: the clients work all that time. A round of repair may take
// 37.5 s to come, and what a store holds is only known after one.
func TestPairsWithDefaultTimes(t *testing.T) {
	for _, p := range [][2]string{{"kill", "kill"}, {"freeze", "isolate"}, {"kill", "lose-disk"}} {
		runPairCase(t, 3, pairCase{name: "defaults", first: p[0], second: p[1],
			settle: 40 * time.Second, playback: 120, limit: 150 * time.Second})
	}
}

func TestPairWithACatalogue(t *testing.T) {
	for _, n := range []int{50, 500, 2000} {
		runPairCase(t, 3, pairCase{name: fmt.Sprintf("catalogue-%d", n), first: "kill", second: "kill",
			settings: quick, settle: 10 * time.Second, playback: 60, catalogue: n, limit: 2 * time.Minute})
	}
}

func TestAFaultDuringTheRepair(t *testing.T) {
	runPairCase(t, 5, pairCase{name: "during-repair", first: "kill", second: atCopier,
		settings: quick, settle: 10 * time.Second, playback: 60, catalogue: 2000, limit: 2 * time.Minute})
}

func TestPairsWithABadNetwork(t *testing.T) {
	for _, network := range []string{"slow", "lossy"} {
		runPairCase(t, 3, pairCase{name: "network", first: "kill", second: network,
			settings: quick, settle: 4 * time.Second, playback: 60, limit: 90 * time.Second})
	}
}

// caseResult is a line of the evidence, in the file DTN_RESULTS names. Its times count from the last
// fault, so what happened between the two is negative.
type caseResult struct {
	Case      string            `json:"case"`
	Round     int               `json:"round"`
	Attempt   int               `json:"attempt"` // above round if one was discarded
	Started   time.Time         `json:"started"`
	Settings  map[string]string `json:"settings"` // the ones a store said it used
	Network   string            `json:"network,omitempty"`
	Playback  int               `json:"playback_s"`
	Catalogue int               `json:"catalogue"`
	pairResult
	Passed    bool   `json:"passed"`
	Discarded string `json:"discarded,omitempty"` // why it does not count

	ToCopy   int     `json:"copies_to_make"` // for what was confirmed before the faults
	ToCopyMB float64 `json:"mb_to_copy"`

	// From the logs of the stores.
	Losses    []loss         `json:"losses"`
	Silences  map[string]int `json:"silences"`     // by the store that was silent
	Noticed   *float64       `json:"noticed_s"`    // the last of the losses
	FirstCopy *float64       `json:"first_copy_s"` // after the first of the losses
	LastCopy  *float64       `json:"last_copy_s"`
	Copies    int            `json:"copies"`
	CopiedMB  float64        `json:"copied_mb"`
	Failed    int            `json:"failed_copies"`

	Copier    *copier `json:"copier,omitempty"`
	BadCopies int     `json:"bad_copies"` // at the end
}

// loss is a store that gave another for lost.
type loss struct {
	Store string  `json:"store"`
	By    string  `json:"by"`
	At    float64 `json:"at_s"`
}

// copier is the store that died while it repaired.
type copier struct {
	Had     int `json:"had_to_copy"`     // objects of the first victim that fell to it
	Left    int `json:"left_to_copy"`    // of those, not copied when it died
	Missing int `json:"missing_objects"` // of the first victim, not copied by anyone by then
}

// watched is what the logs are read against.
type watched struct {
	begun, injected, until time.Time
	want                   map[string]bool            // confirmed before the faults
	held                   map[string]map[string]bool // the copies of each store then
}

func runPairCase(t *testing.T, rounds int, c pairCase) {
	if os.Getenv("DTN_PAIR_CASES") == "" {
		t.Skip("takes from 10 to 30 minutes; see the pairs-* targets of the Makefile")
	}
	if v := os.Getenv("DTN_PAIR_ROUNDS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("DTN_PAIR_ROUNDS=%s is not a number of rounds", v)
		}
		rounds = n
	}
	d := buildDtn(t)
	counted, ran := 0, false
	for attempt := 1; counted < rounds && attempt <= 2*rounds; attempt++ {
		t.Run(fmt.Sprintf("%s/%s+%s/%d", c.name, c.first, c.second, attempt), func(t *testing.T) {
			ran = true
			r := caseResult{Case: c.name, Round: counted + 1, Attempt: attempt, Started: time.Now().UTC(),
				Network: strings.Join(badNetwork[c.second], " "), Playback: c.playback, Catalogue: c.catalogue,
				pairResult: pairResult{First: c.first, Second: c.second, Recovered: -1, Returned: -1, Failures: []string{}},
				Losses:     []loss{}, Silences: map[string]int{}}
			w := &watched{}
			// Also after a fatal failure, whose evidence matters most.
			defer func() {
				r.read(keepRepairLog(t, r), w)
				if r.Copier != nil && r.Copier.Left == 0 {
					r.Discarded = "the store had finished its part of the repair when it was killed"
				}
				if r.Discarded == "" {
					counted++
				}
				r.Passed = !t.Failed()
				report(t, r)
			}()
			onePairCase(t, dtnCommand{t, d.bin, t.TempDir()}, c, &r, w)
		})
		if !ran {
			return // -run left this one out
		}
	}
	if counted < rounds {
		t.Errorf("%s: only %d of %d rounds count", c.name, counted, rounds)
	}
}

// onePairCase does what onePair does, in the conditions of c.
func onePairCase(t *testing.T, d dtnCommand, c pairCase, r *caseResult, w *watched) {
	conns, names := disposable(t, c.settings)
	title := fmt.Sprintf("main%d", time.Now().UnixNano())
	id := d.run(0, "upload", tone(t, t.TempDir(), c.playback), "--title", title, "--artist", "pairs", "--license", "CC0-1.0")
	m := manifestOf(t, conns, id)
	// The last segment is not asked for until the playback is well advanced.
	r.Victims = placement.Order(m.Segments[len(m.Segments)-1].ID, names)[:2]
	stored := storeCatalogue(t, c.catalogue)
	stored[id] = title
	base := map[string]bool{}
	if !collect(conns, stored, base) {
		t.Fatal("a stored track has no manifest")
	}
	time.Sleep(c.settle)
	eventually(t, time.Minute, "three copies of everything before the faults", func() bool { return short(t, conns, base) == 0 })

	load := &pairLoad{d: d, confirmed: map[string]string{id: title}}
	stop := make(chan struct{})
	var clients sync.WaitGroup
	defer clients.Wait()
	halt := sync.OnceFunc(func() { close(stop) })
	defer halt()
	started := make(chan struct{})
	var early, late playSummary
	var playing sync.WaitGroup
	defer playing.Wait()
	playing.Go(func() { early = load.play(id, "the playback", sync.OnceFunc(func() { close(started) })) })
	clients.Go(func() { load.upload(t, stop, &r.pairResult) })
	clients.Go(func() { load.search(stop, &r.pairResult) })
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the playback did not start")
	}
	time.Sleep(3 * time.Second)

	w.want = maps.Clone(base)
	if !collect(conns, load.known(), w.want) {
		t.Fatal("a confirmed track has no manifest")
	}
	w.held = inventoriesOf(t, conns)
	if len(w.held) != len(names) {
		t.Fatal("not every store answers before the faults")
	}
	sizes := sizesOf(t, conns)
	r.Objects = len(w.want)

	w.begun = time.Now()
	switch how := badNetwork[c.second]; {
	case c.second == atCopier:
		cluster(t, c.first, r.Victims[0])
		r.Victims[1] = firstCopier(t, names, r.Victims[0], w.want)
		cluster(t, "kill", r.Victims[1])
	case how != nil:
		inject(t, names, c.first, "none", r.Victims)
		cluster(t, append([]string{"netem", r.Victims[1]}, how...)...)
	default:
		inject(t, names, c.first, c.second, r.Victims)
	}
	w.injected = time.Now()
	r.Inject = w.injected.Sub(w.begun).Seconds()
	playing.Go(func() { late = load.play(id, "the playback begun with the faults", func() {}) })

	// A store with a bad network is alive and its copies count: that they
	// take longer to list is no reason to make others. A store that is out of
	// reach is not even asked, or each look would wait for it.
	reachable, left := maps.Clone(conns), maps.Clone(w.held)
	for i, fault := range []string{c.first, c.second} {
		if badNetwork[fault] == nil {
			delete(left, r.Victims[i])
			if fault != "lose-disk" { // it comes back, without its copies
				delete(reachable, r.Victims[i])
			}
		}
	}
	for object := range w.want {
		n := max(0, replicas-copies(left, object))
		r.ToCopy += n
		r.ToCopyMB += float64(int64(n)*sizes[object]) / 1e6
	}
	r.Recovered = await(c.limit, w.injected, func() bool { return short(t, reachable, w.want) == 0 })
	if r.Recovered < 0 {
		t.Errorf("%d of %d objects without three copies %v after the faults", short(t, reachable, w.want), len(w.want), c.limit)
	}
	w.until = time.Now().Add(time.Second) // a store logs a copy just after making it

	playing.Wait()
	halt()
	clients.Wait()
	r.Stalls, r.Switches, r.LateStalls, r.LateStart = early.Stalls, early.SourceSwitches, late.Stalls, late.TimeToStart

	for i, fault := range []string{c.first, c.second} {
		if fault == atCopier {
			fault = "kill"
		}
		if badNetwork[fault] != nil {
			cluster(t, "heal")
		}
		undo(t, fault, r.Victims[i])
	}
	undone := time.Now()
	all := maps.Clone(base)
	r.Returned = await(pairRecovery, undone, func() bool {
		return len(inventories(t, conns)) == len(names) && collect(conns, load.known(), all) && short(t, conns, all) == 0
	})
	if r.Returned < 0 {
		t.Errorf("the five stores did not get everything back %v after undoing the faults", pairRecovery)
	}
	r.BadCopies = badCopies(t, conns, all)

	r.Failures = append(r.Failures, load.failures...)
	for _, f := range r.Failures {
		t.Errorf("a client was left without service: %s", f)
	}
}

// storeCatalogue uploads enough tracks for about that many objects, counting
// the 50 of the clients, and returns them. Its originals are compressed: what
// grows is the number of objects, and all the replicas have to fit on a disk.
func storeCatalogue(t *testing.T, objects int) map[string]string {
	t.Helper()
	const (
		seconds  = 100
		perTrack = 53 // 51 segments, the original and the manifest
		// The collection takes for unused what has no manifest after
		// DTN_GC_GRACE_SECONDS, 20 here.
		tooLong = 15 * time.Second
	)
	tracks := map[string]string{}
	n := (objects - 50 + perTrack - 1) / perTrack
	if n <= 0 {
		return tracks
	}
	u := newUser(t, "uploader", nil)
	defer u.stores.Close()
	dir := t.TempDir()
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failed error
	slots := make(chan struct{}, 4)
	started := time.Now()
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			title := fmt.Sprintf("catalogue%d", i)
			path := filepath.Join(dir, title+".ogg")
			defer os.Remove(path)
			id, err := func() (string, error) {
				source := fmt.Sprintf("sine=frequency=%d.%06d:duration=%d", 200+i, time.Now().UnixNano()%1_000_000, seconds)
				if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", source, "-c:a", "libopus", "-b:a", "128k", path).CombinedOutput(); err != nil {
					return "", fmt.Errorf("%w: %s", err, out)
				}
				began := time.Now()
				id, err := u.Upload(t.Context(), path, metadata(title))
				if took := time.Since(began); err == nil && took > tooLong {
					err = fmt.Errorf("%s took %v to upload: its first objects may be gone", title, took)
				}
				return id, err
			}()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = err
			}
			tracks[id] = title
		})
	}
	wg.Wait()
	if failed != nil {
		t.Fatal(failed)
	}
	t.Logf("%d tracks stored in %v", n, time.Since(started).Round(time.Second))
	return tracks
}

// short is how many objects have fewer than three copies in these stores. It
// waits longer than missing for a store with a bad network.
func short(t *testing.T, conns map[string]*rpc.Conn, want map[string]bool) (n int) {
	has := inventoriesOf(t, conns)
	for id := range want {
		if copies(has, id) < replicas {
			n++
		}
	}
	return n
}

func sizesOf(t *testing.T, conns map[string]*rpc.Conn) map[string]int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sizes := map[string]int64{}
	for name, c := range conns {
		inv, err := c.Inventory(ctx, rpc.Call{OpID: "pairs-inventory", Attempt: 1})
		if err != nil {
			t.Fatalf("inventory of %s: %v", name, err)
		}
		for _, i := range inv {
			sizes[i.ID] = i.Bytes
		}
	}
	return sizes
}

// badCopies reads every copy of the objects from every store and returns how
// many are not right; the connection checks the hash of what arrives.
func badCopies(t *testing.T, conns map[string]*rpc.Conn, want map[string]bool) (bad int) {
	t.Helper()
	good := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, has := range inventoriesOf(t, conns) {
		wg.Go(func() {
			for id := range has {
				if !want[id] {
					continue
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				_, err := conns[name].Get(ctx, rpc.Call{OpID: "pairs-get", Attempt: 1}, id)
				cancel()
				mu.Lock()
				switch {
				case err == nil:
					good[id]++
				case dtnerr.ClassOf(err) != dtnerr.ClassNotFound: // removed since, as one too many
					bad++
					t.Errorf("the copy of %s in %s: %v", id, name, err)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for id := range want {
		if good[id] < replicas {
			t.Errorf("%s has %d good copies", id, good[id])
		}
	}
	return bad
}

// ---------------------------------------------------------------------------
// What the stores say in their logs

type logLine struct {
	Time                              time.Time
	Event, Node, Peer, ID, To, Result string
	Bytes                             int64
	Config                            map[string]string
}

func (l logLine) copied() bool {
	return l.Event == "copy" && (l.Result == string(store.StoredNew) || l.Result == string(store.StoredExisting))
}

// firstCopier follows the logs until a store that has given the victim for
// lost copies one of the objects, and returns that store.
func firstCopier(t *testing.T, names []string, victim string, want map[string]bool) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	found := make(chan string, len(names))
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for _, name := range names {
		if name == victim {
			continue
		}
		cmd := exec.CommandContext(ctx, "docker", "logs", "--follow", "--tail", "0", "dtn-"+name)
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			defer cmd.Wait()
			lost := false
			for lines := bufio.NewScanner(out); lines.Scan(); {
				var l logLine
				if json.Unmarshal(lines.Bytes(), &l) != nil {
					continue
				}
				lost = lost || l.Event == "store lost" && l.Peer == victim
				if lost && l.copied() && want[l.ID] {
					found <- name
					return
				}
			}
		})
	}
	select {
	case name := <-found:
		return name
	case <-ctx.Done():
		t.Fatalf("no store copied anything of %s", victim)
		return ""
	}
}

// repairEvents are the lines worth keeping, of all that the stores log.
var repairEvents = []string{"starting", "store silent", "store lost", "store back", "store restarted", "repair round", "copy"}

// keepRepairLog returns what the stores logged about the repair, in order, and
// keeps the lines in a file of their own: the nodes go with the test.
func keepRepairLog(t *testing.T, r caseResult) []logLine {
	t.Helper()
	var log []logLine
	var kept strings.Builder
	for line := range strings.Lines(cluster(t, "logs")) {
		var l logLine
		if json.Unmarshal([]byte(line), &l) == nil && slices.Contains(repairEvents, l.Event) {
			log = append(log, l)
			kept.WriteString(line)
		}
	}
	slices.SortStableFunc(log, func(a, b logLine) int { return a.Time.Compare(b.Time) })
	name := fmt.Sprintf("pair-case-%s-%s+%s-%s.jsonl", r.Case, r.First, r.Second, r.Started.Format("20060102T150405Z"))
	if err := os.MkdirAll("logs", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("logs", name), []byte(kept.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return log
}

// used are the settings that say how fast a store notices and repairs.
var used = []string{
	"DTN_NUM_STORES", "DTN_REPLICAS", "DTN_STORE_LOST_SECONDS", "DTN_REPAIR_INTERVAL_SECONDS", "DTN_PROBE_INTERVAL_SECONDS",
	"DTN_TIMEOUT_MAX_MS", "DTN_MIN_WRITE_MBPS", "DTN_BACKGROUND_CONCURRENCY", "DTN_STORE_CONCURRENCY", "DTN_GC_GRACE_SECONDS",
}

// read fills in what the logs tell, from the first fault to the recovery.
func (r *caseResult) read(log []logLine, w *watched) {
	at := func(l logLine) *float64 {
		s := l.Time.Sub(w.injected).Seconds()
		return &s
	}
	until := w.until
	if until.IsZero() {
		until = time.Now()
	}
	copied := map[string]string{} // object -> who copied it first, until the last fault
	for _, l := range log {
		if l.Event == "starting" && r.Settings == nil {
			r.Settings = map[string]string{}
			for _, name := range used {
				r.Settings[name] = l.Config[name]
			}
		}
		if w.injected.IsZero() || l.Time.Before(w.begun) || l.Time.After(until) {
			continue
		}
		switch l.Event {
		case "store silent":
			r.Silences[l.Peer]++
		case "store lost":
			r.Noticed = at(l)
			r.Losses = append(r.Losses, loss{l.Peer, l.Node, *r.Noticed})
		case "copy":
			if !w.want[l.ID] {
				continue
			}
			if !l.copied() {
				r.Failed++
				continue
			}
			r.Copies++
			r.CopiedMB += float64(l.Bytes) / 1e6
			if l.Time.Before(w.injected) && copied[l.ID] == "" {
				copied[l.ID] = l.Node
			}
			// What was uploaded just before the faults is in nobody's
			// inventory yet, and is copied without waiting for a loss.
			if len(r.Losses) > 0 {
				if r.FirstCopy == nil {
					r.FirstCopy = at(l)
				}
				r.LastCopy = at(l)
			}
		}
	}
	if r.Second != atCopier || w.injected.IsZero() {
		return
	}
	r.Copier = &copier{}
	names := slices.Sorted(maps.Keys(w.held))
	for id := range w.want {
		if !w.held[r.Victims[0]][id] || copies(w.held, id) > replicas {
			continue
		}
		if copied[id] == "" {
			r.Copier.Missing++
		}
		// The repair of an object falls to the first holder that is left.
		for _, name := range placement.Order(id, names) {
			if name == r.Victims[0] || !w.held[name][id] {
				continue
			}
			if name == r.Victims[1] {
				r.Copier.Had++
				if copied[id] != name {
					r.Copier.Left++
				}
			}
			break
		}
	}
}

// The times of a repair and what the store that died had left, from a log
// made by hand: store a dies, and b while it copies what a had.
func TestReadingTheRepairFromTheLogs(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e"}
	begun := time.Now()
	injected := begun.Add(10 * time.Second)
	w := &watched{begun: begun, injected: injected, until: injected.Add(20 * time.Second),
		want: map[string]bool{}, held: map[string]map[string]bool{"a": {}, "b": {}, "c": {}, "d": {}, "e": {}}}
	i := 0
	// object is a new one that a has, whose repair falls to next.
	object := func(next string) string {
		for ; ; i++ {
			id := fmt.Sprint("object", i)
			home := placement.Order(id, names)[:replicas]
			if rest := slices.DeleteFunc(slices.Clone(home), func(n string) bool { return n == "a" }); len(rest) == replicas || rest[0] != next {
				continue
			}
			for _, name := range home {
				w.held[name][id] = true
			}
			w.want[id] = true
			i++
			return id
		}
	}
	done, pending, other := object("b"), object("b"), object("c")
	line := func(after float64, l logLine) logLine {
		l.Time = begun.Add(time.Duration(after * float64(time.Second)))
		return l
	}
	r := caseResult{pairResult: pairResult{Second: atCopier, Victims: []string{"a", "b"}}, Silences: map[string]int{}}
	r.read([]logLine{
		line(-5, logLine{Event: "starting", Config: map[string]string{"DTN_REPLICAS": "3"}}),
		line(-1, logLine{Event: "copy", Node: "c", ID: done, Result: "new", Bytes: 1e6}), // before the faults
		line(1, logLine{Event: "store silent", Node: "b", Peer: "a"}),
		line(8, logLine{Event: "store lost", Node: "b", Peer: "a"}),
		line(9, logLine{Event: "copy", Node: "b", ID: done, Result: "new", Bytes: 1e6}),
		line(9.5, logLine{Event: "copy", Node: "b", ID: pending, Result: "it does not answer", Bytes: 1e6}),
		line(16, logLine{Event: "store lost", Node: "c", Peer: "b"}),
		line(18, logLine{Event: "copy", Node: "c", ID: pending, Result: "new", Bytes: 2e6}),
		line(40, logLine{Event: "copy", Node: "c", ID: other, Result: "new", Bytes: 1e6}), // after recovering
	}, w)
	if r.Settings["DTN_REPLICAS"] != "3" || r.Silences["a"] != 1 || len(r.Losses) != 2 || r.Copies != 2 || r.CopiedMB != 3 || r.Failed != 1 {
		t.Errorf("%+v", r)
	}
	if r.FirstCopy == nil || *r.FirstCopy != -1 || *r.LastCopy != 8 || *r.Noticed != 6 {
		t.Errorf("first copy %v, last copy %v, noticed %v", r.FirstCopy, r.LastCopy, r.Noticed)
	}
	if r.Copier == nil || *r.Copier != (copier{Had: 2, Left: 1, Missing: 2}) {
		t.Errorf("%+v", r.Copier)
	}
}
