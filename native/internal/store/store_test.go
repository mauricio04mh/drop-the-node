package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
)

var ctx = context.Background()

// fakeClock is a monotonic clock the tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func config(dir string, clock *fakeClock) Config {
	return Config{
		Name: "store-1", Dir: dir, NumStores: 5, Replicas: 3,
		MaxInFlight: 8, MaxBackground: 2, Now: clock.Now,
	}
}

func open(t *testing.T, dir string, clock *fakeClock) *Store {
	t.Helper()
	s, err := Open(config(dir, clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func newStore(t *testing.T) (*Store, string, *fakeClock) {
	dir := t.TempDir()
	clock := &fakeClock{now: time.Unix(1000, 0)}
	return open(t, dir, clock), dir, clock
}

func put(t *testing.T, s *Store, data []byte) string {
	t.Helper()
	id := ids.Of(data)
	if _, err := s.Put(ctx, Foreground, "op", id, data); err != nil {
		t.Fatal(err)
	}
	return id
}

func manifest(title string) []byte {
	m := objects.MakeManifest(objects.Metadata{Title: title, Artist: "Ana", License: "CC0-1.0"},
		ids.Of([]byte("init")), ids.Of([]byte("orig-"+title)),
		[]objects.Segment{{ID: ids.Of([]byte("seg")), DurationMS: 2000}})
	return objects.EncodeManifest(m)
}

func tombstone(trackID, original string) []byte {
	return objects.EncodeTombstone(objects.Tombstone{TrackID: trackID, Original: original, Reason: "sin licencia"})
}

func damage(t *testing.T, dir, id string) {
	t.Helper()
	path := filepath.Join(dir, "objects", id)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantClass(t *testing.T, err error, class dtnerr.Class) {
	t.Helper()
	if dtnerr.ClassOf(err) != class {
		t.Fatalf("got %v, want %s", err, class)
	}
}

func TestPutThenGetReturnsTheSameBytes(t *testing.T) {
	s, _, _ := newStore(t)
	id := put(t, s, []byte("audio"))
	got, err := s.Get(ctx, Foreground, "op", id)
	if err != nil || string(got) != "audio" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestPuttingAnExistingObjectDoesNotRewriteIt(t *testing.T) {
	s, _, _ := newStore(t)
	data := []byte("audio")
	put(t, s, data)
	stored, err := s.Put(ctx, Foreground, "op", ids.Of(data), data)
	if err != nil || stored != StoredExisting {
		t.Fatalf("got %s, %v", stored, err)
	}
}

func TestPutRejectsDataThatDoesNotMatchItsID(t *testing.T) {
	s, dir, _ := newStore(t)
	_, err := s.Put(ctx, Foreground, "op", ids.Of([]byte("a")), []byte("b"))
	wantClass(t, err, dtnerr.ClassInvalid)
	if entries, _ := os.ReadDir(filepath.Join(dir, "objects")); len(entries) != 0 {
		t.Fatal("a rejected put must not leave a file")
	}
}

func TestMalformedIDIsRejected(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.Get(ctx, Foreground, "op", "../../etc/passwd")
	wantClass(t, err, dtnerr.ClassInvalid)
}

func TestGetOfAMissingObjectIsNotFound(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.Get(ctx, Foreground, "op", ids.Of([]byte("nothing")))
	wantClass(t, err, dtnerr.ClassNotFound)
}

func TestErrorsCarryTheOperationID(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.Get(ctx, Foreground, "op-42", ids.Of([]byte("nothing")))
	if !strings.Contains(err.Error(), "op-42") {
		t.Fatalf("error without op id: %v", err)
	}
}

func TestObjectsAndIndexesSurviveARestart(t *testing.T) {
	s, dir, clock := newStore(t)
	data := []byte("audio")
	put(t, s, data)
	m := put(t, s, manifest("Mar"))
	ts := put(t, s, tombstone(ids.Of([]byte("track")), ids.Of([]byte("orig"))))
	s.Close()

	s = open(t, dir, clock)
	if _, err := s.Get(ctx, Foreground, "op", ids.Of(data)); err != nil {
		t.Fatal(err)
	}
	res, _ := s.Search(ctx, Foreground, "op", "mar")
	if len(res.Manifests) != 1 || res.Manifests[0].TrackID != m {
		t.Fatalf("manifest not indexed after restart: %+v", res)
	}
	found, _ := s.Tombstones(ctx, Foreground, "op", ids.Of([]byte("track")), ids.Of([]byte("x")))
	if len(found) != 1 || ids.Of(objects.EncodeTombstone(found[0])) != ts {
		t.Fatalf("tombstone not indexed after restart: %+v", found)
	}
}

func TestHalfWrittenFilesAreDiscardedAtStartup(t *testing.T) {
	s, dir, clock := newStore(t)
	s.Close()
	leftover := filepath.Join(dir, "tmp", "half")
	os.WriteFile(leftover, []byte("par"), 0o644)
	open(t, dir, clock)
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatal("leftover temporary file survived startup")
	}
}

func TestDamagedCopyIsQuarantinedOnRead(t *testing.T) {
	s, dir, _ := newStore(t)
	id := put(t, s, []byte("audio"))
	damage(t, dir, id)
	_, err := s.Get(ctx, Foreground, "op", id)
	wantClass(t, err, dtnerr.ClassCorrupt)
	if _, err := os.Stat(filepath.Join(dir, "quarantine", id)); err != nil {
		t.Fatal("damaged copy not moved to quarantine")
	}
	_, err = s.Get(ctx, Foreground, "op", id)
	wantClass(t, err, dtnerr.ClassNotFound)
}

func TestPutReplacesADamagedCopyInsteadOfConfirmingIt(t *testing.T) {
	s, dir, _ := newStore(t)
	data := []byte("audio")
	id := put(t, s, data)
	damage(t, dir, id)
	stored, err := s.Put(ctx, Foreground, "op", id, data)
	if err != nil || stored != StoredNew {
		t.Fatalf("got %s, %v", stored, err)
	}
	if got, err := s.Get(ctx, Foreground, "op", id); err != nil || string(got) != "audio" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestScrubFindsDamageNobodyHasRead(t *testing.T) {
	s, dir, _ := newStore(t)
	id := put(t, s, []byte("audio"))
	put(t, s, []byte("other"))
	damage(t, dir, id)
	damaged, ok := s.Scrub(ctx)
	if !ok || len(damaged) != 1 || damaged[0] != id {
		t.Fatalf("got %v, %v", damaged, ok)
	}
}

func TestDamagedManifestIsNotIndexedAfterARestart(t *testing.T) {
	s, dir, clock := newStore(t)
	id := put(t, s, manifest("Mar"))
	s.Close()
	damage(t, dir, id)
	s = open(t, dir, clock)
	if res, _ := s.Search(ctx, Foreground, "op", ""); len(res.Manifests) != 0 {
		t.Fatal("damaged manifest indexed")
	}
}

func TestInventoryTellsManifestsTombstonesAndDataApart(t *testing.T) {
	s, _, _ := newStore(t)
	data := put(t, s, []byte("audio"))
	m := put(t, s, manifest("Mar"))
	ts := put(t, s, tombstone(ids.Of([]byte("t")), ids.Of([]byte("o"))))
	inv, _ := s.Inventory(ctx, Foreground, "op")
	kinds := map[string]Kind{}
	for _, it := range inv {
		kinds[it.ID] = it.Kind
	}
	if kinds[data] != KindData || kinds[m] != KindManifest || kinds[ts] != KindTombstone {
		t.Fatalf("kinds: %v", kinds)
	}
}

func TestSearchFiltersManifestsAndReturnsEveryTombstone(t *testing.T) {
	s, _, _ := newStore(t)
	put(t, s, manifest("Mar de Ana"))
	put(t, s, manifest("Otra"))
	put(t, s, tombstone(ids.Of([]byte("t")), ids.Of([]byte("o"))))
	res, err := s.Search(ctx, Foreground, "op", "MAR")
	if err != nil || len(res.Manifests) != 1 || len(res.Tombstoned) != 1 {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestSearchRejectsAnOverlongQuery(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.Search(ctx, Foreground, "op", strings.Repeat("a", 201))
	wantClass(t, err, dtnerr.ClassInvalid)
}

func TestSurveyListsEveryManifestItsInventoryLists(t *testing.T) {
	s, _, _ := newStore(t)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data := manifest("t" + string(rune('a'+i%26)) + strings.Repeat("x", i))
			// More writers than the store admits: retry on saturation, as a client would.
			for {
				_, err := s.Put(ctx, Foreground, "op", ids.Of(data), data)
				if !dtnerr.IsSaturated(err) {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}
	for range 20 {
		sv, err := s.Survey(ctx, Background, "op")
		if err != nil {
			continue // saturated by the writers; try again
		}
		listed := map[string]bool{}
		for _, m := range sv.Manifests {
			listed[m.TrackID] = true
		}
		for _, it := range sv.Inventory {
			if it.Kind == KindManifest && !listed[it.ID] {
				t.Fatalf("manifest %s in the inventory but not among the manifests", it.ID)
			}
		}
	}
	wg.Wait()
}

func TestTombstonesAreFoundByTrackOrByOriginal(t *testing.T) {
	s, _, _ := newStore(t)
	track, orig := ids.Of([]byte("track")), ids.Of([]byte("orig"))
	put(t, s, tombstone(track, orig))
	other := ids.Of([]byte("other"))
	for _, q := range [][2]string{{track, other}, {other, orig}} {
		found, err := s.Tombstones(ctx, Foreground, "op", q[0], q[1])
		if err != nil || len(found) != 1 {
			t.Fatalf("query %v: %v, %v", q, found, err)
		}
	}
	if found, _ := s.Tombstones(ctx, Foreground, "op", other, other); len(found) != 0 {
		t.Fatal("unrelated query found a tombstone")
	}
}

func TestDeleteIfOlderKeepsRecentObjectsAndDeletesOldOnes(t *testing.T) {
	s, _, clock := newStore(t)
	id := put(t, s, []byte("audio"))
	if r, _ := s.DeleteIfOlder(ctx, Background, "op", id, time.Hour); r != Recent {
		t.Fatalf("got %s", r)
	}
	clock.Advance(2 * time.Hour)
	if r, _ := s.DeleteIfOlder(ctx, Background, "op", id, time.Hour); r != Deleted {
		t.Fatalf("got %s", r)
	}
	if r, _ := s.DeleteIfOlder(ctx, Background, "op", id, time.Hour); r != Absent {
		t.Fatalf("got %s", r)
	}
	_, err := s.Get(ctx, Foreground, "op", id)
	wantClass(t, err, dtnerr.ClassNotFound)
}

func TestRewritingAnObjectRenewsItsAge(t *testing.T) {
	s, _, clock := newStore(t)
	data := []byte("audio")
	id := put(t, s, data)
	clock.Advance(2 * time.Hour)
	put(t, s, data)
	if r, _ := s.DeleteIfOlder(ctx, Background, "op", id, time.Hour); r != Recent {
		t.Fatalf("rewritten object deleted: %s", r)
	}
}

func TestAgesRestartFromZeroAfterARestart(t *testing.T) {
	s, dir, clock := newStore(t)
	id := put(t, s, []byte("audio"))
	clock.Advance(2 * time.Hour)
	s.Close()
	s = open(t, dir, clock)
	if r, _ := s.DeleteIfOlder(ctx, Background, "op", id, time.Hour); r != Recent {
		t.Fatalf("got %s", r)
	}
}

func TestDeletedTombstoneLeavesNoTraceInTheIndex(t *testing.T) {
	s, _, clock := newStore(t)
	track, orig := ids.Of([]byte("track")), ids.Of([]byte("orig"))
	id := put(t, s, tombstone(track, orig))
	clock.Advance(2 * time.Hour)
	s.DeleteIfOlder(ctx, Background, "op", id, time.Hour)
	if found, _ := s.Tombstones(ctx, Foreground, "op", track, orig); len(found) != 0 {
		t.Fatal("deleted tombstone still found")
	}
	if res, _ := s.Search(ctx, Foreground, "op", ""); len(res.Tombstoned) != 0 {
		t.Fatal("deleted tombstone still searched")
	}
}

func TestStoreRejectsRequestsBeyondItsLimitsAndRecovers(t *testing.T) {
	s, _, _ := newStore(t)
	var releases []func()
	for range 2 {
		r, err := s.admit(Background, "test", "")
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	_, err := s.Survey(ctx, Background, "op")
	if !dtnerr.IsSaturated(err) {
		t.Fatalf("third background request: %v, want saturated", err)
	}
	if _, err := s.Search(ctx, Foreground, "op", ""); err != nil {
		t.Fatalf("background saturation must leave room for foreground work: %v", err)
	}
	for range 6 {
		r, err := s.admit(Foreground, "test", "")
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	_, err = s.Search(ctx, Foreground, "op", "")
	if !dtnerr.IsSaturated(err) {
		t.Fatalf("ninth request: %v, want saturated", err)
	}
	if _, err := s.Ping(ctx, "op"); err != nil {
		t.Fatalf("ping must answer even when saturated: %v", err)
	}
	for _, r := range releases {
		r()
	}
	if _, err := s.Search(ctx, Foreground, "op", ""); err != nil {
		t.Fatalf("after releasing: %v", err)
	}
}

func TestPingReportsNameIncarnationObjectsAndParams(t *testing.T) {
	s, dir, clock := newStore(t)
	put(t, s, []byte("audio"))
	info, _ := s.Ping(ctx, "op")
	if info.StartID == "" || info != (PingInfo{"store-1", 1, 1, 5, 3, info.StartID}) {
		t.Fatalf("got %+v", info)
	}
	s.Close()
	s = open(t, dir, clock)
	if info, _ := s.Ping(ctx, "op"); info.Incarnation != 2 {
		t.Fatalf("incarnation after restart: %d, want 2", info.Incarnation)
	}
}

func TestAnEmptiedDiskRepeatsTheIncarnationButNotTheStart(t *testing.T) {
	s, dir, clock := newStore(t)
	before, _ := s.Ping(ctx, "op")
	s.Close()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	after, _ := open(t, dir, clock).Ping(ctx, "op")
	if after.Incarnation != before.Incarnation || after.StartID == before.StartID {
		t.Fatalf("before %+v, after %+v", before, after)
	}
}

func TestTwoStoresCannotOpenTheSameDirectory(t *testing.T) {
	_, dir, clock := newStore(t)
	if _, err := Open(config(dir, clock)); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("second open: %v", err)
	}
}

func TestTheDirectoryRemembersSAndN(t *testing.T) {
	s, dir, clock := newStore(t)
	s.Close()
	cfg := config(dir, clock)
	cfg.Replicas = 2
	if _, err := Open(cfg); err == nil || !strings.Contains(err.Error(), "S=5 N=3") {
		t.Fatalf("open with another N: %v", err)
	}
}

func TestCancelledRequestDoesNothing(t *testing.T) {
	s, _, _ := newStore(t)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	data := []byte("audio")
	_, err := s.Put(cctx, Foreground, "op", ids.Of(data), data)
	wantClass(t, err, dtnerr.ClassUnavailable)
	_, err = s.Get(ctx, Foreground, "op", ids.Of(data))
	wantClass(t, err, dtnerr.ClassNotFound)
}

func TestTrackOnlyTombstoneIsNotFoundByTheOriginal(t *testing.T) {
	s, dir, clock := newStore(t)
	track, other, orig := ids.Of([]byte("a")), ids.Of([]byte("b")), ids.Of([]byte("orig"))
	put(t, s, objects.EncodeTombstone(objects.Tombstone{TrackID: track, Reason: "título mal escrito"}))
	check := func(s *Store) {
		t.Helper()
		if ts, err := s.Tombstones(ctx, Foreground, "op", track, orig); err != nil || len(ts) != 1 || !ts[0].TrackOnly() {
			t.Fatalf("by track: %+v, %v", ts, err)
		}
		if ts, err := s.Tombstones(ctx, Foreground, "op", other, orig); err != nil || len(ts) != 0 {
			t.Fatalf("another track with the same original: %+v, %v", ts, err)
		}
		res, err := s.Search(ctx, Foreground, "op", "")
		if err != nil || len(res.Tombstoned) != 1 || res.Tombstoned[0] != (Tombstoned{TrackID: track}) {
			t.Fatalf("search: %+v, %v", res, err)
		}
	}
	check(s)
	s.Close()
	check(open(t, dir, clock))
}

// failingReader delivers some bytes and then breaks, like a lost connection.
type failingReader struct{ data []byte }

func (r *failingReader) Read(b []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, errors.New("connection lost")
	}
	n := copy(b, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestAnObjectThatDoesNotArriveWholeLeavesNothing(t *testing.T) {
	s, dir, _ := newStore(t)
	data := []byte("half an object")
	_, err := s.PutFrom(ctx, Foreground, "op", ids.Of(data), &failingReader{data[:5]}, nil)
	wantClass(t, err, dtnerr.ClassUnavailable)
	_, err = s.Get(ctx, Foreground, "op", ids.Of(data))
	wantClass(t, err, dtnerr.ClassNotFound)
	if left, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestPutFromDoesNotReadAnObjectItAlreadyHas(t *testing.T) {
	s, _, _ := newStore(t)
	id := put(t, s, []byte("known"))
	if stored, err := s.PutFrom(ctx, Foreground, "op", id, &failingReader{}, nil); err != nil || stored != StoredExisting {
		t.Fatalf("got %v, %v", stored, err)
	}
}

func TestObjectsOverTheSizeLimitAreRefused(t *testing.T) {
	cfg := config(t.TempDir(), &fakeClock{now: time.Unix(1000, 0)})
	cfg.MaxObjectBytes = 10
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	put(t, s, []byte("0123456789"))
	big := []byte("0123456789a")
	_, err = s.Put(ctx, Foreground, "op", ids.Of(big), big)
	wantClass(t, err, dtnerr.ClassInvalid)
}

func TestGetToWritesLargeObjectsInChunks(t *testing.T) {
	s, _, _ := newStore(t)
	data := bytes.Repeat([]byte("0123456789abcdef"), (2*ChunkBytes+16)/16)
	id := put(t, s, data)
	var w chunks
	if err := s.GetTo(ctx, Foreground, "op", id, &w); err != nil {
		t.Fatal(err)
	}
	if len(w.sizes) != 3 || w.sizes[0] != ChunkBytes || w.sizes[2] != 16 || !bytes.Equal(w.data, data) {
		t.Fatalf("chunks of %v bytes", w.sizes)
	}
}

type chunks struct {
	sizes []int
	data  []byte
}

func (c *chunks) Write(b []byte) (int, error) {
	c.sizes = append(c.sizes, len(b))
	c.data = append(c.data, b...)
	return len(b), nil
}
