package playback

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/cluster"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/media"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
)

// speed runs the output clock faster than real time, so 40 s of audio play in
// 5. Every time of the engine is relative to it except GiveUp and the retries.
const speed = 8

var tone = sync.OnceValues(func() (media.Encoded, error) {
	dir, err := os.MkdirTemp("", "dtn-tone-")
	if err != nil {
		return media.Encoded{}, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "tone.flac")
	// Longer than the 16 s buffer, so reads go on while it plays.
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=40", path).CombinedOutput(); err != nil {
		return media.Encoded{}, errors.New(string(out))
	}
	return media.Tools{FFmpeg: "ffmpeg"}.Encode(context.Background(), path, media.Settings{SegmentSeconds: 2, Bitrate: "128k"})
})

// source is a set of objects in memory whose reads a test can break.
type source struct {
	manifest objects.Manifest
	mu       sync.Mutex
	data     map[string][]byte
	broken   map[string]time.Time // Unavailable until then
	lost     map[string]bool
	switched map[string]string // reason reported
	delay    time.Duration
}

func newSource(t *testing.T, segments int) *source {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	enc, err := tone()
	if err != nil {
		t.Fatal(err)
	}
	s := &source{data: map[string][]byte{}, broken: map[string]time.Time{}, lost: map[string]bool{}, switched: map[string]string{}}
	s.manifest.Init = s.add(enc.Init)
	if segments == 0 {
		segments = len(enc.Segments)
	}
	for _, seg := range enc.Segments[:segments] {
		s.manifest.Segments = append(s.manifest.Segments, objects.Segment{ID: s.add(seg.Data), DurationMS: seg.DurationMS})
		s.manifest.DurationMS += seg.DurationMS
	}
	return s
}

func (s *source) add(b []byte) string {
	s.data[ids.Of(b)] = b
	return ids.Of(b)
}

func (s *source) segment(i int) string { return s.manifest.Segments[i].ID }

func (s *source) breakFor(i int, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken[s.segment(i)] = time.Now().Add(d)
}

