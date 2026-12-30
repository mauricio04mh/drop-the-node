// Package playback plays a track while stores fail (contract § 3.3).
//
// Audio goes through four stages:
//
//	fetch ──▶ feed ──▶ decode ──▶ output
//	(stores)  (in order)  (ffmpeg)   (clock)
//
// Fetch reads segments in parallel, as many as cover the buffer ahead of the
// playback position; that window is also the backpressure. A segment that no
// replica serves is retried with exponential backoff and jitter until GiveUp
// passes; one that no store has ends the session at once. Feed writes the
// initial segment and then every segment, strictly in order, to ffmpeg: a
// segment is never skipped. A stall is the moment the output asks for samples
// and there are none; playback resumes by itself when audio arrives.
package playback

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/cluster"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
)

// Source reads objects; *cluster.Cluster is the real one.
type Source interface {
	GetTraced(ctx context.Context, opID, id string) ([]byte, cluster.ReadTrace, error)
}

// Config are the times of a session.
type Config struct {
	Buffer      time.Duration // audio requested ahead of the position
	Preroll     time.Duration // audio decoded before it starts to sound
	GiveUp      time.Duration // without getting a segment
	ReadAttempt time.Duration // one attempt to read a segment
	RetryFirst  time.Duration
	RetryMax    time.Duration
	Resume      time.Duration // audio needed to leave a stall
	FFmpeg      string
}

// Options is everything a session needs besides its configuration.
type Options struct {
	Source            Source
	TrackID           string
	Manifest          objects.Manifest
	OpID              string
	WithdrawalChecked bool
	Output            Output
	Log               *slog.Logger
	Started           time.Time     // when the operation began; zero means Start
	OnEnd             func(Summary) // may be nil; runs before Wait returns
}

// Session is one playback of one track. Create it with New, Subscribe, then
// Start and Wait. It is safe for concurrent use.
type Session struct {
	cfg    Config
	o      Options
	starts []time.Duration // where each segment begins; one more for the end

	ctx    context.Context // ends with the session
	cancel context.CancelFunc

	mu   sync.Mutex
	cond *sync.Cond // broadcast on every change somebody may wait for

	fetched        map[int][]byte
	requested      int // segments asked for
	fed            int // segments given to the decoder
	delivered      []string
	digest         hash.Hash
	pcm            bytes.Buffer
	decoderDone    bool
	playedFrames   int64
	playing        bool
	paused         bool
	stalledSince   time.Time     // zero if not stalled, or stalled but paused
	stallCarry     time.Duration // of a stall a pause interrupted
	inStall        bool
	outcome        string
	failure        *dtnerr.Error
	timeToStart    *float64
	stalls         int
	stallTime      time.Duration
	switches       int
	byStore        map[string]int
	started        bool
	decoderCommand *exec.Cmd

	queue       []Event // not yet delivered
	events      []Event
	subscribers []func(Event)
	closed      bool          // no more events will come
	dispatched  chan struct{} // every event reached the subscribers
	done        chan struct{}
}

