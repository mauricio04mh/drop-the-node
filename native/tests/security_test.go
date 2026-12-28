package tests

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

// Someone who may only listen tries to withdraw a track, going past dtn and
// straight to every store; the same request, repeated by someone who may, does
// it once (F20 and F21).
func TestOnlyACuratorWithdraws(t *testing.T) {
	conns, names := disposable(t, quick)
	d := buildDtn(t)
	s := d.song(conns, "permissions")
	tombstone := objects.EncodeTombstone(objects.Tombstone{TrackID: s.id, Reason: "e2e"})
	id := ids.Of(tombstone)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for _, who := range []string{"listener", "uploader", "admin"} {
		as, _ := connectAs(t, who)
		for _, name := range names {
			call := rpc.Call{OpID: "e2e-forbidden", Attempt: 1}
			if _, err := as[name].Put(ctx, call, id, bytes.NewReader(tombstone)); dtnerr.ClassOf(err) != dtnerr.ClassForbidden {
				t.Errorf("%s in %s: %v, want Forbidden", who, name, err)
			}
		}
	}
	if n := copies(holders(t, conns), id); n != 0 {
		t.Errorf("%d stores have a tombstone nobody was allowed to write", n)
	}
	if out := d.run(0, "search", "permissions", "--json"); !strings.Contains(out, s.id) {
		t.Errorf("the track is gone: %s", out)
	}
	if log := cluster(t, "logs", "e2e-forbidden"); !strings.Contains(log, `"caller":"listener/listener"`) || strings.Contains(log, "PRIVATE") {
		t.Errorf("the refusal is not in the log:\n%s", log)
	}

	d.run(0, "withdraw", s.id, "--only-track", "--reason", "e2e")
	d.run(0, "withdraw", s.id, "--only-track", "--reason", "e2e")
	if out := d.run(0, "search", "permissions", "--json"); strings.Contains(out, s.id) {
		t.Errorf("the track is still there: %s", out)
	}
	if n := copies(holders(t, conns), id); n != len(names) {
		t.Errorf("%d stores have the tombstone", n)
	}
}

// Each node has its own certificate and nothing else that signs or identifies.
func TestANodeHasOnlyItsOwnKey(t *testing.T) {
	if os.Getenv("DTN_E2E") == "" {
		t.Skip("needs the nodes of deploy/cluster.sh; run make e2e")
	}
	cluster(t, "up")
	out, err := exec.Command("docker", "exec", "dtn-store-3", "ls", "/etc/dtn/tls").Output()
	if got := strings.Join(strings.Fields(string(out)), " "); err != nil || got != "ca.crt store-3.crt store-3.key" {
		t.Errorf("%q, %v", got, err)
	}
}
