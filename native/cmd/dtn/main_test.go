package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mauricio04mh/drop-the-node/native/internal/client"
	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/playback"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcluster"
)

type world struct {
	t      *testing.T
	stores *testcluster.Cluster
	env    map[string]string
	certs  map[identity.Role]map[string]string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, stores: testcluster.New(t)}
	dir := t.TempDir()
	raw, _ := json.Marshal(w.stores.Members)
	path := filepath.Join(dir, "members.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	w.env = map[string]string{"DTN_MEMBERS_FILE": path,
		"DTN_LOG_FILE": filepath.Join(dir, "logs", "dtn.log"), "DTN_HISTORY_FILE": filepath.Join(dir, "logs", "history.jsonl")}
	w.certs = map[identity.Role]map[string]string{}
	for _, role := range []identity.Role{identity.Listener, identity.Uploader, identity.Curator} {
		w.certs[role] = testcerts.Env(t, role, "ana")
	}
	return w
}

// dtn runs a command as whoever may run it and checks its exit code.
func (w *world) dtn(want int, argv ...string) (out, errOut string) {
	w.t.Helper()
	role := identity.Listener
	if slices.Contains(argv, "upload") {
		role = identity.Uploader
	} else if slices.Contains(argv, "withdraw") {
		role = identity.Curator
	}
	return w.as(role, want, argv...)
}

func (w *world) as(role identity.Role, want int, argv ...string) (out, errOut string) {
	w.t.Helper()
	env := maps.Clone(w.certs[role])
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, w.env)
	var o, e bytes.Buffer
	if code := run(w.t.Context(), argv, config.Map(env), &o, &e); code != want {
		w.t.Fatalf("dtn %s: exit %d, want %d\n%s%s", strings.Join(argv, " "), code, want, o.String(), e.String())
	}
	return o.String(), e.String()
}

func song(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	path := filepath.Join(t.TempDir(), "song.wav")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=duration=5", path).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return path
}

func TestEveryCommandOnRealAudio(t *testing.T) {
	w, file := newWorld(t), song(t)
	up := func(title string) []string {
		return []string{"upload", file, "--title", title, "--artist=Ana", "--license", "CC0-1.0"}
	}
	id := strings.TrimSpace(first(w.dtn(0, up("Mar")...)))
	if again := strings.TrimSpace(first(w.dtn(0, up("Mar")...))); again != id || len(id) != 64 {
		t.Fatalf("uploading twice gave %q and %q", id, again)
	}
	if out, _ := w.dtn(0, "search", "mar", "ANA"); out != id+"  Ana — Mar  (0:05, CC0-1.0)\n1 track · complete result\n" {
		t.Errorf("search printed %q", out)
	}
	var r client.SearchResult
	out, _ := w.dtn(0, "--json", "list")
	if err := json.Unmarshal([]byte(out), &r); err != nil || len(r.Tracks) != 1 || !r.Complete || r.Tracks[0].TrackID != id {
		t.Errorf("list printed %q", out)
	}

	// A wrong title is corrected without giving up the recording...
	w.dtn(0, "withdraw", id, "--only-track", "--reason", "typo")
	w.dtn(5, up("Mar")...)
	fixed := strings.TrimSpace(first(w.dtn(0, up("El mar")...)))
	// ...and a missing license ends every track of it.
	if out, _ := w.dtn(0, "withdraw", "--reason", "no license", fixed, "--json"); out != `{"withdrawn":"`+fixed+`"}`+"\n" {
		t.Errorf("withdraw printed %q", out)
	}
	_, errOut := w.dtn(5, up("Another title")...)
	if !strings.Contains(errOut, "no license") || !strings.Contains(errOut, "[op ") || strings.Contains(errOut, "uncertain") {
		t.Errorf("conflict printed %q", errOut)
	}
	if out, _ := w.dtn(0, "list"); out != "0 tracks · complete result\n" {
		t.Errorf("list printed %q", out)
	}

	for _, name := range []string{"DTN_LOG_FILE", "DTN_HISTORY_FILE"} {
		raw, err := os.ReadFile(w.env[name])
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(raw)) {
			if !json.Valid([]byte(line)) {
				t.Fatalf("%s has a line that is not JSON: %q", name, line)
			}
		}
	}
}

// The same file and metadata give the same track in the prototype, whose real
// client runs here on its in-memory cluster.
func TestTheSameUploadHasTheSameIdInThePrototype(t *testing.T) {
	w, wav := newWorld(t), song(t)
	mp3 := filepath.Join(t.TempDir(), "song.mp3")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-i", wav, "-metadata", "title=x", mp3).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	title, artist, license := ` Canción <&> "ñ" 😀`, "Ana", "CC-BY-4.0"
	for _, file := range []string{wav, mp3} {
		out, err := exec.Command("python3", "-B", "../../tools/prototype_upload.py", "../../../prototype", file, title, artist, license).Output()
		if err != nil {
			t.Fatalf("prototype: %v", err)
		}
		if got := first(w.dtn(0, "upload", file, "--title", title, "--artist", artist, "--license", license)); got != string(out) {
			t.Errorf("%s: native %s, prototype %s", filepath.Base(file), got, out)
		}
	}
}