// New prepares a session; nothing happens until Start.
func New(cfg Config, o Options) *Session {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	s := &Session{
		cfg: cfg, o: o,
		starts:  []time.Duration{0},
		fetched: map[int][]byte{}, byStore: map[string]int{}, digest: sha256.New(),
		dispatched: make(chan struct{}), done: make(chan struct{}),
	}
	for _, seg := range o.Manifest.Segments {
		s.starts = append(s.starts, s.starts[len(s.starts)-1]+time.Duration(seg.DurationMS)*time.Millisecond)
	}
	s.cond = sync.NewCond(&s.mu)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// OpID identifies the operation.
func (s *Session) OpID() string { return s.o.OpID }

// Manifest is the track being played.
func (s *Session) Manifest() objects.Manifest { return s.o.Manifest }

// Subscribe has f called with every later event, in order, from one
// goroutine, so a slow subscriber never delays the audio.
func (s *Session) Subscribe(f func(Event)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subscribers = append(s.subscribers, f)
}

// Events returns those that happened so far.
func (s *Session) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// Start begins fetching; the sound starts after the preroll. A session starts
// once.
func (s *Session) Start() {
	s.mu.Lock()
	if s.started || s.outcome != "" {
		s.mu.Unlock()
		return
	}
	s.started = true
	if s.o.Started.IsZero() {
		s.o.Started = time.Now()
	}
	s.mu.Unlock()
	go s.dispatch()

	cmd := exec.CommandContext(s.ctx, s.cfg.FFmpeg, "-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "mp4", "-i", "pipe:0", "-f", "s16le", "-ac", strconv.Itoa(Channels), "-ar", strconv.Itoa(SampleRate), "pipe:1")
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	var stdout io.ReadCloser
	if err == nil {
		stdout, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		s.fail(dtnerr.Unavailable("the decoder did not start: %v", err))
		return
	}
	s.mu.Lock()
	s.decoderCommand = cmd
	s.mu.Unlock()
	s.o.Log.Info("play start", "op_id", s.o.OpID, "track", s.o.TrackID,
		"segments", len(s.o.Manifest.Segments), "withdrawal_checked", s.o.WithdrawalChecked)
	go s.fetch()
	go s.feed(stdin)
	go s.decode(cmd, stdout)
}

// Stop ends the session at once, as stopped unless it had ended already.
func (s *Session) Stop() { s.end("stopped", nil) }

// Pause freezes the position: the output gets silence, fetching goes on up to
// the usual buffer and paused time is not stall time. It reports whether there
// was something to pause.
func (s *Session) Pause() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcome != "" || s.paused {
		return false
	}
	s.paused = true
	if s.inStall {
		s.stallCarry = time.Since(s.stalledSince)
	}
	s.emit("paused", s.current(), map[string]any{"position": millis(s.position().Seconds())})
	return true
}

// Resume continues after Pause; a suspended stall goes on as the same one.
func (s *Session) Resume() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcome != "" || !s.paused {
		return false
	}
	s.paused = false
	if s.inStall {
		s.stalledSince = time.Now().Add(-s.stallCarry)
	}
	s.emit("resumed", s.current(), map[string]any{"position": millis(s.position().Seconds())})
	return true
}

// Wait blocks until the session has ended and every event was delivered.
func (s *Session) Wait() Summary {
	<-s.done
	return s.Summary()
}

// Done is closed when Wait would not block.
func (s *Session) Done() <-chan struct{} { return s.done }

// Summary of what has happened so far.
func (s *Session) Summary() Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	outcome := s.outcome
	if outcome == "" {
		outcome = "playing"
	}
	out := Summary{
		TrackID: s.o.TrackID, OpID: s.o.OpID, Outcome: outcome, WithdrawalChecked: s.o.WithdrawalChecked,
		TimeToStart: s.timeToStart, Stalls: s.stalls, StallSeconds: millis(s.stalled().Seconds()),
		SourceSwitches: s.switches, SegmentsByStore: maps.Clone(s.byStore),
		SegmentsDelivered: len(s.delivered), SegmentsTotal: len(s.o.Manifest.Segments),
	}
	if s.failure != nil {
		out.Error, out.Message = string(s.failure.Class), s.failure.Message
	}
	return out
}

// Status is where playback is now.
type Status struct {
	State    string // buffering, playing, stalled, paused or how it ended
	Position time.Duration
	Buffered time.Duration // audio received, contiguous from the position
}

func (s *Session) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := "buffering"
	switch {
	case s.outcome != "":
		state = s.outcome
	case s.paused:
		state = "paused"
	case s.inStall:
		state = "stalled"
	case s.playing:
		state = "playing"
	}
	next := s.fed
	for s.fetched[next] != nil {
		next++
	}
	return Status{state, s.position(), max(0, s.starts[next]-s.position())}
}

// Digest is the SHA-256 of every byte given to the decoder: the initial
// segment, then the segments in order.
func (s *Session) Digest() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return hex.EncodeToString(s.digest.Sum(nil))
}

// ---------------------------------------------------------------------------
// The methods below marked "locked" need s.mu.

func (s *Session) position() time.Duration { // locked
	return time.Duration(s.playedFrames) * time.Second / SampleRate
}

func (s *Session) current() int { // locked
	i, found := slices.BinarySearch(s.starts, s.position())
	if !found {
		i--
	}
	return min(max(i, 0), len(s.o.Manifest.Segments)-1)
}

func (s *Session) stalled() time.Duration { // locked
	total := s.stallTime
	if s.inStall {
		if s.paused {
			total += s.stallCarry
		} else {
			total += time.Since(s.stalledSince)
		}
	}
	return total
}

// emit only appends, so it is safe inside the output's callback. locked
func (s *Session) emit(kind string, segment int, data map[string]any) {
	e := Event{Kind: kind, T: time.Since(s.o.Started).Seconds(), Segment: segment, OpID: s.o.OpID, Data: data}
	s.events = append(s.events, e)
	s.queue = append(s.queue, e)
	s.cond.Broadcast()
}

