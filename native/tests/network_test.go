package tests

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// disposable starts nodes with quick settings and disks of their own, which
// are deleted at the end.
func disposable(t *testing.T, settings map[string]string) (map[string]*rpc.Conn, []string) {
	t.Helper()
	if os.Getenv("DTN_E2E") == "" {
		t.Skip("needs the nodes of deploy/cluster.sh; run make e2e")
	}
	for k, v := range settings {
		t.Setenv(k, v)
	}
	cluster(t, "down")
	t.Setenv("VOLUME_PREFIX", "dtn-e2e")
	cluster(t, "wipe") // whatever an interrupted run left
	t.Cleanup(func() { exec.Command("../deploy/cluster.sh", "wipe").Run() })
	cluster(t, "up")
	return connectAll(t)
}

var quick = map[string]string{
	"DTN_STORE_LOST_SECONDS": "5", "DTN_REPAIR_INTERVAL_SECONDS": "3", "DTN_PROBE_INTERVAL_SECONDS": "1",
	"DTN_GC_GRACE_SECONDS": "20",
}

// holders asks every store for its inventory. Those that do not answer are
// missing from the result.
func holders(t *testing.T, conns map[string]*rpc.Conn) map[string]map[string]bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	out := map[string]map[string]bool{}
	for name, c := range conns {
		inv, err := c.Inventory(ctx, rpc.Call{OpID: "e2e-inventory", Attempt: 1})
		if err != nil {
			continue
		}
		out[name] = map[string]bool{}
		for _, i := range inv {
			out[name][i.ID] = true
		}
	}
	return out
}

