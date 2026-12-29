package media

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

func TestEverySegmentOfAGoodUploadDecodes(t *testing.T) {
	// Lengths around the end of a segment and of an Opus packet.
	for _, seconds := range []string{"0.001", "0.05", "1.9935", "2", "2.001", "4.0136", "4.02", "5.5"} {
		t.Run(seconds, func(t *testing.T) {
			t.Parallel()
			if _, err := tools.Encode(t.Context(), sine(t, "tone.wav", seconds), settings); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestADamagedSegmentIsInvalid(t *testing.T) {
	good, err := tools.Encode(t.Context(), sine(t, "tone.wav", "11"), settings)
	if err != nil {
		t.Fatal(err)
	}
	last := len(good.Segments) - 1
	data := good.Segments[1].Data
	junk := bytes.Repeat([]byte("not audio "), len(data)/10)
	for name, bad := range map[string][]byte{
		"truncated": data[:len(data)/2],
		"garbled":   slices.Concat(data[:len(data)/2], junk[:len(data)-len(data)/2]),
		"junk":      junk, // ffmpeg skips this one and the next without an error
		"empty":     nil,
	} {
		for _, i := range []int{0, 2, last - 1} {
			e := Encoded{Init: good.Init, Segments: slices.Clone(good.Segments)}
			e.Segments[i].Data = bad
			// However many CPUs share the segments out, the whole track in one
			// block has to give the same answer.
			for how, err := range map[string]error{
				"blocks":    tools.checkSegments(t.Context(), e),
				"one block": tools.checkBlock(t.Context(), e, 0, last+1),
			} {
				if dtnerr.ClassOf(err) != dtnerr.ClassInvalid || !strings.Contains(err.Error(), fmt.Sprintf("segment %d ", i)) {
					t.Errorf("%s, segment %d, %s: %v", name, i, how, err)
				}
			}
		}
	}
}

func TestASegmentOutOfPlaceIsInvalid(t *testing.T) {
	e, err := tools.Encode(t.Context(), sine(t, "tone.wav", "11"), settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := tools.checkBlock(t.Context(), e, 0, len(e.Segments)); err != nil {
		t.Fatal(err)
	}
	e.Segments[4].Data = e.Segments[2].Data // decodes on its own, not here
	err = tools.checkBlock(t.Context(), e, 0, len(e.Segments))
	wantClass(t, err, dtnerr.ClassInvalid)
	if err != nil && !strings.Contains(err.Error(), "do not decode together") {
		t.Error(err)
	}
}

func TestEncodeRejectsABadSegmentFromFFmpeg(t *testing.T) {
	path := sine(t, "tone.wav", "6")
	// An ffmpeg that succeeds but leaves its second segment cut in half.
	script := filepath.Join(t.TempDir(), "ffmpeg")
	body := `#!/bin/sh
ffmpeg "$@" || exit
if [ -f seg00001.m4s ]; then
	head -c 10000 seg00001.m4s >cut && mv cut seg00001.m4s
fi
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Tools{script, "ffprobe"}.Encode(t.Context(), path, settings)
	wantClass(t, err, dtnerr.ClassInvalid)
	if err != nil && !strings.Contains(err.Error(), "segment 1 ") {
		t.Errorf("does not say which segment: %v", err)
	}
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