func first(a, _ string) string { return a }

func TestExitCodesTellTheErrorsApart(t *testing.T) {
	w := newWorld(t)
	never := strings.Repeat("0", 64)
	w.dtn(3, "withdraw", never, "--reason", "x")
	w.dtn(2, "withdraw", "nonsense", "--reason", "x")
	w.dtn(2, "withdraw", never, "--reason", " ")
	w.dtn(2, "upload", "/no/such/file", "--title", "t", "--artist", "a", "--license", "CC0-1.0")
	w.dtn(2, "search", strings.Repeat("x", 201))
	w.dtn(3, "play", never, "--headless")
	w.dtn(2, "play", "nonsense", "--headless")
	if !playback.HasSpeakers {
		w.dtn(4, "play", never) // asks for a sound this build does not have
	}

	_, errOut := w.dtn(3, "--json", "withdraw", never, "--reason", "x")
	var e struct{ Error, Message, Op_id string }
	if err := json.Unmarshal([]byte(errOut), &e); err != nil || e.Error != "NotFound" || e.Op_id == "" {
		t.Errorf("printed %q", errOut)
	}
}

func TestWithStoresDown(t *testing.T) {
	w := newWorld(t)
	w.stores.Stop("store-1", "store-2", "store-3")
	if out, _ := w.dtn(0, "list"); out != "0 tracks · INCOMPLETE result: no answer from store-1, store-2, store-3\n" {
		t.Errorf("printed %q", out)
	}
	w.stores.Stop("store-4", "store-5")
	w.dtn(0, "list")
	_, errOut := w.dtn(4, "withdraw", strings.Repeat("0", 64), "--reason", "x")
	if strings.Contains(errOut, "uncertain") {
		t.Errorf("nothing was tried, but it printed %q", errOut)
	}
}

func TestConfigurationErrorsAreNotContractErrors(t *testing.T) {
	w := newWorld(t)
	for name, value := range map[string]string{
		"DTN_REPLICAS": "2", "DTN_NUM_STORES": "4", "DTN_MEMBERS_FILE": "/no/such/file", "DTN_RETRY_BUDGET": "many",
		"DTN_TLS_KEY": "/no/such/file",
	} {
		old, had := w.env[name]
		w.env[name] = value
		if _, errOut := w.dtn(1, "list"); !strings.Contains(errOut, "ConfigError") {
			t.Errorf("%s: printed %q", name, errOut)
		}
		if delete(w.env, name); had {
			w.env[name] = old
		}
	}
	// A log that cannot be written is only a warning.
	w.env["DTN_LOG_FILE"] = "/proc/no/log"
	if _, errOut := w.dtn(0, "list"); !strings.Contains(errOut, "warning") {
		t.Errorf("printed %q", errOut)
	}
}

func TestUsage(t *testing.T) {
	w := &world{t: t, env: map[string]string{"DTN_LOG_FILE": "/nowhere"}}
	for _, argv := range [][]string{{}, {"fly"}, {"list", "x"}, {"withdraw", "x"}, {"upload"}, {"list", "--nope"}, {"upload", "f", "--title", "t"}} {
		w.dtn(2, argv...)
	}
	w.dtn(0, "-h")
	w.dtn(0, "upload", "--help")
	c, err := parse([]string{"search", "a", "--json", "b", "--", "-v", "c"})
	if err != nil || !c.json || c.verbose || !slices.Equal(c.args, []string{"a", "b", "-v", "c"}) {
		t.Errorf("%+v, %v", c, err)
	}
}

func TestARoleMayDoOnlyItsOperations(t *testing.T) {
	w := newWorld(t)
	upload := []string{"upload", "/no/such/file", "--title", "t", "--artist", "a", "--license", "CC0-1.0"}
	withdraw := []string{"withdraw", strings.Repeat("0", 64), "--reason", "x"}
	w.as(identity.Listener, 6, upload...)
	w.as(identity.Curator, 6, upload...)
	w.as(identity.Listener, 6, withdraw...)
	if _, errOut := w.as(identity.Uploader, 6, withdraw...); !strings.Contains(errOut, "Forbidden") {
		t.Errorf("printed %q", errOut)
	}
	w.as(identity.Uploader, 0, "list")
	w.as(identity.Curator, 0, "list")
	if _, errOut := w.as("nobody", 1, "list"); !strings.Contains(errOut, "ConfigError") {
		t.Errorf("without a certificate: %q", errOut)
	}
}

// With certificates of another system no store can be trusted, and that is
// not the same as no store being up.
func TestCertificatesOfAnotherSystem(t *testing.T) {
	w := newWorld(t)
	w.certs[identity.Listener] = testcerts.OtherEnv(t, identity.Listener, "ana")
	if _, errOut := w.dtn(1, "list"); !strings.Contains(errOut, "certificate is not valid here") {
		t.Errorf("printed %q", errOut)
	}
}