func eventually(t *testing.T, limit time.Duration, what string, ok func() bool) time.Duration {
	t.Helper()
	started := time.Now()
	for !ok() {
		if time.Since(started) > limit {
			t.Fatalf("not in %v: %s", limit, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return time.Since(started)
}

type song struct {
	id       string
	audio    []string // init, original and segments
	original string
}

func (d dtnCommand) song(conns map[string]*rpc.Conn, title string) song {
	d.t.Helper()
	s := song{id: d.run(0, "upload", tone(d.t, d.dir, 4), "--title", title, "--artist", "e2e", "--license", "CC0-1.0")}
	ctx, cancel := context.WithTimeout(d.t.Context(), 5*time.Second)
	defer cancel()
	for _, c := range conns {
		raw, err := c.Get(ctx, rpc.Call{OpID: "e2e-manifest", Attempt: 1}, s.id)
		if err != nil {
			continue
		}
		m := objects.DecodeObject(raw).Manifest
		s.original = m.Original
		s.audio = []string{m.Init, m.Original}
		for _, seg := range m.Segments {
			s.audio = append(s.audio, seg.ID)
		}
		return s
	}
	d.t.Fatal("no store has the manifest")
	return s
}

// The network splits 2 | 3, with the client first on one side and then on the
// other, for long enough that each side takes the other for lost. Then it
// heals and everything has to agree again.
func TestAPartitionAndItsReconciliation(t *testing.T) {
	conns, names := disposable(t, quick)
	readers, _ := connectAs(t, "listener")
	d := buildDtn(t)

	// Two songs that a pair of stores can play by itself.
	var small []string
	var withdrawn, kept song
	for try := 0; small == nil; try++ {
		if try == 10 {
			t.Fatal("no pair of stores holds two whole songs")
		}
		withdrawn = d.song(conns, fmt.Sprintf("withdrawn%d", try))
		kept = d.song(conns, fmt.Sprintf("kept%d", try))
		has := holders(t, conns)
		for i, a := range names {
			for _, b := range names[i+1:] {
				if !slices.ContainsFunc(append([]string{withdrawn.id, kept.id}, append(withdrawn.audio, kept.audio...)...),
					func(id string) bool { return !has[a][id] && !has[b][id] }) {
					small = []string{a, b}
				}
			}
		}
	}
	var large []string
	for _, name := range names {
		if !slices.Contains(small, name) {
			large = append(large, name)
		}
	}
	t.Logf("%v | %v", small, large)
	doubtful := d.song(conns, "doubtful")
	time.Sleep(4 * time.Second) // every store has the inventory of the rest

	// The client is with the three: everything works.
	cluster(t, "partition", strings.Join(small, ","), strings.Join(large, ",")+",client")
	cut := time.Now()
	d.run(0, "withdraw", withdrawn.id, "--only-track", "--reason", "e2e")
	during := d.song(map[string]*rpc.Conn{large[0]: conns[large[0]]}, "during")
	if out := d.run(0, "search", "withdrawn", "--json"); strings.Contains(out, withdrawn.id) || !strings.Contains(out, `"complete":true`) {
		t.Errorf("the side of three still finds the withdrawn track: %s", out)
	}

	// The client is with the two: it reads what is there, says what it does
	// not know, and cannot change anything.
	cluster(t, "partition", strings.Join(small, ",")+",client", strings.Join(large, ","))
	if out := d.run(0, "search", "e2e", "--json"); !strings.Contains(out, `"complete":false`) || !strings.Contains(out, kept.id) || strings.Contains(out, during.id) {
		t.Errorf("what the side of two finds: %s", out)
	}
	if out := d.run(0, "play", withdrawn.id, "--headless", "--json"); !strings.Contains(out, `"withdrawal_checked":false`) || !strings.Contains(out, `"stalls":0`) {
		t.Errorf("playing on the side of two: %s", out)
	}
	d.run(4, "upload", tone(t, d.dir, 4), "--title", "refused", "--artist", "e2e", "--license", "CC0-1.0")
	d.run(4, "withdraw", doubtful.id, "--only-track", "--reason", "e2e")

	// Each side has given the other for lost and restored what it could.
	eventually(t, 25*time.Second, "a copy of the manifest in the five disks", func() bool {
		return !slices.ContainsFunc(names, func(name string) bool {
			return exec.Command("docker", "exec", "dtn-"+name, "test", "-f", "/data/objects/"+kept.id).Run() != nil
		})
	})
	t.Logf("the partition lasted %v", time.Since(cut).Round(100*time.Millisecond))

	cluster(t, "heal")
	healed := time.Now()
	// The withdrawal is everywhere, and so are the replicas.
	took := eventually(t, 30*time.Second, "the tombstone in the five stores and three copies of everything", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		for _, name := range names {
			ts, err := readers[name].Tombstones(ctx, rpc.Call{OpID: "e2e-tombstones", Attempt: 1}, withdrawn.id, withdrawn.original)
			if err != nil || len(ts) == 0 {
				return false
			}
		}
		has := holders(t, conns)
		for _, s := range []song{kept, during} {
			for _, id := range append([]string{s.id}, s.audio...) {
				if copies(has, id) < replicas {
					return false
				}
			}
		}
		return true
	})
	t.Logf("reconciled %v after healing", took.Round(10*time.Millisecond))
	if out := d.run(0, "search", "e2e", "--json"); !strings.Contains(out, `"complete":true`) || strings.Contains(out, withdrawn.id) ||
		!strings.Contains(out, kept.id) || !strings.Contains(out, during.id) || strings.Contains(out, "refused") {
		t.Errorf("after healing: %s", out)
	}
	d.run(3, "play", withdrawn.id, "--headless")
	// The withdrawal that was not confirmed may have happened or not, but for
	// everyone alike.
	eventually(t, 10*time.Second, "one answer about the doubtful withdrawal", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		say := 0
		for _, name := range names {
			ts, err := readers[name].Tombstones(ctx, rpc.Call{OpID: "e2e-tombstones", Attempt: 1}, doubtful.id, doubtful.original)
			if err != nil {
				return false
			}
			say += len(ts)
		}
		if say == 0 || say == len(names) {
			t.Logf("the unconfirmed withdrawal is in %d stores", say)
			return true
		}
		return false
	})

	// The copies each side made for nothing go, and the withdrawn audio too.
	inUse := append(slices.Clone(kept.audio), during.audio...) // songs share the initial segment
	eventually(t, 40*time.Second, "exactly three copies, and none of what was withdrawn", func() bool {
		has := holders(t, conns)
		if len(has) != len(names) {
			return false
		}
		for _, id := range append([]string{kept.id, during.id}, inUse...) {
			if copies(has, id) != replicas {
				return false
			}
		}
		return !slices.ContainsFunc(withdrawn.audio, func(id string) bool {
			return copies(has, id) > 0 && !slices.Contains(inUse, id)
		})
	})
	t.Logf("no copy too many %v after healing", time.Since(healed).Round(100*time.Millisecond))
}

func copies(has map[string]map[string]bool, id string) (n int) {
	for _, h := range has {
		if h[id] {
			n++
		}
	}
	return n
}

// One node answers late and another loses packets: the client goes around them.
func TestPlaybackOverASlowAndALossyNode(t *testing.T) {
	_, _ = disposable(t, nil)
	d := buildDtn(t)
	id := d.run(0, "upload", tone(t, d.dir, 24), "--title", "slow", "--artist", "e2e", "--license", "CC0-1.0")
	cluster(t, "netem", "store-1", "delay", "400ms", "100ms")
	cluster(t, "netem", "store-2", "loss", "10%")
	out := d.run(0, "play", id, "--headless", "--json")
	t.Log(out[strings.LastIndex(out, "\n")+1:])
	if !strings.Contains(out, `"outcome":"finished"`) || !strings.Contains(out, `"stalls":0`) {
		t.Errorf("%s", out)
	}
}

// A store does what it was asked and its answer never arrives. The caller
// cannot know, and repeating it does no harm.
func TestALostAnswerAndADuplicate(t *testing.T) {
	conns, names := disposable(t, quick)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	data := []byte(fmt.Sprintf("object %d", time.Now().UnixNano()))
	id := ids.Of(data)
	home := placement.Order(id, names)
	c, call := conns[home[0]], rpc.Call{OpID: "e2e-lost-answer", Attempt: 1}
	if _, err := c.Handshake(ctx, call); err != nil {
		t.Fatal(err)
	}
	cluster(t, "mute", home[0])
	short, cancelShort := context.WithTimeout(ctx, 2*time.Second)
	_, err := c.Put(short, call, id, bytes.NewReader(data))
	cancelShort()
	if dtnerr.ClassOf(err) != dtnerr.ClassUnavailable {
		t.Fatalf("the lost answer gave %v, want Unavailable", err)
	}
	if log := cluster(t, "logs", call.OpID); !strings.Contains(log, `"result":"ok"`) {
		t.Fatalf("the store did not do what it was asked:\n%s", log)
	}
	cluster(t, "heal")
	call.Attempt = 2
	var again store.Stored
	eventually(t, 20*time.Second, "an answer after healing", func() bool {
		one, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		again, err = c.Put(one, call, id, bytes.NewReader(data))
		return err == nil
	})
	if again != store.StoredExisting {
		t.Errorf("the repeated request gave %q, want %q", again, store.StoredExisting)
	}
}

// A node comes back with an empty disk and a copy goes bad in another: the
// rest give both what they are missing.
func TestALostDiskAndADamagedCopyAreRestored(t *testing.T) {
	conns, names := disposable(t, quick)
	d := buildDtn(t)
	s := d.song(conns, "disk")
	all := append([]string{s.id}, s.audio...)
	time.Sleep(4 * time.Second)
	bad := placement.Order(s.original, names)[0]
	empty := placement.Order(s.original, names)[1]
	cluster(t, "corrupt", bad, s.original)
	cluster(t, "lose-disk", empty)
	if n := len(holders(t, map[string]*rpc.Conn{empty: conns[empty]})[empty]); n == len(all) {
		t.Error("the disk was not lost")
	}
	// Reading finds the damage and sets the copy aside.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := conns[bad].Get(ctx, rpc.Call{OpID: "e2e-damaged", Attempt: 1}, s.original); err == nil {
		t.Error("a damaged copy was served")
	}
	took := eventually(t, 25*time.Second, "three copies of everything", func() bool {
		has := holders(t, conns)
		return !slices.ContainsFunc(all, func(id string) bool { return copies(has, id) < replicas })
	})
	t.Logf("restored after %v", took.Round(10*time.Millisecond))
	if raw, err := os.ReadFile(filepath.Join("logs", "faults.jsonl")); err != nil || !strings.Contains(string(raw), `"fault":"lose-disk"`) {
		t.Errorf("the fault is not in the log: %v", err)
	}
}
