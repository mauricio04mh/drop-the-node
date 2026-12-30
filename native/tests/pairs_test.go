package tests

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

// Every kind of fault that takes a store away. "isolate" goes last: a
// partition only gives its rules to the nodes that are running, so it has to
// come after the fault of the other node.
var pairFaults = []string{"crash", "kill", "freeze", "lose-disk", "isolate"}

// Longer than any recovery measured so far, and shorter than the playback.
const pairRecovery = 45 * time.Second

// pairResult is a row of the table, and a line of logs/pairs.jsonl.
type pairResult struct {
	First      string   `json:"first"`
	Second     string   `json:"second"`
	Victims    []string `json:"victims"`
	Inject     float64  `json:"inject_s"`
	Stalls     int      `json:"stalls"`
	Switches   int      `json:"source_switches"`
	LateStalls int      `json:"late_stalls"`  // of the playback that starts with the faults
	LateStart  float64  `json:"late_start_s"` // and how long it takes to sound
	Uploads    int      `json:"uploads"`
	SlowUpload float64  `json:"slowest_upload_s"`
	Searches   int      `json:"searches"`
	SlowSearch float64  `json:"slowest_search_s"`
	Failures   []string `json:"failures"` // of the clients
	Objects    int      `json:"objects"`
	Recovered  float64  `json:"recovered_s"` // from the last fault; -1 if never
	Returned   float64  `json:"returned_s"`  // from undoing them; -1 if never
}

// Two components fail at once, in every combination, while one client plays,
// another uploads and another searches. No client may notice more than a
// delay, and every object has to get its three copies back by itself.
//
// The two victims hold the same segment, which is still to be asked for, so
// only one copy of it is left. It takes about 25 minutes: make pairs.
func TestEveryPairOfFaults(t *testing.T) {
	if os.Getenv("DTN_PAIRS") == "" {
		t.Skip("takes about 25 minutes; run make pairs")
	}
	d := buildDtn(t)
	var rows []pairResult
	run := func(first, second string) {
		t.Run(first+"+"+second, func(t *testing.T) {
			r := onePair(t, dtnCommand{t, d.bin, t.TempDir()}, first, second)
			rows = append(rows, r)
			recordPair(t, r)
		})
	}
	run("none", "none") // what the clients see with no fault at all
	for i, first := range pairFaults {
		for _, second := range pairFaults[i:] {
			run(first, second)
		}
	}
	t.Log("\n" + pairTable(rows))
}

func onePair(t *testing.T, d dtnCommand, first, second string) pairResult {
	conns, names := disposable(t, quick)
	r := pairResult{First: first, Second: second, Recovered: -1, Returned: -1, Failures: []string{}}

	main := fmt.Sprintf("main%d", time.Now().UnixNano())
	id := d.run(0, "upload", tone(t, t.TempDir(), 60), "--title", main, "--artist", "pairs", "--license", "CC0-1.0")
	m := manifestOf(t, conns, id)
	// The last segment is not asked for until the playback is well advanced.
	r.Victims = placement.Order(m.Segments[len(m.Segments)-1].ID, names)[:2]
	time.Sleep(4 * time.Second) // every store has the inventory of the rest

	load := &pairLoad{d: d, confirmed: map[string]string{id: main}}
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
	clients.Go(func() { load.upload(t, stop, &r) })
	clients.Go(func() { load.search(stop, &r) })
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the playback did not start")
	}
	time.Sleep(3 * time.Second)

	before := load.known() // these had their copies before anything failed
	injecting := time.Now()
	inject(t, names, first, second, r.Victims)
	injected := time.Now()
	r.Inject = injected.Sub(injecting).Seconds()
	playing.Go(func() { late = load.play(id, "the playback begun with the faults", func() {}) })

	want := map[string]bool{}
	for track := range before {
		for _, object := range objectsOf(t, conns, track) {
			want[object] = true
		}
	}
	r.Objects = len(want)
	r.Recovered = await(pairRecovery, injected, func() bool { return missing(t, conns, want) == 0 })
	if r.Recovered < 0 {
		t.Errorf("%d of %d objects without three copies %v after the faults", missing(t, conns, want), len(want), pairRecovery)
	}

	playing.Wait()
	halt()
	clients.Wait()
	r.Stalls, r.Switches, r.LateStalls, r.LateStart = early.Stalls, early.SourceSwitches, late.Stalls, late.TimeToStart

	// Everything comes back, with what was uploaded in the meantime.
	undo(t, first, r.Victims[0])
	undo(t, second, r.Victims[1])
	undone := time.Now()
	r.Returned = await(pairRecovery, undone, func() bool {
		all := map[string]bool{}
		return len(inventories(t, conns)) == len(names) && collect(conns, load.known(), all) && missing(t, conns, all) == 0
	})
	if r.Returned < 0 {
		t.Errorf("the five stores did not get everything back %v after undoing the faults", pairRecovery)
	}
	for track := range load.known() {
		for _, object := range objectsOf(t, conns, track) {
			if !readable(t, conns, object) {
				t.Errorf("no store gives the right bytes of %s, of the confirmed track %s", object, track)
			}
		}
	}

	r.Failures = append(r.Failures, load.failures...)
	for _, f := range r.Failures {
		t.Errorf("a client was left without service: %s", f)
	}
	t.Logf("%+v", r)
	return r
}