func (s *source) GetTraced(ctx context.Context, _, id string) ([]byte, cluster.ReadTrace, error) {
	select {
	case <-ctx.Done():
		return nil, cluster.ReadTrace{}, dtnerr.Unavailable("deadline")
	case <-time.After(s.delay):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	trace := cluster.ReadTrace{Store: "store-1", Preferred: "store-1"}
	switch {
	case s.lost[id]:
		return nil, trace, dtnerr.NotFound("gone")
	case time.Now().Before(s.broken[id]):
		return nil, trace, dtnerr.Unavailable("nobody answers")
	}
	if reason := s.switched[id]; reason != "" {
		trace = cluster.ReadTrace{Store: "store-2", Preferred: "store-1", Reason: reason}
	}
	return s.data[id], trace, nil
}

func (s *source) digest() string {
	h := sha256.New()
	h.Write(s.data[s.manifest.Init])
	for _, seg := range s.manifest.Segments {
		h.Write(s.data[seg.ID])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func config() Config {
	return Config{
		Buffer: 16 * time.Second, Preroll: 4 * time.Second, GiveUp: 20 * time.Second, ReadAttempt: 5 * time.Second,
		RetryFirst: 20 * time.Millisecond, RetryMax: 200 * time.Millisecond, Resume: 500 * time.Millisecond, FFmpeg: "ffmpeg",
	}
}

func session(t *testing.T, s *source, cfg Config) *Session {
	t.Helper()
	p := New(cfg, Options{Source: s, TrackID: "track", Manifest: s.manifest, OpID: "op", WithdrawalChecked: true,
		Output: &Headless{Speed: speed}, Log: slog.New(slog.DiscardHandler)})
	t.Cleanup(p.Stop)
	return p
}

func wait(t *testing.T, p *Session) Summary {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(30 * time.Second):
		t.Fatalf("still %+v", p.Status())
	}
	return p.Wait()
}

// kinds of the events, without segment_received, which comes once per segment.
func kinds(p *Session) []string {
	var out []string
	for _, e := range p.Events() {
		if e.Kind != "segment_received" {
			out = append(out, e.Kind)
		}
	}
	return out
}

func TestPlaysToTheEndByteIdentical(t *testing.T) {
	t.Parallel()
	s := newSource(t, 0)
	p := session(t, s, config())
	var seen []Event
	p.Subscribe(func(e Event) { seen = append(seen, e) })
	p.Start()
	sum := wait(t, p)
	n := len(s.manifest.Segments)
	if sum.Outcome != "finished" || sum.Stalls != 0 || sum.SourceSwitches != 0 || sum.Error != "" ||
		sum.SegmentsDelivered != n || sum.SegmentsTotal != n || sum.SegmentsByStore["store-1"] != n {
		t.Fatalf("%+v", sum)
	}
	if p.Digest() != s.digest() {
		t.Error("the decoder did not get the stored bytes")
	}
	if got := kinds(p); !slices.Equal(got, []string{"started", "finished"}) {
		t.Errorf("events %v", got)
	}
	if len(seen) != len(p.Events()) || !slices.IsSortedFunc(seen, func(a, b Event) int { return int((a.T - b.T) * 1e6) }) {
		t.Errorf("the subscriber got %d events", len(seen))
	}
	if sum.TimeToStart == nil || *sum.TimeToStart > 5 {
		t.Errorf("time to start %v", sum.TimeToStart)
	}
	// 40 s of audio at 8 times the speed.
	if end := seen[len(seen)-1].T; end < 4.5 || end > 9 {
		t.Errorf("it lasted %v s: the clock is not paced", end)
	}
}

func TestAShortTrackPlaysWithoutReachingThePreroll(t *testing.T) {
	t.Parallel()
	s := newSource(t, 1)
	p := session(t, s, config())
	p.Start()
	if sum := wait(t, p); sum.Outcome != "finished" || p.Digest() != s.digest() {
		t.Fatalf("%+v", sum)
	}
}

func TestAnOutageShorterThanTheBufferDoesNotStall(t *testing.T) {
	t.Parallel()
	s := newSource(t, 0)
	s.breakFor(10, time.Second) // 8 s of audio; asked 16 s ahead
	p := session(t, s, config())
	p.Start()
	if sum := wait(t, p); sum.Outcome != "finished" || sum.Stalls != 0 || p.Digest() != s.digest() {
		t.Fatalf("%+v", sum)
	}
}

func TestALongerOutageStallsAndResumesWithoutSkipping(t *testing.T) {
	t.Parallel()
	s := newSource(t, 0)
	s.breakFor(4, 3*time.Second) // 8 s of audio in, reached after 1 s
	p := session(t, s, config())
	p.Start()
	sum := wait(t, p)
	if sum.Outcome != "finished" || sum.Stalls != 1 || sum.StallSeconds < 0.5 || sum.SegmentsDelivered != sum.SegmentsTotal {
		t.Fatalf("%+v", sum)
	}
	if got := kinds(p); !slices.Equal(got, []string{"started", "stall_start", "stall_end", "finished"}) {
		t.Errorf("events %v", got)
	}
	if p.Digest() != s.digest() {
		t.Error("a segment was skipped or repeated")
	}
}

// The end of a track that arrives late: the stall must end and the session
// with it, even if the last samples are fewer than what resuming asks for.
func TestAStallOnTheLastSegmentStillFinishes(t *testing.T) {
	t.Parallel()
	s := newSource(t, 4)
	s.breakFor(3, 3*time.Second) // reached after less than 1 s
	cfg := config()
	cfg.Resume = 10 * time.Second
	p := session(t, s, cfg)
	p.Start()
	if sum := wait(t, p); sum.Outcome != "finished" || sum.Stalls < 1 {
		t.Fatalf("%+v", sum)
	}
}

func TestAnOutageLongerThanGiveUpFails(t *testing.T) {
	t.Parallel()
	s := newSource(t, 0)
	s.breakFor(4, time.Hour)
	cfg := config()
	cfg.GiveUp = time.Second
	p := session(t, s, cfg)
	p.Start()
	sum := wait(t, p)
	if sum.Outcome != "failed" || sum.Error != "Unavailable" || !strings.Contains(sum.Message, "segment 4") || sum.SegmentsDelivered != 4 {
		t.Fatalf("%+v", sum)
	}
}

func TestALostSegmentFailsAtOnce(t *testing.T) {
	t.Parallel()
	s := newSource(t, 0)
	s.lost[s.segment(2)] = true
	p := session(t, s, config())
	started := time.Now()
	p.Start()
	sum := wait(t, p)
	if sum.Outcome != "failed" || sum.Error != "NotFound" || time.Since(started) > 5*time.Second {
		t.Fatalf("%+v", sum)
	}
}

func TestSourceSwitchesAreCountedBeforeTheirSegment(t *testing.T) {
	t.Parallel()
	s := newSource(t, 4)
	s.switched[s.segment(2)] = "hedged"
	p := session(t, s, config())
	p.Start()
	sum := wait(t, p)
	if sum.SourceSwitches != 1 || sum.SegmentsByStore["store-2"] != 1 {
		t.Fatalf("%+v", sum)
	}
	var about2 []string
	for _, e := range p.Events() {
		if e.Segment == 2 {
			about2 = append(about2, e.Kind)
			raw, err := json.Marshal(e)
			if err != nil || !strings.Contains(string(raw), `"segment":2`) || !strings.Contains(e.String(), "segment 2") {
				t.Errorf("%s, %v", raw, err)
			}
		}
	}
	if !slices.Equal(about2, []string{"source_switch", "segment_received"}) {
		t.Errorf("%v", about2)
	}
}

func TestPausedTimeIsNeitherPlayedNorStalled(t *testing.T) {
	t.Parallel()
	s := newSource(t, 0)
	s.breakFor(4, 3*time.Second)
	p := session(t, s, config())
	p.Start()
	for p.Status().State != "stalled" {
		time.Sleep(10 * time.Millisecond)
	}
	if !p.Pause() || p.Pause() {
		t.Fatal("pause")
	}
	at := p.Status().Position
	time.Sleep(3 * time.Second) // the segment arrives meanwhile
	if got := p.Status(); got.Position != at || got.State != "paused" || got.Buffered < 10*time.Second {
		t.Errorf("%+v, paused at %v", got, at)
	}
	if !p.Resume() || p.Resume() {
		t.Fatal("resume")
	}
	sum := wait(t, p)
	if sum.Outcome != "finished" || sum.Stalls != 1 || sum.StallSeconds > 2.5 {
		t.Errorf("%+v", sum)
	}
	if p.Pause() || p.Resume() {
		t.Error("pause after the end")
	}
}

func TestStopEndsAtOnceAndFreesTheDecoder(t *testing.T) {
	t.Parallel()
	s := newSource(t, 0)
	s.delay = 100 * time.Millisecond
	p := session(t, s, config())
	p.Start()
	time.Sleep(300 * time.Millisecond)
	p.Stop()
	sum := wait(t, p)
	if sum.Outcome != "stopped" || sum.Error != "" {
		t.Fatalf("%+v", sum)
	}
	n := len(p.Events())
	time.Sleep(300 * time.Millisecond)
	if len(p.Events()) != n {
		t.Error("events after the end")
	}
	for limit := time.Now().Add(2 * time.Second); p.decoderCommand.ProcessState == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("ffmpeg is still running")
		}
	}
}

func TestStopBeforeStart(t *testing.T) {
	t.Parallel()
	p := session(t, newSource(t, 1), config())
	p.Stop()
	p.Start()
	if sum := wait(t, p); sum.Outcome != "stopped" {
		t.Errorf("%+v", sum)
	}
}

type deaf struct{}

func (deaf) Start(func([]byte)) error { return errors.New("no sound card") }
func (deaf) Close() error             { return nil }

func TestAnOutputThatDoesNotStartFails(t *testing.T) {
	t.Parallel()
	s := newSource(t, 2)
	p := New(config(), Options{Source: s, Manifest: s.manifest, OpID: "op", Output: deaf{}})
	p.Start()
	if sum := wait(t, p); sum.Outcome != "failed" || sum.Error != "Unavailable" {
		t.Errorf("%+v", sum)
	}
}
