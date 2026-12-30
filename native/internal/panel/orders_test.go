package panel

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/client"
	"github.com/mauricio04mh/drop-the-node/native/internal/cluster"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/playback"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcluster"
)

// output counts how many sessions are sounding.
type output struct {
	playback.Headless
	w    *world
	once sync.Once
}

func (o *output) Start(pull func([]byte)) error {
	o.w.sound(+1)
	return o.Headless.Start(pull)
}

func (o *output) Close() error {
	o.once.Do(func() { o.w.sound(-1) })
	return o.Headless.Close()
}

type world struct {
	t      *testing.T
	panel  *Panel
	stores *testcluster.Cluster

	mu             sync.Mutex
	opened, closed int
}

func (w *world) sound(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if n > 0 {
		w.opened++
	} else {
		w.closed++
	}
}

func setup(t *testing.T, roles ...identity.Role) *world {
	t.Helper()
	w := &world{t: t, stores: testcluster.New(t)}
	cfg := w.stores.Config(nil)
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	as := func(role identity.Role) *client.Client {
		c, _, err := cluster.Connect(t.Context(), cfg, w.stores.Members, testcerts.For(t, role, "ana"), "connect", log)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return client.New(c, cfg, log, client.NewHistory(io.Discard))
	}
	o := Options{Client: as(identity.Listener), Members: w.stores.Members, PingLimit: time.Second, Log: log, MaxUpload: 1 << 20,
		Output: func() (playback.Output, error) { return &output{w: w}, nil }}
	for _, r := range roles {
		switch r {
		case identity.Uploader:
			o.Uploader = as(r)
		case identity.Curator:
			o.Curator = as(r)
		}
	}
	w.panel = New(o)
	t.Cleanup(func() { w.panel.stop() })
	return w
}

// send gives an order, or asks, as the page does.
func (w *world) send(method, path, body string) (int, map[string]any) {
	w.t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	r.RemoteAddr, r.Host = "127.0.0.1:5000", "127.0.0.1:8410"
	r.Header.Set(orderHeader, "1")
	rec := httptest.NewRecorder()
	w.panel.Handler(8410).ServeHTTP(rec, r)
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		w.t.Errorf("%s %s: %q", method, path, rec.Body)
	}
	return rec.Code, doc
}

func (w *world) upload(title string) string {
	w.t.Helper()
	path := filepath.Join(w.t.TempDir(), "tone.flac")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=duration=8", path).CombinedOutput(); err != nil {
		w.t.Fatalf("ffmpeg: %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	q := url.Values{"title": {title}, "artist": {"Ana"}, "license": {"CC0-1.0"}}
	code, doc := w.send("POST", "/api/upload?"+q.Encode(), string(data))
	if code != 200 {
		w.t.Fatalf("upload: %d %v", code, doc)
	}
	return doc["track_id"].(string)
}

func (w *world) titles() []string {
	_, doc := w.send("GET", "/api/tracks", "")
	var out []string
	for _, t := range doc["tracks"].([]any) {
		out = append(out, t.(map[string]any)["title"].(string))
	}
	return out
}

func TestUploadsAndWithdrawsWithTheCertificateOfEachOne(t *testing.T) {
	w := setup(t, identity.Uploader, identity.Curator)
	id := w.upload("Uno")
	if got := w.titles(); len(got) != 1 || got[0] != "Uno" {
		t.Fatalf("tracks %v", got)
	}
	if code, doc := w.send("POST", "/api/withdraw", `{"track_id":"`+id+`","reason":"test"}`); code != 200 {
		t.Fatalf("withdraw: %d %v", code, doc)
	}
	if got := w.titles(); len(got) != 0 {
		t.Fatalf("still listed: %v", got)
	}
}

func TestWithoutTheCertificateNothingIsWritten(t *testing.T) {
	w := setup(t)
	_, allowed := w.send("GET", "/api/allowed", "")
	if allowed["upload"] != false || allowed["withdraw"] != false {
		t.Errorf("allowed %v", allowed)
	}
	for path, body := range map[string]string{"/api/upload?title=a&artist=b&license=CC0-1.0": "x", "/api/withdraw": `{}`} {
		if code, doc := w.send("POST", path, body); code != 403 || doc["error"] != "Forbidden" {
			t.Errorf("%s: %d %v", path, code, doc)
		}
	}
	if n := w.stores.Objects(); n != 0 {
		t.Errorf("%d objects written", n)
	}
}

func TestAnUploadOverTheLimitIsInvalid(t *testing.T) {
	w := setup(t, identity.Uploader)
	code, doc := w.send("POST", "/api/upload?title=a&artist=b&license=CC0-1.0", strings.Repeat("x", 1<<20+1))
	if code != 400 || doc["error"] != "Invalid" {
		t.Errorf("%d %v", code, doc)
	}
}

// Two orders at once, as with a double click while a store does not answer:
// one session is left, and stop ends it.
func TestOrdersToPlayAtOnceLeaveOneSession(t *testing.T) {
	w := setup(t, identity.Uploader)
	body := `{"track_id":"` + w.upload("Uno") + `"}`
	for _, s := range w.stores.Members.Stores {
		w.stores.Delay(s.Name, 50*time.Millisecond)
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if code, doc := w.send("POST", "/api/play", body); code != 200 {
				t.Errorf("play: %d %v", code, doc)
			}
		})
	}
	wg.Wait()
	if code, _ := w.send("POST", "/api/stop", ""); code != 200 {
		t.Errorf("stop: %d", code)
	}
	time.Sleep(time.Second) // a session left behind would sound by now
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.opened > w.closed {
		t.Errorf("%d sessions sounded and %d ended", w.opened, w.closed)
	}
}

func TestStopAlsoStopsWhatIsBeingOpened(t *testing.T) {
	w := setup(t, identity.Uploader)
	body := `{"track_id":"` + w.upload("Uno") + `"}`
	for _, s := range w.stores.Members.Stores {
		w.stores.Delay(s.Name, 150*time.Millisecond)
	}
	opened := make(chan map[string]any)
	go func() {
		_, doc := w.send("POST", "/api/play", body)
		opened <- doc
	}()
	time.Sleep(100 * time.Millisecond) // in the middle of opening
	if code, doc := w.send("POST", "/api/stop", ""); code != 200 {
		t.Errorf("stop: %d %v", code, doc)
	}
	if doc := <-opened; doc["superseded"] != true {
		t.Errorf("play answered %v", doc)
	}
	if _, doc := w.send("GET", "/api/playback", ""); doc["session"] != nil {
		t.Errorf("a session is left: %v", doc["session"])
	}
}