// inject causes both faults, one right after the other.
func inject(t *testing.T, names []string, first, second string, victims []string) {
	t.Helper()
	var isolated []string
	for i, fault := range []string{first, second} {
		switch fault {
		case "none":
		case "isolate":
			isolated = append(isolated, victims[i])
		default:
			cluster(t, fault, victims[i])
		}
	}
	if isolated == nil {
		return
	}
	rest := []string{"client"}
	for _, name := range names {
		if !slices.Contains(isolated, name) {
			rest = append(rest, name)
		}
	}
	cluster(t, append([]string{"partition", strings.Join(rest, ",")}, isolated...)...)
}

func undo(t *testing.T, fault, victim string) {
	t.Helper()
	switch fault {
	case "kill":
		cluster(t, "start", victim)
	case "freeze":
		cluster(t, "resume", victim)
	case "isolate":
		cluster(t, "heal")
	}
}

// await returns the seconds since a moment until ok, or -1.
func await(limit time.Duration, since time.Time, ok func() bool) float64 {
	for time.Since(since) < limit {
		if ok() {
			return time.Since(since).Seconds()
		}
		time.Sleep(100 * time.Millisecond)
	}
	return -1
}

// inventories asks every store at once, so one that hangs does not use up the
// time of the rest. Those that do not answer are missing from the result.
func inventories(t *testing.T, conns map[string]*rpc.Conn) map[string]map[string]bool {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	out := map[string]map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, c := range conns {
		wg.Go(func() {
			inv, err := c.Inventory(ctx, rpc.Call{OpID: "pairs-inventory", Attempt: 1})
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

func missing(t *testing.T, conns map[string]*rpc.Conn, want map[string]bool) (n int) {
	has := inventories(t, conns)
	for id := range want {
		if copies(has, id) < replicas {
			n++
		}
	}
	return n
}

// fetch gets an object from whichever store gives its right bytes first.
func fetch(conns map[string]*rpc.Conn, id string) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := make(chan []byte, len(conns))
	for _, c := range conns {
		go func() {
			raw, err := c.Get(ctx, rpc.Call{OpID: "pairs-get", Attempt: 1}, id)
			if err != nil || ids.Of(raw) != id {
				raw = nil
			}
			got <- raw
		}()
	}
	for range conns {
		if raw := <-got; raw != nil {
			return raw
		}
	}
	return nil
}

func readable(t *testing.T, conns map[string]*rpc.Conn, id string) bool {
	t.Helper()
	return fetch(conns, id) != nil
}

func manifestOf(t *testing.T, conns map[string]*rpc.Conn, track string) *objects.Manifest {
	t.Helper()
	raw := fetch(conns, track)
	if raw == nil {
		t.Fatalf("no store has the manifest of %s", track)
	}
	return objects.DecodeObject(raw).Manifest
}

func objectsOf(t *testing.T, conns map[string]*rpc.Conn, track string) []string {
	t.Helper()
	return parts(track, manifestOf(t, conns, track))
}

func parts(track string, m *objects.Manifest) []string {
	out := []string{track, m.Init, m.Original}
	for _, s := range m.Segments {
		out = append(out, s.ID)
	}
	return out
}

// collect adds the objects of the tracks to all; false if one has no manifest.
func collect(conns map[string]*rpc.Conn, tracks map[string]string, all map[string]bool) bool {
	for track := range tracks {
		raw := fetch(conns, track)
		if raw == nil {
			return false
		}
		for _, object := range parts(track, objects.DecodeObject(raw).Manifest) {
			all[object] = true
		}
	}
	return true
}

// pairLoad is what the clients do during a pair. They run at the same time as
// the test, so they write down their failures instead of ending it.
type pairLoad struct {
	d         dtnCommand
	mu        sync.Mutex
	confirmed map[string]string // track -> title
	failures  []string
}

func (l *pairLoad) known() map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]string{}
	for id, title := range l.confirmed {
		out[id] = title
	}
	return out
}

func (l *pairLoad) fail(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures = append(l.failures, fmt.Sprintf(format, args...))
}

func (l *pairLoad) command(args ...string) *exec.Cmd {
	cmd := exec.Command(l.d.bin, args...)
	cmd.Dir = l.d.dir
	cmd.Env = environment(l.d.t, args[0])
	return cmd
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	} else if err != nil {
		return -1
	}
	return 0
}