func (s *Session) dispatch() {
	defer close(s.dispatched)
	for {
		s.mu.Lock()
		for len(s.queue) == 0 && !s.closed {
			s.cond.Wait()
		}
		if len(s.queue) == 0 {
			s.mu.Unlock()
			return
		}
		e := s.queue[0]
		s.queue = s.queue[1:]
		subscribers := slices.Clone(s.subscribers)
		s.mu.Unlock()
		s.o.Log.Info("play event", "op_id", e.OpID, "kind", e.Kind, "segment", e.Segment, "data", e.Data)
		for _, f := range subscribers {
			f(e)
		}
	}
}

// ---------------------------------------------------------------------------
// Fetch

func (s *Session) fetch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.outcome == "" && s.requested < len(s.o.Manifest.Segments) {
		// Every segment that starts inside the window.
		if s.starts[s.requested] < s.position()+s.cfg.Buffer {
			go s.readSegment(s.requested)
			s.requested++
			continue
		}
		s.cond.Wait()
	}
}

func (s *Session) readSegment(i int) {
	asked := time.Now()
	data, trace, ok := s.read(s.o.Manifest.Segments[i].ID, fmt.Sprintf("segment %d", i), i)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcome != "" {
		return
	}
	s.byStore[trace.Store]++
	s.fetched[i] = data
	s.emit("segment_received", i, map[string]any{
		"store": trace.Store, "wait_ms": float64(time.Since(asked).Microseconds()/100) / 10,
	})
}

// read gets one object, retrying until GiveUp. If it cannot, it ends the
// session and returns false.
func (s *Session) read(id, what string, segment int) ([]byte, cluster.ReadTrace, bool) {
	giveUp := time.Now().Add(s.cfg.GiveUp)
	for attempt := 0; s.ctx.Err() == nil; attempt++ {
		deadline := time.Now().Add(s.cfg.ReadAttempt)
		if giveUp.Before(deadline) {
			deadline = giveUp
		}
		ctx, cancel := context.WithDeadline(s.ctx, deadline)
		data, trace, err := s.o.Source.GetTraced(ctx, s.o.OpID, id)
		cancel()
		switch {
		case err == nil:
			if trace.Reason != "" {
				s.mu.Lock()
				if s.outcome == "" {
					s.switches++
					s.emit("source_switch", segment, map[string]any{
						"preferred": trace.Preferred, "store": trace.Store, "reason": trace.Reason,
					})
				}
				s.mu.Unlock()
			}
			return data, trace, true
		case s.ctx.Err() != nil:
		case dtnerr.ClassOf(err) == dtnerr.ClassNotFound:
			// No store has it: waiting cannot bring it back.
			s.fail(dtnerr.NotFound("%s (%s) is lost: no store has it", what, id))
			return nil, trace, false
		case dtnerr.ClassOf(err) != dtnerr.ClassUnavailable:
			s.fail(dtnerr.Unavailable("reading %s failed: %v", what, err))
			return nil, trace, false
		case !time.Now().Before(giveUp):
			s.fail(dtnerr.Unavailable("no replica of %s answered for %v: %v", what, s.cfg.GiveUp, err))
			return nil, trace, false
		default:
			pause := s.cfg.RetryMax
			if attempt < 20 {
				pause = min(pause, s.cfg.RetryFirst<<attempt)
			}
			pause = min(time.Duration(float64(pause)*(0.5+rand.Float64()/2)), time.Until(giveUp))
			select {
			case <-s.ctx.Done():
			case <-time.After(pause):
			}
		}
	}
	return nil, cluster.ReadTrace{}, false
}

// ---------------------------------------------------------------------------
// Feed and decode

func (s *Session) feed(stdin io.WriteCloser) {
	defer stdin.Close()
	write := func(data []byte) bool {
		if _, err := stdin.Write(data); err != nil {
			s.fail(dtnerr.Unavailable("the decoder stopped unexpectedly: %v", err))
			return false
		}
		s.mu.Lock()
		s.digest.Write(data)
		s.mu.Unlock()
		return true
	}
	init, _, ok := s.read(s.o.Manifest.Init, "the initial segment", -1)
	if !ok || !write(init) {
		return
	}
	for i, seg := range s.o.Manifest.Segments {
		s.mu.Lock()
		for s.outcome == "" && s.fetched[i] == nil {
			s.cond.Wait()
		}
		data, over := s.fetched[i], s.outcome != ""
		s.mu.Unlock()
		if over || !write(data) {
			return
		}
		s.mu.Lock()
		delete(s.fetched, i)
		s.delivered = append(s.delivered, seg.ID)
		s.fed = i + 1
		s.cond.Broadcast()
		s.mu.Unlock()
	}
}

