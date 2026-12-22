package tests

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dtnCommand runs the real binary against the nodes.
type dtnCommand struct {
	t   *testing.T
	bin string
	dir string
}

func buildDtn(t *testing.T) dtnCommand {
	t.Helper()
	d := dtnCommand{t, filepath.Join(t.TempDir(), "dtn"), t.TempDir()}
	if out, err := exec.Command("go", "build", "-o", d.bin, "../cmd/dtn").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return d
}

func (d dtnCommand) run(want int, args ...string) string {
	d.t.Helper()
	members, err := filepath.Abs("../deploy/members.json")
	if err != nil {
		d.t.Fatal(err)
	}
	cmd := exec.Command(d.bin, args...)
	cmd.Dir = d.dir // its logs go there
	cmd.Env = append(os.Environ(), "DTN_MEMBERS_FILE="+members)
	started := time.Now()
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		d.t.Fatal(err)
	}
	d.t.Logf("dtn %s: exit %d in %v", args[0], code, time.Since(started).Round(time.Millisecond))
	if code != want {
		d.t.Fatalf("dtn %s: exit %d, want %d\n%s", strings.Join(args, " "), code, want, out)
	}
	return strings.TrimSpace(string(out))
}

func (d dtnCommand) find(title string) (found, complete bool, unreachable int) {
	d.t.Helper()
	var r struct {
		Tracks      []struct{ Title string }
		Complete    bool
		Unreachable []string
	}
	if err := json.Unmarshal([]byte(d.run(0, "search", title, "--json")), &r); err != nil {
		d.t.Fatal(err)
	}
	return len(r.Tracks) == 1, r.Complete, len(r.Unreachable)
}

// Uploading, searching and withdrawing go on with two whole nodes down, one
// dead and one frozen, and stop claiming anything with three.
func TestTheClientSurvivesTwoNodes(t *testing.T) {
	if os.Getenv("DTN_E2E") == "" {
		t.Skip("needs the nodes of deploy/cluster.sh; run make e2e")
	}
	cluster(t, "up")
	d := buildDtn(t)
	song := filepath.Join(d.dir, "song.wav")
	run := time.Now().UnixNano()
	// A tone nobody uploaded before: withdrawals are for good.
	source := fmt.Sprintf("sine=frequency=%d.%06d:duration=20", 200+run%800, run/800%1_000_000)
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", source, song).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	upload := func(want int, title string) string {
		return d.run(want, "upload", song, "--title", title, "--artist", "e2e", "--license", "CC0-1.0")
	}
	before, during, after := fmt.Sprintf("before%d", run), fmt.Sprintf("during%d", run), fmt.Sprintf("after%d", run)
	upload(0, before)

	t.Cleanup(func() {
		exec.Command("docker", "unpause", "dtn-store-4").Run()
		exec.Command("../deploy/cluster.sh", "start", "store-2").Run()
		exec.Command("../deploy/cluster.sh", "start", "store-5").Run()
	})
	cluster(t, "kill", "store-2")
	if out, err := exec.Command("docker", "pause", "dtn-store-4").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if found, complete, down := d.find(before); !found || !complete || down != 2 {
		t.Errorf("with two nodes down: found %v, complete %v, %d unreachable", found, complete, down)
	}
	id := upload(0, during)
	d.run(0, "withdraw", id, "--only-track", "--reason", "e2e")
	if found, complete, _ := d.find(during); found || !complete {
		t.Errorf("after withdrawing it: found %v, complete %v", found, complete)
	}

	cluster(t, "kill", "store-5")
	if _, complete, down := d.find(before); complete || down != 3 {
		t.Errorf("with three nodes down: complete %v, %d unreachable", complete, down)
	}
	upload(4, after)
}