func (l *pairLoad) upload(t *testing.T, stop chan struct{}, r *pairResult) {
	for ; ; r.Uploads++ {
		select {
		case <-stop:
			return
		case <-time.After(500 * time.Millisecond):
		}
		dir, err := os.MkdirTemp(l.d.dir, "upload")
		if err != nil {
			l.fail("upload %d: %v", r.Uploads, err)
			return
		}
		path, title := filepath.Join(dir, "song.wav"), fmt.Sprintf("extra%d", time.Now().UnixNano())
		run := time.Now().UnixNano()
		source := fmt.Sprintf("sine=frequency=%d.%06d:duration=4", 200+run%800, run/800%1_000_000)
		if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", source, path).CombinedOutput(); err != nil {
			l.fail("upload %d: %v: %s", r.Uploads, err, out)
			return
		}
		cmd := l.command("upload", path, "--title", title, "--artist", "pairs", "--license", "CC0-1.0")
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		started := time.Now()
		if code := exitCode(cmd.Run()); code != 0 {
			l.fail("upload %d: exit %d after %v: %s", r.Uploads, code, time.Since(started).Round(time.Millisecond), strings.TrimSpace(errOut.String()))
			continue
		}
		r.SlowUpload = max(r.SlowUpload, time.Since(started).Seconds())
		l.mu.Lock()
		l.confirmed[strings.TrimSpace(out.String())] = title
		l.mu.Unlock()
	}
}

func (l *pairLoad) search(stop chan struct{}, r *pairResult) {
	for ; ; r.Searches++ {
		select {
		case <-stop:
			return
		case <-time.After(300 * time.Millisecond):
		}
		expected := l.known() // confirmed before the search begins
		cmd := l.command("search", "pairs", "--json")
		var errOut bytes.Buffer
		cmd.Stderr = &errOut
		started := time.Now()
		out, err := cmd.Output()
		took := time.Since(started)
		if code := exitCode(err); code != 0 {
			l.fail("search %d: exit %d after %v: %s", r.Searches, code, took.Round(time.Millisecond), strings.TrimSpace(errOut.String()))
			continue
		}
		r.SlowSearch = max(r.SlowSearch, took.Seconds())
		if !strings.Contains(string(out), `"complete":true`) {
			l.fail("search %d: not complete after %v: %.300s", r.Searches, took.Round(time.Millisecond), out[max(0, len(out)-300):])
			continue
		}
		for id := range expected {
			if !strings.Contains(string(out), id) {
				l.fail("search %d: says it is complete, without the confirmed track %s", r.Searches, id)
			}
		}
	}
}

type playSummary struct {
	Outcome           string  `json:"outcome"`
	Stalls            int     `json:"stalls"`
	SourceSwitches    int     `json:"source_switches"`
	SegmentsDelivered int     `json:"segments_delivered"`
	SegmentsTotal     int     `json:"segments_total"`
	TimeToStart       float64 `json:"time_to_start"`
}

func (l *pairLoad) play(id, what string, started func()) (s playSummary) {
	cmd := l.command("play", id, "--headless", "--json")
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		l.fail("%s: %v", what, err)
		return s
	}
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		var line struct {
			Event   string
			Summary *playSummary
		}
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			l.fail("%s: %v: %s", what, err, lines.Text())
		}
		if line.Event == "started" {
			started()
		}
		if line.Summary != nil {
			s = *line.Summary
		}
	}
	code := exitCode(cmd.Wait())
	if code != 0 || s.Outcome != "finished" || s.Stalls != 0 || s.SegmentsTotal == 0 || s.SegmentsDelivered != s.SegmentsTotal {
		l.fail("%s: exit %d, %+v: %s", what, code, s, strings.TrimSpace(errOut.String()))
	}
	return s
}

// recordPair adds the result to logs/pairs.jsonl, the evidence of the table.
func recordPair(t *testing.T, r pairResult) {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("logs", 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join("logs", "pairs.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
}

func pairTable(rows []pairResult) string {
	var b strings.Builder
	b.WriteString("| Pair | Stalls | Uploads (slowest) | Searches (slowest) | Failures | Three copies again | Back to five stores |\n|---|---|---|---|---|---|---|\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "| %s + %s | %d, %d | %d (%.1f s) | %d (%.1f s) | %d | %.1f s | %.1f s |\n", r.First, r.Second,
			r.Stalls, r.LateStalls, r.Uploads, r.SlowUpload, r.Searches, r.SlowSearch, len(r.Failures), r.Recovered, r.Returned)
	}
	return b.String()
}