func (s *Session) decode(cmd *exec.Cmd, stdout io.Reader) {
	chunk := make([]byte, 64<<10)
	for {
		n, err := stdout.Read(chunk)
		if n > 0 {
			s.mu.Lock()
			s.pcm.Write(chunk[:n])
			if !s.playing && s.pcm.Len() >= int(s.cfg.Preroll.Seconds()*SampleRate)*frameBytes {
				s.beginOutput()
			}
			s.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	err := cmd.Wait()
	s.mu.Lock()
	s.decoderDone = true
	complete := s.fed == len(s.o.Manifest.Segments)
	if err == nil && complete && !s.playing && s.outcome == "" {
		s.beginOutput() // a track shorter than the preroll
	}
	s.mu.Unlock()
	if err != nil || !complete {
		s.fail(dtnerr.Unavailable("the decoder ended early: %v", err))
	}
}

// ---------------------------------------------------------------------------
// Output

func (s *Session) beginOutput() { // locked
	s.playing = true
	t := millis(time.Since(s.o.Started).Seconds())
	s.timeToStart = &t
	s.emit("started", 0, map[string]any{"time_to_start": t, "withdrawal_checked": s.o.WithdrawalChecked})
	go func() {
		// Outside the lock: opening a sound card may take a while.
		if err := s.o.Output.Start(s.pull); err != nil {
			s.fail(dtnerr.Unavailable("the audio output did not start: %v", err))
			return
		}
		if s.ctx.Err() != nil {
			s.o.Output.Close() // the session ended while it was opening
		}
	}()
}

// pull fills the buffer of the output with the next samples, or silence.
func (s *Session) pull(out []byte) {
	clear(out)
	s.mu.Lock()
	finished := false
	defer func() {
		s.mu.Unlock()
		if finished {
			s.finish()
		}
	}()
	if s.outcome != "" || s.paused {
		return // paused: the position stays, and nothing is a stall
	}
	// Nothing more will ever come from the decoder.
	last := s.decoderDone && s.fed == len(s.o.Manifest.Segments)
	if s.inStall {
		resume := int(s.cfg.Resume.Seconds()*SampleRate) * frameBytes
		if s.pcm.Len() < resume && !last {
			return
		}
		lasted := time.Since(s.stalledSince)
		s.stallTime += lasted
		s.inStall = false
		s.emit("stall_end", s.current(), map[string]any{"duration": millis(lasted.Seconds())})
	}
	n, _ := s.pcm.Read(out)
	s.playedFrames += int64(n / frameBytes)
	s.cond.Broadcast() // the window moved
	switch {
	case n == len(out):
	case last:
		finished = true
	default:
		s.inStall, s.stalledSince = true, time.Now()
		s.stalls++
		s.emit("stall_start", s.current(), map[string]any{})
	}
}

// ---------------------------------------------------------------------------
// Ending

func (s *Session) finish() {
	s.mu.Lock()
	complete := len(s.delivered) == len(s.o.Manifest.Segments)
	for i := 0; complete && i < len(s.delivered); i++ {
		complete = s.delivered[i] == s.o.Manifest.Segments[i].ID
	}
	s.mu.Unlock()
	if !complete {
		s.fail(dtnerr.Unavailable("delivered segments do not match the manifest"))
		return
	}
	s.end("finished", nil)
}

func (s *Session) fail(e *dtnerr.Error) { s.end("failed", e.WithOp(s.o.OpID)) }

// end records how the session ended, once, and frees everything.
func (s *Session) end(outcome string, failure *dtnerr.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcome != "" {
		return
	}
	s.stallTime = s.stalled()
	s.inStall = false
	s.outcome, s.failure = outcome, failure
	segment, data := s.current(), map[string]any{}
	if outcome == "finished" {
		segment = -1
	}
	if failure != nil {
		data["error"], data["message"] = string(failure.Class), failure.Message
	}
	if s.o.Started.IsZero() {
		s.o.Started = time.Now()
	}
	s.emit(outcome, segment, data)
	s.cancel() // reads, retries and the decoder
	go s.release()
}

func (s *Session) release() {
	s.o.Output.Close()
	s.mu.Lock()
	s.closed = true
	started := s.started
	s.cond.Broadcast()
	s.mu.Unlock()
	if started {
		<-s.dispatched
	}
	summary := s.Summary()
	s.o.Log.Info("play end", "op_id", s.o.OpID, "summary", summary)
	if s.o.OnEnd != nil {
		s.o.OnEnd(summary)
	}
	close(s.done)
}
