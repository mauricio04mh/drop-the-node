package panel

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
)

func TestFaultsAreTheOrdersOfTheScript(t *testing.T) {
	w := setup(t)
	var ran []string
	w.panel.faults.run = func(_ context.Context, args ...string) error {
		ran = append(ran, strings.Join(args, " "))
		return nil
	}
	for _, c := range []struct{ order, store, want, marks string }{
		{"kill", "store-3", "kill store-3", "map[store-3:[off]]"},
		{"start", "store-3", "start store-3", "map[]"},
		{"freeze", "store-1", "freeze store-1", "map[store-1:[frozen]]"},
		{"crash", "store-1", "crash store-1", "map[]"},
		{"slow", "store-2", "netem store-2 delay 300ms", "map[store-2:[slow]]"},
		{"isolate", "store-5", "partition client,store-1,store-2,store-3,store-4 store-5", "map[store-2:[slow] store-5:[isolated]]"},
		{"isolate", "store-1", "partition client,store-2,store-3,store-4 store-1 store-5", "map[store-1:[isolated] store-2:[slow] store-5:[isolated]]"},
		{"kill", "store-5", "kill store-5", "map[store-1:[isolated] store-2:[slow] store-5:[isolated off]]"},
		{"heal", "", "heal", "map[store-5:[off]]"},
		{"lose-disk", "store-4", "lose-disk store-4", "map[store-5:[off]]"},
	} {
		code, doc := w.send("POST", "/api/fault", fmt.Sprintf(`{"order":%q,"store":%q}`, c.order, c.store))
		if code != 200 || ran[len(ran)-1] != c.want {
			t.Fatalf("%s %s: %d %v, ran %q", c.order, c.store, code, doc, ran)
		}
		active := w.panel.faults.view()
		for name, marks := range active {
			if len(marks) == 0 {
				delete(active, name)
			}
		}
		if got := fmt.Sprint(active); got != c.marks {
			t.Errorf("after %s %s: %s, want %s", c.order, c.store, got, c.marks)
		}
	}
}

func TestWrongFaultsRunNothing(t *testing.T) {
	w := setup(t)
	kill := `{"order":"kill","store":"store-1"}`
	if code, _ := w.send("POST", "/api/fault", kill); code != 403 {
		t.Errorf("without --faults: %d", code)
	}
	ran := 0
	w.panel.faults.run = func(context.Context, ...string) error { ran++; return errors.New("it did not work") }
	for body, want := range map[string]int{
		`{"order":"kill","store":"store-9"}`:         400,
		`{"order":"kill","store":"store-1; reboot"}`: 400,
		`{"order":"wipe","store":"store-1"}`:         400,
		`{"order":"corrupt","store":"store-1"}`:      404, // nothing is playing
	} {
		if code, doc := w.send("POST", "/api/fault", body); code != want {
			t.Errorf("%s: %d %v, want %d", body, code, doc, want)
		}
	}
	if ran != 0 {
		t.Errorf("%d orders ran", ran)
	}
	if code, _ := w.send("POST", "/api/fault", kill); code != 503 || len(w.panel.faults.view()["store-1"]) != 0 {
		t.Errorf("a fault that failed: %d, %v", code, w.panel.faults.view())
	}
}

func TestCorruptTakesTheNextSegmentThatPrefersTheStore(t *testing.T) {
	w := setup(t, identity.Uploader)
	id := w.upload("Uno")
	for _, s := range w.stores.Members.Stores {
		w.stores.Delay(s.Name, 200*time.Millisecond) // nothing has arrived yet
	}
	var ran []string
	w.panel.faults.run = func(_ context.Context, args ...string) error { ran = args; return nil }
	if code, doc := w.send("POST", "/api/play", `{"track_id":"`+id+`"}`); code != 200 {
		t.Fatalf("play: %d %v", code, doc)
	}
	_, doc := w.send("GET", "/api/playback", "")
	first := doc["session"].(map[string]any)["segments"].([]any)[0].(map[string]any)
	store := first["preferred"].(string)
	code, got := w.send("POST", "/api/fault", `{"order":"corrupt","store":"`+store+`"}`)
	if code != 200 || got["segment"] != 0.0 || !slices.Equal(ran[:2], []string{"corrupt", store}) || len(ran[2]) != 64 {
		t.Errorf("%d %v, ran %v", code, got, ran)
	}
}
