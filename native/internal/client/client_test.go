package client

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/cluster"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/media"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcluster"
)

type world struct {
	*Client
	stores  *testcluster.Cluster
	history *bytes.Buffer
}

func setup(t *testing.T, env map[string]string) world {
	t.Helper()
	stores := testcluster.New(t)
	cfg := stores.Config(env)
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	c, _, err := cluster.Connect(t.Context(), cfg, stores.Members, "connect", log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	history := &bytes.Buffer{}
	w := world{New(c, cfg, log, NewHistory(history)), stores, history}
	w.encode = fakeEncoder
	return w
}

// fakeEncoder is a deterministic stand-in for ffmpeg: the file, plus silence twice.
func fakeEncoder(_ context.Context, path string) (media.Encoded, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return media.Encoded{}, err
	}
	silence := media.Segment{Data: []byte("silence"), DurationMS: 2000}
	return media.Encoded{Init: []byte("init"), Segments: []media.Segment{
		silence, {Data: append([]byte("seg:"), data...), DurationMS: 1500}, silence}}, nil
}

func file(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "song.wav")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func meta(title string) objects.Metadata {
	return objects.Metadata{Title: title, Artist: "Ana", License: "CC0-1.0"}
}

func (w world) mustUpload(t *testing.T, path, title string) string {
	t.Helper()
	id, err := w.Upload(t.Context(), path, meta(title))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (w world) visible(t *testing.T) []string {
	t.Helper()
	r, err := w.List(t.Context())
	if err != nil || !r.Complete {
		t.Fatalf("%+v, %v", r, err)
	}
	var out []string
	for _, x := range r.Tracks {
		out = append(out, x.TrackID)
	}
	return out
}

func wantClass(t *testing.T, err error, class dtnerr.Class) {
	t.Helper()
	e, ok := err.(*dtnerr.Error)
	if !ok || e.Class != class || e.OpID == "" {
		t.Fatalf("got %v, want %s with an op_id", err, class)
	}
}

func TestAnUploadedTrackIsConfirmedAndFound(t *testing.T) {
	t.Parallel()
	w := setup(t, nil)
	path := file(t, "sound")
	id := w.mustUpload(t, path, "  Canción ")
	r, err := w.Search(t.Context(), "cancion ANA")
	want := Track{id, "Canción", "Ana", 5.5, "CC0-1.0"}
	if err != nil || !slices.Equal(r.Tracks, []Track{want}) || !r.Complete || len(r.Unreachable) != 0 {
		t.Fatalf("%+v, %v", r, err)
	}
	// manifest, original, init, silence once and one more segment
	if got := w.stores.Objects(); got != 5*3 {
		t.Errorf("%d copies, want 5 objects with 3 each", got)
	}
	for _, x := range []string{id, ids.Of([]byte("sound")), ids.Of([]byte("silence"))} {
		if h := w.stores.Holders(x); len(h) != 3 {
			t.Errorf("%s has copies in %v", x, h)
		}
	}
	if again := w.mustUpload(t, path, "Canción"); again != id || w.stores.Objects() != 15 {
		t.Errorf("repeating gave %s and %d copies", again, w.stores.Objects())
	}
}

func TestInvalidUploadsWriteNothing(t *testing.T) {
	t.Parallel()
	w := setup(t, map[string]string{"DTN_MAX_UPLOAD_BYTES": "10"})
	path := file(t, "sound")
	for name, c := range map[string]struct {
		path string
		meta objects.Metadata
	}{
		"empty title":   {path, meta(" ")},
		"other license": {path, objects.Metadata{Title: "t", Artist: "a", License: "MIT"}},
		"no file":       {path + "x", meta("t")},
		"a folder":      {filepath.Dir(path), meta("t")},
		"too big":       {file(t, "more than ten bytes"), meta("t")},
	} {
		_, err := w.Upload(t.Context(), c.path, c.meta)
		if dtnerr.ClassOf(err) != dtnerr.ClassInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if w.stores.Objects() != 0 {
		t.Error("something was written")
	}
}

func TestWithdrawingARecordingEndsAllItsTracks(t *testing.T) {
	t.Parallel()
	w := setup(t, nil)
	path := file(t, "sound")
	a, b := w.mustUpload(t, path, "One"), w.mustUpload(t, path, "Two")
	other := w.mustUpload(t, file(t, "another"), "Three")
	if err := w.Withdraw(t.Context(), a, "no license", false); err != nil {
		t.Fatal(err)
	}
	if got := w.visible(t); !slices.Equal(got, []string{other}) {
		t.Errorf("visible: %v", got)
	}
	before := w.stores.Objects()
	_, err := w.Upload(t.Context(), path, meta("Four"))
	wantClass(t, err, dtnerr.ClassConflict)
	// Covered already, by another track and for another reason.
	for _, only := range []bool{false, true} {
		if err := w.Withdraw(t.Context(), b, "again", only); err != nil {
			t.Fatal(err)
		}
	}
	if w.stores.Objects() != before {
		t.Error("something was written")
	}
}

func TestWithdrawingOnlyATrackLeavesTheRecording(t *testing.T) {
	t.Parallel()
	w := setup(t, nil)
	path := file(t, "sound")
	wrong := w.mustUpload(t, path, "Tpyo")
	if err := w.Withdraw(t.Context(), wrong, "typo", true); err != nil {
		t.Fatal(err)
	}
	_, err := w.Upload(t.Context(), path, meta("Tpyo"))
	wantClass(t, err, dtnerr.ClassConflict)
	right := w.mustUpload(t, path, "Typo")
	if got := w.visible(t); !slices.Equal(got, []string{right}) {
		t.Errorf("visible: %v", got)
	}
	// The recording can still be withdrawn, through the track withdrawn first.
	if err := w.Withdraw(t.Context(), wrong, "no license", false); err != nil {
		t.Fatal(err)
	}
	if got := w.visible(t); len(got) != 0 {
		t.Errorf("visible: %v", got)
	}
}

func TestWithdrawErrors(t *testing.T) {
	t.Parallel()
	w := setup(t, nil)
	w.mustUpload(t, file(t, "sound"), "One")
	wantClass(t, w.Withdraw(t.Context(), "x", "r", false), dtnerr.ClassInvalid)
	wantClass(t, w.Withdraw(t.Context(), ids.Of(nil), strings.Repeat("r", 201), false), dtnerr.ClassInvalid)
	wantClass(t, w.Withdraw(t.Context(), ids.Of([]byte("none")), "r", false), dtnerr.ClassNotFound)
	// The id of an audio segment names no track.
	wantClass(t, w.Withdraw(t.Context(), ids.Of([]byte("silence")), "r", false), dtnerr.ClassNotFound)
}

// The table of contract § 4, for one crashed and one frozen store.
func TestEverythingWorksWithTwoStoresDown(t *testing.T) {
	t.Parallel()
	w := setup(t, nil)
	path := file(t, "sound")
	old := w.mustUpload(t, path, "Before")
	w.stores.Stop("store-1")
	w.stores.Freeze("store-4")
	id := w.mustUpload(t, file(t, "new"), "During")
	r, err := w.List(t.Context())
	if err != nil || !r.Complete || len(r.Tracks) != 2 || !slices.Equal(r.Unreachable, []string{"store-1", "store-4"}) {
		t.Fatalf("%+v, %v", r, err)
	}
	if err := w.Withdraw(t.Context(), old, "no license", false); err != nil {
		t.Fatal(err)
	}
	if got := w.visible(t); !slices.Equal(got, []string{id}) {
		t.Errorf("visible: %v", got)
	}
}

func TestWithThreeStoresDownNothingIsClaimed(t *testing.T) {
	t.Parallel()
	w := setup(t, map[string]string{"DTN_WITHDRAW_TIMEOUT_SECONDS": "2"})
	id := w.mustUpload(t, file(t, "sound"), "One")
	w.stores.Stop("store-1", "store-2", "store-3")
	before := w.stores.Objects()
	_, err := w.Upload(t.Context(), file(t, "new"), meta("Two"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	if w.stores.Objects() != before {
		t.Error("it wrote without knowing whether the track was withdrawn")
	}
	r, err := w.List(t.Context())
	if err != nil || r.Complete || len(r.Unreachable) != 3 {
		t.Errorf("%+v, %v", r, err)
	}
	wantClass(t, w.Withdraw(t.Context(), id, "r", false), dtnerr.ClassUnavailable)
}

func TestAnInterruptedUploadIsNeverVisibleAndCanBeRepeated(t *testing.T) {
	t.Parallel()
	w := setup(t, nil)
	path := file(t, "sound")
	for i := range 5 {
		w.stores.Delay([]string{"store-1", "store-2", "store-3", "store-4", "store-5"}[i], 100*time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond) // after the tombstones, before the manifest
	defer cancel()
	_, err := w.Upload(ctx, path, meta("One"))
	wantClass(t, err, dtnerr.ClassUnavailable)
	if got := w.visible(t); len(got) != 0 {
		t.Fatalf("visible: %v", got)
	}
	id := w.mustUpload(t, path, "One")
	if got := w.visible(t); !slices.Equal(got, []string{id}) {
		t.Errorf("visible: %v", got)
	}
}

func TestTheHistoryHasEveryInvocationAndItsOutcome(t *testing.T) {
	t.Parallel()
	w := setup(t, nil)
	id := w.mustUpload(t, file(t, "sound"), "One")
	w.visible(t)
	w.Withdraw(t.Context(), ids.Of([]byte("none")), "r", false)
	var got []record
	for line := range strings.Lines(w.history.String()) {
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 6 {
		t.Fatalf("%d records", len(got))
	}
	for i := 0; i < 6; i += 2 {
		if got[i].Event != "invoke" || got[i+1].Event != "complete" || got[i].OpID != got[i+1].OpID || got[i].Args == nil {
			t.Errorf("%+v then %+v", got[i], got[i+1])
		}
	}
	if got[1].Result.(map[string]any)["track_id"] != id || got[5].Error != "NotFound" {
		t.Errorf("outcomes %+v and %+v", got[1], got[5])
	}
}
