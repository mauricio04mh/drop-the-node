package media

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
)

var (
	tools    = Tools{"ffmpeg", "ffprobe"}
	limits   = Limits{Duration: time.Minute, Bytes: 10 << 20}
	settings = Settings{SegmentSeconds: 2, Bitrate: "128k"}
)

// sine writes a tone lasting the given seconds.
func sine(t *testing.T, name, seconds string) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	path := filepath.Join(t.TempDir(), name)
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration="+seconds, "-y", path).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return path
}

func wantClass(t *testing.T, err error, class dtnerr.Class) {
	t.Helper()
	if dtnerr.ClassOf(err) != class {
		t.Errorf("got %v, want %s", err, class)
	}
}

func TestEncodingTwiceGivesTheSameSegments(t *testing.T) {
	path := sine(t, "tone.wav", "5")
	if d, err := tools.Check(t.Context(), path, limits); err != nil || d != 5*time.Second {
		t.Fatalf("%v, %v", d, err)
	}
	a, err := tools.Encode(t.Context(), path, settings)
	if err != nil {
		t.Fatal(err)
	}
	b, err := tools.Encode(t.Context(), path, settings)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Segments) != 3 || !bytes.Equal(a.Init, b.Init) {
		t.Fatalf("%d segments", len(a.Segments))
	}
	var total int64
	for i := range a.Segments {
		if !bytes.Equal(a.Segments[i].Data, b.Segments[i].Data) {
			t.Errorf("segment %d differs", i)
		}
		total += a.Segments[i].DurationMS
	}
	if total < 4950 || total > 5050 {
		t.Errorf("segments last %d ms together", total)
	}
}

func TestWhatIsNotAcceptableAudioIsInvalid(t *testing.T) {
	long := sine(t, "long.wav", "3")
	dir := t.TempDir()
	text, empty := filepath.Join(dir, "text.mp3"), filepath.Join(dir, "empty.mp3")
	os.WriteFile(text, []byte("this is not audio at all"), 0o600)
	os.WriteFile(empty, nil, 0o600)
	for name, c := range map[string]struct {
		path   string
		limits Limits
	}{
		"text":     {text, limits},
		"empty":    {empty, limits},
		"missing":  {filepath.Join(dir, "none"), limits},
		"too long": {long, Limits{2 * time.Second, 10 << 20}},
		"too big":  {long, Limits{time.Minute, 1000}},
	} {
		if _, err := tools.Check(t.Context(), c.path, c.limits); dtnerr.ClassOf(err) != dtnerr.ClassInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := tools.Encode(t.Context(), text, settings)
	wantClass(t, err, dtnerr.ClassInvalid)
}

func TestAMissingProgramOrADeadlineIsUnavailable(t *testing.T) {
	path := sine(t, "tone.wav", "2")
	none := Tools{"no-such-ffmpeg", "no-such-ffprobe"}
	_, err := none.Check(t.Context(), path, limits)
	wantClass(t, err, dtnerr.ClassUnavailable)
	_, err = none.Encode(t.Context(), path, settings)
	wantClass(t, err, dtnerr.ClassUnavailable)
	_, err = none.Version(t.Context())
	wantClass(t, err, dtnerr.ClassUnavailable)
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	_, err = tools.Encode(ctx, path, settings)
	wantClass(t, err, dtnerr.ClassUnavailable)
}

func TestThePlaylistGivesOrderAndMilliseconds(t *testing.T) {
	got := parsePlaylist("#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:2.000000,\nseg00000.m4s\r\n#EXTINF:1.0065,\nseg00001.m4s\n#EXT-X-ENDLIST\n")
	if want := []entry{{"seg00000.m4s", 2000}, {"seg00001.m4s", 1006}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
