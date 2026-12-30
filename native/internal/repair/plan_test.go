package repair

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

var names = []string{"store-1", "store-2", "store-3", "store-4", "store-5"}

// x is an audio object of track, and order where its copies go.
var (
	x     = ids.Of([]byte("x"))
	order = placement.Order(x, names)
	track = store.TrackManifest{TrackID: ids.Of([]byte("track")), Manifest: objects.Manifest{
		Original: ids.Of([]byte("original")), Init: ids.Of([]byte("init")), Segments: []objects.Segment{{ID: x, DurationMS: 2000}},
	}}
)

type system struct {
	kind       store.Kind
	holders    []string
	silent     []string // no answer, last inventory counts
	lost       []string // no answer
	manifest   bool     // some store has the manifest of track
	tombstoned *store.Tombstoned
	age        time.Duration
	overdue    time.Duration // how long every holder has seen it lack copies
}

// decisions is what every store that answers would do about x.
func (s system) decisions() (restore, remove []string) {
	for _, self := range names {
		if slices.Contains(s.silent, self) || slices.Contains(s.lost, self) {
			continue
		}
		surveys := map[string]store.Survey{}
		for _, name := range names {
			if slices.Contains(s.silent, name) || slices.Contains(s.lost, name) {
				continue
			}
			var sv store.Survey
			if slices.Contains(s.holders, name) {
				sv.Inventory = []store.InventoryItem{{ID: x, AgeSeconds: s.age.Seconds(), Kind: s.kind}}
			}
			surveys[name] = sv
		}
		for name, sv := range surveys { // any one of them
			if s.manifest {
				sv.Manifests = []store.TrackManifest{track}
			}
			if s.tombstoned != nil {
				sv.Tombstoned = []store.Tombstoned{*s.tombstoned}
			}
			surveys[name] = sv
			break
		}
		a, b, _ := plan(view{relief: time.Minute, overdue: func(string) time.Duration { return s.overdue }, self: self, names: names, replicas: 3, grace: time.Hour, surveys: surveys,
			presumed: func(name, _ string) bool {
				return slices.Contains(s.silent, name) && slices.Contains(s.holders, name)
			}})
		for _, r := range a {
			for _, to := range r.targets {
				restore = append(restore, self+">"+to)
			}
		}
		for _, r := range b {
			remove = append(remove, fmt.Sprintf("%s %s", self, r.reason))
		}
	}
	return restore, remove
}

