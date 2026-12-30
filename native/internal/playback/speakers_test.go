//go:build portaudio

package playback

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/gordonklaus/portaudio"
)

func TestTheCardsTroubleIsLoggedOnceAndCounted(t *testing.T) {
	var out bytes.Buffer
	card := trouble{log: slog.New(slog.NewTextHandler(&out, nil))}
	for range 3 {
		if card.note(portaudio.OutputUnderflowed) {
			t.Error("a late write lost the block")
		}
	}
	if !card.note(errors.New("unplugged")) || card.note(nil) {
		t.Error("only an error loses the block")
	}
	card.end()
	got := out.String()
	if strings.Count(got, "sound card gap") != 1 || strings.Count(got, "unplugged") != 1 || !strings.Contains(got, "gaps=3 errors=1") {
		t.Errorf("logged:\n%s", got)
	}
}

func TestACardWithoutTroubleLogsNothing(t *testing.T) {
	var out bytes.Buffer
	card := trouble{log: slog.New(slog.NewTextHandler(&out, nil))}
	card.note(nil)
	card.end()
	if out.Len() > 0 {
		t.Errorf("logged: %s", out.String())
	}
}
