//go:build portaudio

package playback

import (
	"encoding/binary"
	"errors"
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
	mu     sync.Mutex
	stream *portaudio.Stream
	closed bool
	stop   chan struct{}
	done   chan struct{}
}

func NewSpeakers() (Output, error) { return &Speakers{}, nil }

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
		if err := stream.Write(); err != nil && !errors.Is(err, portaudio.OutputUnderflowed) {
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