func TestPlan(t *testing.T) {
	o := order
	home := o[:3]
	old := 2 * time.Hour
	withdrawn := &store.Tombstoned{TrackID: track.TrackID, Original: track.Manifest.Original}
	for name, c := range map[string]struct {
		s               system
		restore, remove []string
	}{
		"complete":                              {s: system{holders: home, manifest: true, age: old}},
		"one copy missing":                      {s: system{holders: []string{o[1], o[2]}, manifest: true}, restore: []string{o[1] + ">" + o[0]}},
		"one left: to the first two without it": {s: system{holders: []string{o[4]}, manifest: true}, restore: []string{o[4] + ">" + o[0], o[4] + ">" + o[1]}},
		"a silent holder still counts":          {s: system{holders: home, silent: []string{o[0]}, manifest: true, age: old}},
		"a lost holder does not":                {s: system{holders: home, lost: []string{o[0]}, manifest: true}, restore: []string{o[1] + ">" + o[3]}},
		"two lost": {s: system{holders: home, lost: []string{o[0], o[1]}, manifest: true},
			restore: []string{o[2] + ">" + o[3], o[2] + ">" + o[4]}},
		"the first holder does not manage: the second helps": {s: system{holders: []string{o[0], o[1]}, manifest: true, overdue: time.Minute},
			restore: []string{o[0] + ">" + o[2], o[1] + ">" + o[2]}},
		"nor the second: the third too, wherever they are": {s: system{kind: store.KindTombstone, holders: home, overdue: 2 * time.Minute},
			restore: []string{o[0] + ">" + o[3], o[0] + ">" + o[4], o[1] + ">" + o[3], o[1] + ">" + o[4], o[2] + ">" + o[3], o[2] + ">" + o[4]}},
		"not yet":                {s: system{holders: []string{o[0], o[1]}, manifest: true, overdue: 59 * time.Second}, restore: []string{o[0] + ">" + o[2]}},
		"nobody left to copy to": {s: system{holders: home, lost: []string{o[0], o[3], o[4]}, manifest: true}},

		"unused and old": {s: system{holders: home, age: old}, remove: []string{home[0] + " unused", home[1] + " unused", home[2] + " unused"}},
		"unused but recent, as in an upload in progress": {s: system{holders: []string{o[0]}, age: time.Minute}},
		"unused, with a store silent":                    {s: system{holders: home, silent: []string{o[4]}, age: old}},
		"unused for all we know, with a store lost, is kept": {s: system{holders: home, lost: []string{o[0]}, age: old},
			restore: []string{o[1] + ">" + o[3]}},
		"withdrawn recording": {s: system{holders: home[:1], manifest: true, tombstoned: withdrawn, age: old}, remove: []string{o[0] + " unused"}},
		"only the track withdrawn": {s: system{holders: home[:1], manifest: true, tombstoned: &store.Tombstoned{TrackID: track.TrackID}, age: old},
			remove: []string{o[0] + " unused"}},
		"another track withdrawn": {s: system{holders: home, manifest: true, tombstoned: &store.Tombstoned{TrackID: x}, age: old}},

		"a copy too many":                  {s: system{holders: o[:4], manifest: true, age: old}, remove: []string{o[3] + " extra"}},
		"two too many":                     {s: system{holders: o, manifest: true, age: old}, remove: []string{o[3] + " extra", o[4] + " extra"}},
		"too many but recent":              {s: system{holders: o, manifest: true, age: time.Minute}},
		"too many, with a store silent":    {s: system{holders: o, silent: []string{o[3]}, manifest: true, age: old}},
		"a substitute while home lacks it": {s: system{holders: []string{o[0], o[1], o[3]}, manifest: true, age: old}},

		"a manifest needs no track to be kept": {s: system{kind: store.KindManifest, holders: home[:2], age: old}, restore: []string{o[0] + ">" + o[2]}},
		"a tombstone goes everywhere": {s: system{kind: store.KindTombstone, holders: home, age: old},
			restore: []string{o[0] + ">" + o[3], o[0] + ">" + o[4]}},
		"a tombstone is never too many": {s: system{kind: store.KindTombstone, holders: o, age: old}},
	} {
		if c.s.kind == "" {
			c.s.kind = store.KindData
		}
		restore, remove := c.s.decisions()
		slices.Sort(c.remove)
		slices.Sort(c.restore)
		slices.Sort(restore)
		slices.Sort(remove)
		if !slices.Equal(restore, c.restore) || !slices.Equal(remove, c.remove) {
			t.Errorf("%s: restore %v, want %v; remove %v, want %v", name, restore, c.restore, remove, c.remove)
		}
	}
}

func TestTheObjectWithFewestReplicasGoesFirst(t *testing.T) {
	a, b := ids.Of([]byte("a")), ids.Of([]byte("b"))
	item := func(id string) store.InventoryItem { return store.InventoryItem{ID: id, Kind: store.KindManifest} }
	restore, _, short := plan(view{self: "s1", names: []string{"s1", "s2", "s3"}, replicas: 3, surveys: map[string]store.Survey{
		"s1": {Inventory: []store.InventoryItem{item(a), item(b)}},
		"s2": {},
	}, presumed: func(_, id string) bool { return id == a }})
	if len(short) != 2 || len(restore) != 2 || restore[0].id != b || restore[1].id != a {
		t.Errorf("%+v", restore)
	}
}
