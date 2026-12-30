//go:build portaudio

package playback

import (
	"encoding/binary"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/gordonklaus/portaudio"
)

// HasSpeakers says whether this build can sound: only with -tags portaudio,
// which needs cgo and PortAudio. Every other build is headless.
const HasSpeakers = true

// speakersLatency is the audio queued in the card ahead of what sounds. A
// goroutine writes 20 ms at a time and blocks while the queue is full, so the
// card's clock still sets the pace; the queue absorbs the pauses of the Go
// runtime, which made a callback from the card's own thread arrive late.
const speakersLatency = 200 * time.Millisecond

// Speakers is the default sound card, through PortAudio.
type Speakers struct {
	log    *slog.Logger
	mu     sync.Mutex
	stream *portaudio.Stream
	closed bool
	stop   chan struct{}
	done   chan struct{}
}

func NewSpeakers(log *slog.Logger) (Output, error) { return &Speakers{log: log}, nil }

// trouble counts what the card complains about. The session cannot see it: a
// gap of the card's own making is heard but is not a stall. The first of each
// kind is logged when it happens and the total at the end, so a card that
// always complains does not fill the log.
type trouble struct {
	log          *slog.Logger
	gaps, errors int
}

// note reports whether the block was lost, because of an error that is not a
// late write.
func (t *trouble) note(err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, portaudio.OutputUnderflowed):
		if t.gaps++; t.gaps == 1 {
			t.log.Warn("sound card gap", "detail", "audible, but not a stall")
		}
		return false
	default:
		if t.errors++; t.errors == 1 {
			t.log.Error("sound card error", "error", err.Error())
		}
		return true
	}
}

func (t *trouble) end() {
	if t.gaps+t.errors > 0 {
		t.log.Warn("sound card summary", "gaps", t.gaps, "errors", t.errors)
	}
}

func (s *Speakers) Start(pull func([]byte)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Start runs in its own goroutine: the session may have ended before.
	if s.closed {
		return nil
	}
	if err := portaudio.Initialize(); err != nil {
		return err
	}
	samples := make([]int16, blockFrames*Channels)
	stream, err := s.open(samples)
	if err != nil {
		portaudio.Terminate()
		return err
	}
	s.stream, s.stop, s.done = stream, make(chan struct{}), make(chan struct{})
	go s.run(stream, pull, samples)
	return nil
}

func (s *Speakers) open(samples []int16) (*portaudio.Stream, error) {
	dev, err := portaudio.DefaultOutputDevice()
	if err != nil {
		return nil, err
	}
	p := portaudio.HighLatencyParameters(nil, dev)
	p.Output.Channels, p.SampleRate, p.FramesPerBuffer = Channels, SampleRate, blockFrames
	p.Output.Latency = max(p.Output.Latency, speakersLatency)
	stream, err := portaudio.OpenStream(p, &samples)
	if err != nil {
		return nil, err
	}
	if err := stream.Start(); err != nil {
		stream.Close()
		return nil, err
	}
	return stream, nil
}

// run asks the session for 20 ms and writes them until Close.
func (s *Speakers) run(stream *portaudio.Stream, pull func([]byte), samples []int16) {
	defer close(s.done)
	card := trouble{log: s.log}
	defer card.end()
	block := make([]byte, len(samples)*2)
	for {
		select {
		case <-s.stop:
			return
		default:
		}
		pull(block)
		for i := range samples {
			samples[i] = int16(binary.LittleEndian.Uint16(block[2*i:]))
		}
		// A late write sounds as a gap but is not an error. Any other error
		// keeps the pace of the card, without sound, so the session still ends.
		if card.note(stream.Write()) {
			time.Sleep(time.Duration(blockFrames) * time.Second / SampleRate)
		}
	}
}

func (s *Speakers) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.stream == nil {
		return nil
	}
	close(s.stop)
	<-s.done
	s.stream.Stop() // after what is queued has sounded
	s.stream.Close()
	s.stream = nil
	return portaudio.Terminate()
}
