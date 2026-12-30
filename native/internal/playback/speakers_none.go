//go:build !portaudio

package playback

import (
	"errors"
	"log/slog"
)

// HasSpeakers says whether this build can sound: only with -tags portaudio,
// which needs cgo and PortAudio. Every other build is headless.
const HasSpeakers = false

func NewSpeakers(*slog.Logger) (Output, error) {
	return nil, errors.New("this build has no audio output: build with -tags portaudio or use --headless")
}
