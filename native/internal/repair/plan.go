package repair

import (
	"slices"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// view is what one store knows of the system in one round.
type view struct {
	self     string
	names    []string // every member
	replicas int      // N
	grace    time.Duration
	surveys  map[string]store.Survey // the stores that answered, self included
	// presumed says whether a store that did not answer, and is not lost yet,
	// still counts as having an object.
	presumed func(name, id string) bool
	// overdue says for how long this store has seen that an object it holds
	// lacks copies: 0 the first time.
	overdue func(id string) time.Duration
	relief  time.Duration // how long a holder waits for the one before it
}

// restoration is an object this store must copy to others.
type restoration struct {
	id       string
	size     int64
	replicas int // how many there are now
	targets  []string
	relieves string // the store that had to do it and has not; empty if this one
}

type removalReason string

const (
	unused removalReason = "unused" // no track in force refers to it
	extra  removalReason = "extra"  // the first N of its order have it
)

// removal is one of this store's own copies that is no longer needed.
type removal struct {
	id     string
	reason removalReason
}

// plan decides what this store has to do. It only looks at the objects the
// store holds:
//
//   - It restores those it is responsible for: it is the first, in placement
//     order, of the stores that answered and have a copy. Normally one store
//     repairs each object, without agreeing on it with anybody. If two views
//     differ and two stores repair it, the result is the same.
//   - It relieves the holders before it: a store can answer and yet not manage
//     to copy, because its network is slow. The second holder copies what still
//     lacks copies after relief, the third after twice that, and so on.
//   - It removes its own copies, never those of others, and only if every
//     store answered: a manifest only a silent store has is unknown, and its
//     audio would look unused.
//
// Unused objects are not restored when every store answered. Otherwise each
// round would bring back, with a new age, what the collection deletes.
//
// short are the objects of this store that lack copies, whoever has to make
// them.
func plan(v view) (restore []restoration, remove []removal, short []string) {
	complete := len(v.surveys) == len(v.names)
	inUse := inUse(v.surveys)
	has := map[string]map[string]bool{}
	for name, s := range v.surveys {
		has[name] = make(map[string]bool, len(s.Inventory))
		for _, i := range s.Inventory {
			has[name][i.ID] = true
		}
	}
	for _, item := range v.surveys[v.self].Inventory {
		old := item.AgeSeconds > v.grace.Seconds()
		if item.Kind == store.KindData && complete && !inUse[item.ID] {
			if old {
				remove = append(remove, removal{item.ID, unused})
			}
			continue
		}

		order := placement.Order(item.ID, v.names)
		replicas, holders := 0, 0
		responsible, turn := "", 0 // the first holder, and how many go before this one
		var lacking []string
		for _, name := range order {
			_, answered := v.surveys[name]
			switch {
			case !answered:
				if v.presumed(name, item.ID) {
					replicas++
				}
			case has[name][item.ID]:
				replicas++
				if holders == 0 {
					responsible = name
				}
				if name == v.self {
					turn = holders
				}
				holders++
			default:
				lacking = append(lacking, name)
			}
		}

		targets := lacking // of a tombstone: any one store must show the withdrawal
		if item.Kind != store.KindTombstone {
			targets = lacking[:min(len(lacking), max(0, v.replicas-replicas))]
		}
		if len(targets) > 0 {
			short = append(short, item.ID)
			if turn == 0 {
				restore = append(restore, restoration{item.ID, item.Bytes, replicas, targets, ""})
			} else if v.overdue(item.ID) >= time.Duration(turn)*v.relief {
				restore = append(restore, restoration{item.ID, item.Bytes, replicas, targets, responsible})
			}
		}

		home := order[:v.replicas]
		if complete && old && item.Kind != store.KindTombstone && !slices.Contains(home, v.self) &&
			!slices.ContainsFunc(home, func(name string) bool { return !has[name][item.ID] }) {
			remove = append(remove, removal{item.ID, extra})
		}
	}
	// What is closest to being lost goes first.
	slices.SortStableFunc(restore, func(a, b restoration) int { return a.replicas - b.replicas })
	return restore, remove, short
}

// inUse are the objects that tracks still in force refer to.
func inUse(surveys map[string]store.Survey) map[string]bool {
	tracks, originals := map[string]bool{}, map[string]bool{}
	for _, s := range surveys {
		for _, t := range s.Tombstoned {
			tracks[t.TrackID] = true
			if t.Original != "" { // empty: it withdraws only that track
				originals[t.Original] = true
			}
		}
	}
	used := map[string]bool{}
	for _, s := range surveys {
		for _, m := range s.Manifests {
			if tracks[m.TrackID] || originals[m.Manifest.Original] {
				continue
			}
			used[m.Manifest.Init] = true
			used[m.Manifest.Original] = true
			for _, seg := range m.Manifest.Segments {
				used[seg.ID] = true
			}
		}
	}
	return used
}
