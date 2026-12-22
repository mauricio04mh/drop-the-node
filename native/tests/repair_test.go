package tests

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

// tone writes a sound nobody uploaded before.
func tone(t *testing.T, dir string, seconds int) string {
	t.Helper()
	path := filepath.Join(dir, "song.wav")
	run := time.Now().UnixNano()
	source := fmt.Sprintf("sine=frequency=%d.%06d:duration=%d", 200+run%800, run/800%1_000_000, seconds)
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", source, path).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return path
}

// The store of a node dies, not the node: its supervisor starts it again.
func TestTheSupervisorBringsTheStoreBack(t *testing.T) {
	if os.Getenv("DTN_E2E") == "" {
		t.Skip("needs the nodes of deploy/cluster.sh; run make e2e")
	}
	cluster(t, "up")
	conns, _ := connectAll(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	call := rpc.Call{OpID: "e2e-crash", Attempt: 1}
	before, err := conns["store-2"].Handshake(ctx, call)
	if err != nil {
		t.Fatal(err)
	}
	crashed := time.Now()
	cluster(t, "crash", "store-2")
	for {
		one, cancel := context.WithTimeout(ctx, time.Second)
		after, err := conns["store-2"].Handshake(one, call)
		cancel()
		if err == nil && after.Incarnation == before.Incarnation+1 {
			t.Logf("back after %v", time.Since(crashed).Round(time.Millisecond))
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("it did not come back: %+v, %v", after, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if log := cluster(t, "logs"); !strings.Contains(log, `"cause":"signal: killed"`) {
		t.Error("the supervisor did not log why the store ended")
	}
}

// Two whole nodes are lost for good. The three left end up with a copy of
// every object, with no process in charge of it, and stats and trace show it.
func TestTheNodesLeftRestoreTheReplicas(t *testing.T) {
	if os.Getenv("DTN_E2E") == "" {
		t.Skip("needs the nodes of deploy/cluster.sh; run make e2e")
	}
	const lost, interval = 6, 4
	t.Setenv("DTN_STORE_LOST_SECONDS", fmt.Sprint(lost))
	t.Setenv("DTN_REPAIR_INTERVAL_SECONDS", fmt.Sprint(interval))
	t.Setenv("DTN_PROBE_INTERVAL_SECONDS", "1")
	cluster(t, "down") // the settings are given when a node is created
	t.Cleanup(func() { exec.Command("../deploy/cluster.sh", "down").Run() })
	cluster(t, "up")
	conns, names := connectAll(t)
	d := buildDtn(t)
	id := d.run(0, "upload", tone(t, d.dir, 20), "--title", "repair", "--artist", "e2e", "--license", "CC0-1.0")

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	call := rpc.Call{OpID: "e2e-repair", Attempt: 1}
	var m *objects.Manifest
	for _, name := range names {
		if raw, err := conns[name].Get(ctx, call, id); err == nil {
			m = objects.DecodeObject(raw).Manifest
			break
		}
	}
	if m == nil {
		t.Fatal("no store has the manifest")
	}
	want := []string{id, m.Init, m.Original}
	for _, s := range m.Segments {
		want = append(want, s.ID)
	}

	time.Sleep(2 * interval * time.Second) // every store has seen the others
	cluster(t, "kill", "store-1")
	cluster(t, "kill", "store-4")
	killed := time.Now()
	for {
		missing := 0
		for _, name := range []string{"store-2", "store-3", "store-5"} {
			inv, err := conns[name].Inventory(ctx, call)
			if err != nil {
				missing += len(want)
				continue
			}
			has := map[string]bool{}
			for _, i := range inv {
				has[i.ID] = true
			}
			for _, id := range want {
				if !has[id] {
					missing++
				}
			}
		}
		took := time.Since(killed)
		if missing == 0 {
			t.Logf("%d objects with 3 replicas again after %v", len(want), took.Round(10*time.Millisecond))
			// The objective of docs/decisions.md, plus what noticing it takes.
			if limit := (lost + 2*interval + 5) * time.Second; took > limit {
				t.Errorf("it took %v, more than %v", took, limit)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("%d copies still missing after %v", missing, took)
		}
		time.Sleep(200 * time.Millisecond)
	}
	d.run(0, "play", id, "--headless")

	out, _ := exec.Command("../deploy/cluster.sh", "stats").CombinedOutput() // exit 4: two do not answer
	t.Logf("stats:\n%s", out)
	if strings.Count(string(out), "does not answer") != 2 {
		t.Error("stats does not show the two nodes that are down")
	}
	op := regexp.MustCompile(`"op_id":"(repair-[0-9a-f]+)","id":"[0-9a-f]+","to"`).FindStringSubmatch(cluster(t, "logs"))
	if op == nil {
		t.Fatal("no copy in the logs")
	}
	if trace := cluster(t, "trace", op[1]); !strings.Contains(trace, "copy") || !strings.Contains(trace, "repair round") {
		t.Errorf("trace:\n%s", trace)
	} else {
		t.Logf("trace of %s:\n%s", op[1], trace)
	}
}
