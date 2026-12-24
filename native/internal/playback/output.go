package playback

import (
	"sync"
	"time"
)

// The decoded audio: 16-bit stereo at 48 kHz.
const (
	SampleRate = 48_000
	Channels   = 2
	frameBytes = 2 * Channels
	// blockFrames is how much an output asks for at a time: 20 ms.
	blockFrames = 960
)

// Output is where the audio goes. Start must make it ask pull for samples at
// the real rate; pull fills the whole buffer and never blocks, so it can be
// called from a sound card's callback. Close stops the asking.
type Output interface {
	Start(pull func([]byte)) error
	Close() error
}

// Headless is the clock of a sound card without the sound: every 20 ms it asks
// for 20 ms of samples and discards them. Speed above 1 runs the clock faster,
// only to shorten tests.
type Headless struct {
	Speed float64

	once sync.Once
	stop chan struct{}
	done chan struct{}
	mu   sync.Mutex
}

func (h *Headless) channel() chan struct{} {
	h.once.Do(func() { h.stop = make(chan struct{}) })
	return h.stop
}

func (h *Headless) Start(pull func([]byte)) error {
	stop := h.channel()
	period := time.Duration(float64(blockFrames) / SampleRate / max(h.Speed, 1) * float64(time.Second))
	done := make(chan struct{})
	h.mu.Lock()
	h.done = done
	h.mu.Unlock()
	go func() {
		defer close(done)
		block := make([]byte, blockFrames*frameBytes)
		due := time.Now()
		for {
			select {
			case <-stop:
				return
			default:
			}
			pull(block)
			// An absolute schedule: a late wake-up does not slow the clock down.
			due = due.Add(period)
			select {
			case <-stop:
				return
			case <-time.After(time.Until(due)):
			}
		}
	}()
	return nil
}

func (h *Headless) Close() error {
	stop := h.channel()
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-stop:
	default:
		close(stop)
	}
	if h.done != nil {
		<-h.done
		h.done = nil
	}
	return nil
}
