// Package store is one store: durable, self-checking storage of immutable
// objects. It knows nothing about the network, so it is tested directly; the
// gRPC server only wraps it.
//
// Layout of a store directory:
//
//	objects/<id>      one file per object, named by its SHA-256
//	quarantine/<id>   copies whose bytes no longer match their name
//	tmp/              half-written files; emptied at startup
//	LOCK              held with flock while the store runs
//	incarnation       counter, incremented and forced to disk at every start
//	cluster.json      S and N the directory was created with
//
// Concurrency: many calls run at once. One mutex guards the in-memory index
// and the admission counters. It is held only for short in-memory steps, plus
// the unlink in DeleteIfOlder so that a rewrite cannot slip between the age
// check and the deletion. File reads and writes happen outside it.
package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
)

// Priority tells foreground work (a client waiting, often with a playback
// buffer draining) from background work (repair, collection, scrubbing).
type Priority int

const (
	Foreground Priority = iota
	Background
)

// Config is what a store needs to open its directory.
type Config struct {
	Name          string
	Dir           string
	NumStores     int // S, reported by Ping and pinned in cluster.json
	Replicas      int // N, likewise
	MaxInFlight   int // all requests at once
	MaxBackground int // background requests at once, within MaxInFlight
	// MaxObjectBytes is the largest object accepted; 0 means no limit.
	MaxObjectBytes int64
	Logger         *slog.Logger
	// Now is the clock for object ages. It must carry Go's monotonic reading
	// (time.Now does), so ages never jump when the system time is corrected.
	Now func() time.Time
}

type entry struct {
	size    int64
	written time.Time // last write, or startup
}

// Store is an open store directory.
type Store struct {
	cfg         Config
	incarnation uint64
	startID     string
	started     time.Time
	log         *slog.Logger
	lockFile    *os.File

	objectsDir, quarantineDir, tmpDir string

	mu            sync.Mutex
	inFlight      int
	inBackground  int
	entries       map[string]*entry
	manifests     map[string]objects.Manifest
	tombstones    map[string]objects.Tombstone
	tombstonesKey map[string]map[string]struct{} // track_id or original -> tombstone ids
	rejected      [2]int64                       // by Priority
	calls         map[string]*CallStats
	repair        RepairStats
}

// Open locks the directory, checks S and N, increments the incarnation and
// rebuilds the index from disk. A second Open of the same directory, from
// this or another process, fails until the first one closes or dies.
func Open(cfg Config) (*Store, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.MaxInFlight < 1 || cfg.MaxBackground < 1 || cfg.MaxBackground > cfg.MaxInFlight {
		return nil, fmt.Errorf("store: need 1 <= max background (%d) <= max in flight (%d)", cfg.MaxBackground, cfg.MaxInFlight)
	}
	s := &Store{
		cfg:           cfg,
		objectsDir:    filepath.Join(cfg.Dir, "objects"),
		quarantineDir: filepath.Join(cfg.Dir, "quarantine"),
		tmpDir:        filepath.Join(cfg.Dir, "tmp"),
		entries:       map[string]*entry{},
		manifests:     map[string]objects.Manifest{},
		tombstones:    map[string]objects.Tombstone{},
		tombstonesKey: map[string]map[string]struct{}{},
		calls:         map[string]*CallStats{},
		started:       time.Now(),
		startID:       rand.Text(),
	}
	for _, d := range []string{s.objectsDir, s.quarantineDir, s.tmpDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	if err := s.lock(); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.lockFile.Close()
		}
	}()
	if err := s.checkClusterParams(); err != nil {
		return nil, err
	}
	inc, err := s.nextIncarnation()
	if err != nil {
		return nil, err
	}
	s.incarnation = inc
	s.log = cfg.Logger.With("node", cfg.Name, "incarnation", inc)
	if err := s.recover(); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

// Close releases the directory lock. The operating system also releases it
// if the process dies, even with kill -9.
func (s *Store) Close() error { return s.lockFile.Close() }

// Name is the store's logical name.
func (s *Store) Name() string { return s.cfg.Name }

// Incarnation counts the starts of this store directory. An empty disk counts
// again from 1: only StartID tells two starts apart for sure.
func (s *Store) Incarnation() uint64 { return s.incarnation }

// StartID is drawn at random at every start, so it does not depend on the disk.
func (s *Store) StartID() string { return s.startID }

func (s *Store) lock() error {
	f, err := os.OpenFile(filepath.Join(s.cfg.Dir, "LOCK"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("store: %s is already used by another process", s.cfg.Dir)
		}
		return err
	}
	s.lockFile = f
	return nil
}

type clusterParams struct {
	NumStores int `json:"num_stores"`
	Replicas  int `json:"replicas"`
}

// checkClusterParams pins S and N the first time and refuses others later:
// the data outlives the processes, and another S would reorder the placement
// of everything stored, another N change how many copies each object expects.
func (s *Store) checkClusterParams() error {
	path := filepath.Join(s.cfg.Dir, "cluster.json")
	want := clusterParams{s.cfg.NumStores, s.cfg.Replicas}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		b, _ := json.Marshal(want)
		return writeFileDurably(s.tmpDir, path, b)
	}
	if err != nil {
		return err
	}
	var got clusterParams
	if err := json.Unmarshal(raw, &got); err != nil {
		return fmt.Errorf("store: unreadable %s: %v", path, err)
	}
	if got != want {
		return fmt.Errorf("store: %s was created with S=%d N=%d, not S=%d N=%d",
			s.cfg.Dir, got.NumStores, got.Replicas, want.NumStores, want.Replicas)
	}
	return nil
}

func (s *Store) nextIncarnation() (uint64, error) {
	path := filepath.Join(s.cfg.Dir, "incarnation")
	var n uint64
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		n, err = strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("store: unreadable %s: %v", path, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return 0, err
	}
	n++
	return n, writeFileDurably(s.tmpDir, path, []byte(strconv.FormatUint(n, 10)+"\n"))
}

// recover rebuilds the index from disk. Every object starts with age 0.
func (s *Store) recover() error {
	leftovers, err := os.ReadDir(s.tmpDir)
	if err != nil {
		return err
	}
	for _, e := range leftovers {
		os.Remove(filepath.Join(s.tmpDir, e.Name()))
	}
	files, err := os.ReadDir(s.objectsDir)
	if err != nil {
		return err
	}
	started := s.cfg.Now()
	for _, f := range files {
		id := f.Name()
		if !ids.Valid(id) {
			s.log.Warn("ignoring stray file", "file", filepath.Join(s.objectsDir, id))
			continue
		}
		info, err := f.Info()
		if err != nil {
			continue
		}
		data, indexed, err := readIfIndexed(filepath.Join(s.objectsDir, id))
		if err != nil {
			return err
		}
		if indexed {
			if ids.Of(data) != id {
				s.quarantineFile(id)
				continue
			}
			s.index(id, objects.DecodeObject(data))
		}
		s.entries[id] = &entry{size: info.Size(), written: started}
	}
	s.log.Info("recovered", "objects", len(s.entries), "manifests", len(s.manifests), "tombstones", len(s.tombstones))
	return nil
}

// readIfIndexed reads the whole object only if it may be a manifest or a
// tombstone: those are JSON and start with "{", audio and originals never do.
func readIfIndexed(path string) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	first := make([]byte, 1)
	if n, _ := f.Read(first); n == 0 || first[0] != '{' {
		return nil, false, nil
	}
	data, err := os.ReadFile(path)
	return data, true, err
}

// ---------------------------------------------------------------------------
// Admission

// admit takes a request slot or fails at once with Saturated: a saturated
// store answers fast, and the client asks another replica.
func (s *Store) admit(p Priority, call, opID string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight >= s.cfg.MaxInFlight || (p == Background && s.inBackground >= s.cfg.MaxBackground) {
		s.rejected[p]++
		s.log.Info("rejected", "op_id", opID, "call", call, "reason", "saturated")
		return nil, dtnerr.Saturated("%s is saturated", s.cfg.Name).WithOp(opID)
	}
	s.inFlight++
	if p == Background {
		s.inBackground++
	}
	return func() {
		s.mu.Lock()
		s.inFlight--
		if p == Background {
			s.inBackground--
		}
		s.mu.Unlock()
	}, nil
}

type logAttrsKey struct{}

// WithLogAttrs returns a context whose requests are logged with these extra
// key-value pairs, for what the network layer knows and the store does not.
func WithLogAttrs(ctx context.Context, attrs ...any) context.Context {
	return context.WithValue(ctx, logAttrsKey{}, attrs)
}

// run wraps every call with admission and two log lines, on arrival and with
// its outcome (P7): an arrival without an answer is a request the process
// died with.
func (s *Store) run(ctx context.Context, p Priority, call, opID, id string, f func() error) error {
	release, err := s.admit(p, call, opID)
	if err != nil {
		return err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return dtnerr.Unavailable("%s: %v", call, err).WithOp(opID)
	}
	log := s.log.With("op_id", opID, "call", call, "id", id, "priority", p.String())
	if attrs, ok := ctx.Value(logAttrsKey{}).([]any); ok {
		log = log.With(attrs...)
	}
	started := time.Now()
	log.Info("request")
	err = f()
	result := "ok"
	var de *dtnerr.Error
	switch {
	case errors.As(err, &de):
		result = string(de.Class)
		err = de.WithOp(opID)
	case err != nil:
		result = "error"
		err = dtnerr.Unavailable("%s: %v", call, err).WithOp(opID)
	}
	took := time.Since(started)
	s.record(call, result, took)
	log.Info("response", "result", result, "ms", float64(took.Microseconds())/1000)
	return err
}

func (p Priority) String() string {
	if p == Background {
		return "background"
	}
	return "foreground"
}

// ---------------------------------------------------------------------------
// Store interface

// Stored says whether Put wrote the object or found a valid copy.
type Stored string

const (
	StoredNew      Stored = "new"
	StoredExisting Stored = "existing"
)

// Put stores data under id. Writing an object that exists is idempotent and
// renews its age.
func (s *Store) Put(ctx context.Context, p Priority, opID, id string, data []byte) (Stored, error) {
	return s.PutFrom(ctx, p, opID, id, bytes.NewReader(data), nil)
}

// PutFrom is Put for an object that arrives in parts. It goes to a temporary
// file as it arrives and gets its name only if its hash is id, so an object of
// any size takes little memory. If the store already has a valid copy, it
// returns without reading src. What kind of object it is shows only in its
// bytes, so may, if not nil, is asked once they are here and before they have
// any effect: its error is the outcome.
func (s *Store) PutFrom(ctx context.Context, p Priority, opID, id string, src io.Reader, may func(Kind) error) (Stored, error) {
	var stored Stored
	err := s.run(ctx, p, "put", opID, id, func() error {
		if err := ids.Require(id); err != nil {
			return err
		}
		if may == nil {
			may = func(Kind) error { return nil }
		}
		s.mu.Lock()
		_, have := s.entries[id]
		kind := s.kindLocked(id)
		s.mu.Unlock()
		if have {
			if err := may(kind); err != nil {
				return err
			}
		}
		if s.renewIfValid(id) {
			stored = StoredExisting
			return nil
		}
		in := &incoming{src: src, hash: sha256.New(), max: s.cfg.MaxObjectBytes}
		var decoded objects.Decoded
		if err := writeAtomically(s.tmpDir, s.objectsDir, id, in, func(tmp string) error {
			if in.hex() != id {
				return dtnerr.Invalid("data does not match its id")
			}
			// Outside the lock: parsing may be slow.
			data, indexed, err := readIfIndexed(tmp)
			if err != nil {
				return err
			}
			if indexed {
				decoded = objects.DecodeObject(data)
			}
			return may(kindOf(decoded))
		}); err != nil {
			var de *dtnerr.Error
			switch {
			case errors.As(err, &de):
				return de
			case in.err != nil:
				return dtnerr.Unavailable("the object did not arrive whole: %v", in.err)
			}
			return dtnerr.Unavailable("disk error: %v", err)
		}
		s.mu.Lock()
		s.entries[id] = &entry{size: in.n, written: s.cfg.Now()}
		s.index(id, decoded)
		s.mu.Unlock()
		stored = StoredNew
		return nil
	})
	return stored, err
}

// incoming hashes and counts an object as it is read, and remembers whether
// the reading failed, to tell a broken connection from a broken disk.
type incoming struct {
	src  io.Reader
	hash hash.Hash
	max  int64
	n    int64
	err  error
}

func (r *incoming) Read(b []byte) (int, error) {
	n, err := r.src.Read(b)
	r.hash.Write(b[:n])
	r.n += int64(n)
	if r.max > 0 && r.n > r.max {
		return n, dtnerr.Invalid("object larger than %d bytes", r.max)
	}
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

func (r *incoming) hex() string { return hex.EncodeToString(r.hash.Sum(nil)) }

// ChunkBytes is the most GetTo writes at once.
const ChunkBytes = 1 << 20

// Get returns the object's bytes, checked against its id. A damaged copy is
// quarantined and reported as Corrupt.
func (s *Store) Get(ctx context.Context, p Priority, opID, id string) ([]byte, error) {
	var b bytes.Buffer
	if err := s.GetTo(ctx, p, opID, id, &b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// GetTo is Get for a reader that takes the object in parts. The whole copy is
// checked before the first byte is written to w, and the request holds its
// slot until the last one is, so slow readers count against the limit.
func (s *Store) GetTo(ctx context.Context, p Priority, opID, id string, w io.Writer) error {
	return s.run(ctx, p, "get", opID, id, func() error {
		if err := ids.Require(id); err != nil {
			return err
		}
		s.mu.Lock()
		_, known := s.entries[id]
		s.mu.Unlock()
		if !known {
			return dtnerr.NotFound("%s does not have %s", s.cfg.Name, id)
		}
		f, err := os.Open(filepath.Join(s.objectsDir, id))
		if errors.Is(err, fs.ErrNotExist) {
			return dtnerr.NotFound("%s does not have %s", s.cfg.Name, id)
		}
		if err != nil {
			return dtnerr.Unavailable("disk error: %v", err)
		}
		defer f.Close()
		sum, size, err := hashOf(f)
		if err != nil {
			return dtnerr.Unavailable("disk error: %v", err)
		}
		if sum != id {
			s.quarantine(id)
			return dtnerr.Corrupt("%s holds a damaged copy of %s", s.cfg.Name, id)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return dtnerr.Unavailable("disk error: %v", err)
		}
		// The struct hides File.WriteTo, which would ignore the buffer.
		buf := make([]byte, max(1, min(size, ChunkBytes)))
		if _, err := io.CopyBuffer(struct{ io.Writer }{w}, struct{ io.Reader }{f}, buf); err != nil {
			return dtnerr.Unavailable("sending the object: %v", err)
		}
		return nil
	})
}

func hashOf(r io.Reader) (sum string, size int64, err error) {
	h := sha256.New()
	size, err = io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), size, err
}

// Kind of a stored object, as the inventory reports it.
type Kind string

const (
	KindManifest  Kind = "manifest"
	KindTombstone Kind = "tombstone"
	KindData      Kind = "data"
)

// InventoryItem describes one stored object.
type InventoryItem struct {
	ID         string
	Bytes      int64
	AgeSeconds float64
	Kind       Kind
}

// TrackManifest is a manifest with the id of its track.
type TrackManifest struct {
	TrackID  string
	Manifest objects.Manifest
}

// Tombstoned is what a search reports of each tombstone. Original is empty if
// it withdraws only the track.
type Tombstoned struct {
	TrackID, Original string
}

// SearchResult holds the matching manifests and every tombstone, so the
// client can drop withdrawn tracks.
type SearchResult struct {
	Manifests  []TrackManifest
	Tombstoned []Tombstoned
}

// Survey is the inventory, every manifest and every tombstone, in one answer.
type Survey struct {
	Inventory  []InventoryItem
	Manifests  []TrackManifest
	Tombstoned []Tombstoned
}

// Inventory lists every stored object.
func (s *Store) Inventory(ctx context.Context, p Priority, opID string) ([]InventoryItem, error) {
	var inv []InventoryItem
	err := s.run(ctx, p, "inventory", opID, "", func() error {
		now := s.cfg.Now()
		s.mu.Lock()
		inv = s.inventoryLocked(now)
		s.mu.Unlock()
		return nil
	})
	return inv, err
}

// Search returns the manifests that match query and every tombstone.
func (s *Store) Search(ctx context.Context, p Priority, opID, query string) (SearchResult, error) {
	var res SearchResult
	err := s.run(ctx, p, "search", opID, "", func() error {
		if err := objects.ValidateQuery(query); err != nil {
			return err
		}
		s.mu.Lock()
		manifests, tombstoned := s.manifestsLocked(), s.tombstonedLocked()
		s.mu.Unlock()
		res.Tombstoned = tombstoned
		for _, m := range manifests {
			if objects.Matches(m.Manifest, query) {
				res.Manifests = append(res.Manifests, m)
			}
		}
		return nil
	})
	return res, err
}

// Survey answers the repair round in one request: a store that hangs then
// costs one timeout and leaves out only itself. Taken under one lock, so
// every manifest the inventory lists is among the manifests returned.
func (s *Store) Survey(ctx context.Context, p Priority, opID string) (Survey, error) {
	var sv Survey
	err := s.run(ctx, p, "survey", opID, "", func() error {
		now := s.cfg.Now()
		s.mu.Lock()
		sv = Survey{Inventory: s.inventoryLocked(now), Manifests: s.manifestsLocked(), Tombstoned: s.tombstonedLocked()}
		s.mu.Unlock()
		return nil
	})
	return sv, err
}

// Tombstones returns the tombstones of a track or of its original file,
// sorted by id.
func (s *Store) Tombstones(ctx context.Context, p Priority, opID, trackID, original string) ([]objects.Tombstone, error) {
	var out []objects.Tombstone
	err := s.run(ctx, p, "tombstones", opID, trackID, func() error {
		if err := ids.Require(trackID); err != nil {
			return err
		}
		if err := ids.Require(original); err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		found := map[string]struct{}{}
		for id := range s.tombstonesKey[trackID] {
			found[id] = struct{}{}
		}
		for id := range s.tombstonesKey[original] {
			found[id] = struct{}{}
		}
		keys := make([]string, 0, len(found))
		for id := range found {
			keys = append(keys, id)
		}
		slices.Sort(keys)
		for _, id := range keys {
			out = append(out, s.tombstones[id])
		}
		return nil
	})
	return out, err
}

// DeleteReason says what DeleteIfOlder did.
type DeleteReason string

const (
	Deleted DeleteReason = "deleted"
	Recent  DeleteReason = "recent"
	Absent  DeleteReason = "absent"
)

// DeleteIfOlder deletes the object only if, at the moment of deleting, its age
// exceeds age. The check and the unlink happen under the index lock, so a
// concurrent Put of the same object cannot slip between them.
func (s *Store) DeleteIfOlder(ctx context.Context, p Priority, opID, id string, age time.Duration) (DeleteReason, error) {
	var reason DeleteReason
	err := s.run(ctx, p, "delete_if_older", opID, id, func() error {
		if err := ids.Require(id); err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		e, ok := s.entries[id]
		switch {
		case !ok:
			reason = Absent
		case s.cfg.Now().Sub(e.written) <= age:
			reason = Recent
		default:
			// No fsync: if the deletion is lost in a crash, the object comes
			// back and is collected again later.
			os.Remove(filepath.Join(s.objectsDir, id))
			s.forget(id)
			reason = Deleted
		}
		return nil
	})
	return reason, err
}

// PingInfo is what a store says about itself in the handshake.
type PingInfo struct {
	Store       string
	Incarnation uint64
	Objects     int
	NumStores   int
	Replicas    int
	StartID     string
}

// Ping reports the store's identity and parameters.
func (s *Store) Ping(ctx context.Context, opID string) (PingInfo, error) {
	var info PingInfo
	// A ping is cheap and tells the caller whether the store is alive, so it
	// is never refused for saturation: a busy store is not a dead one.
	s.mu.Lock()
	info = PingInfo{s.cfg.Name, s.incarnation, len(s.entries), s.cfg.NumStores, s.cfg.Replicas, s.startID}
	s.mu.Unlock()
	return info, ctx.Err()
}

// Scrub re-hashes every object and quarantines the damaged ones. It runs as
// background work and returns the ids it quarantined, which repair restores.
// If no background slot is free it does nothing and returns ok=false.
func (s *Store) Scrub(ctx context.Context) (damaged []string, ok bool) {
	release, err := s.admit(Background, "scrub", "")
	if err != nil {
		return nil, false
	}
	defer release()
	s.mu.Lock()
	all := make([]string, 0, len(s.entries))
	for id := range s.entries {
		all = append(all, id)
	}
	s.mu.Unlock()
	for _, id := range all {
		if ctx.Err() != nil {
			break
		}
		f, err := os.Open(filepath.Join(s.objectsDir, id))
		if err != nil {
			continue // deleted meanwhile
		}
		sum, _, err := hashOf(f)
		f.Close()
		if err != nil {
			continue
		}
		if sum != id {
			s.quarantine(id)
			damaged = append(damaged, id)
		}
	}
	return damaged, true
}

// ---------------------------------------------------------------------------
// Internals

// renewIfValid renews the age of a valid copy and reports whether there was
// one. The copy is re-hashed first: confirming a damaged copy as a replica
// would leave the object with fewer valid replicas than reported.
func (s *Store) renewIfValid(id string) bool {
	s.mu.Lock()
	_, ok := s.entries[id]
	s.mu.Unlock()
	if !ok {
		return false
	}
	f, err := os.Open(filepath.Join(s.objectsDir, id))
	if err != nil {
		return false
	}
	defer f.Close()
	sum, _, err := hashOf(f)
	if err != nil {
		return false
	}
	if sum != id {
		s.quarantine(id)
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[id]
	if !ok { // deleted after we read it: write it again
		return false
	}
	e.written = s.cfg.Now()
	return true
}

func (s *Store) inventoryLocked(now time.Time) []InventoryItem {
	inv := make([]InventoryItem, 0, len(s.entries))
	for id, e := range s.entries {
		inv = append(inv, InventoryItem{ID: id, Bytes: e.size, AgeSeconds: now.Sub(e.written).Seconds(), Kind: s.kindLocked(id)})
	}
	return inv
}

func (s *Store) manifestsLocked() []TrackManifest {
	out := make([]TrackManifest, 0, len(s.manifests))
	for id, m := range s.manifests {
		out = append(out, TrackManifest{TrackID: id, Manifest: m})
	}
	return out
}

func (s *Store) tombstonedLocked() []Tombstoned {
	out := make([]Tombstoned, 0, len(s.tombstones))
	for _, t := range s.tombstones {
		out = append(out, Tombstoned{TrackID: t.TrackID, Original: t.Original})
	}
	return out
}

func kindOf(d objects.Decoded) Kind {
	switch {
	case d.Manifest != nil:
		return KindManifest
	case d.Tombstone != nil:
		return KindTombstone
	}
	return KindData
}

func (s *Store) kindLocked(id string) Kind {
	if _, ok := s.manifests[id]; ok {
		return KindManifest
	}
	if _, ok := s.tombstones[id]; ok {
		return KindTombstone
	}
	return KindData
}

// index adds manifests and tombstones to the indexes. The caller holds the
// lock, or is in startup.
func (s *Store) index(id string, d objects.Decoded) {
	switch {
	case d.Manifest != nil:
		s.manifests[id] = *d.Manifest
	case d.Tombstone != nil:
		t := *d.Tombstone
		s.tombstones[id] = t
		for _, key := range tombstoneKeys(t) {
			if s.tombstonesKey[key] == nil {
				s.tombstonesKey[key] = map[string]struct{}{}
			}
			s.tombstonesKey[key][id] = struct{}{}
		}
	}
}

// tombstoneKeys are the ids a tombstone is found by. A track-only tombstone
// is not found by its track's original: it says nothing about other tracks.
func tombstoneKeys(t objects.Tombstone) []string {
	if t.TrackOnly() {
		return []string{t.TrackID}
	}
	return []string{t.TrackID, t.Original}
}

// forget drops an object from every index. The caller holds the lock.
func (s *Store) forget(id string) {
	delete(s.entries, id)
	delete(s.manifests, id)
	if t, ok := s.tombstones[id]; ok {
		delete(s.tombstones, id)
		for _, key := range tombstoneKeys(t) {
			delete(s.tombstonesKey[key], id)
			if len(s.tombstonesKey[key]) == 0 {
				delete(s.tombstonesKey, key)
			}
		}
	}
}

func (s *Store) quarantine(id string) {
	s.mu.Lock()
	s.forget(id)
	s.mu.Unlock()
	s.quarantineFile(id)
}

func (s *Store) quarantineFile(id string) {
	if err := os.Rename(filepath.Join(s.objectsDir, id), filepath.Join(s.quarantineDir, id)); err == nil {
		s.log.Warn("quarantined damaged copy", "id", id)
	}
}

// writeAtomically writes src to a temporary file, forces it to disk, renames it
// into place and forces the directory. A crash at any point leaves either no
// file or the complete one, never a partial file under the object's name. If
// check is not nil it runs on the temporary file before the rename and can
// refuse it.
func writeAtomically(tmpDir, dir, name string, src io.Reader, check func(tmp string) error) error {
	f, err := os.CreateTemp(tmpDir, name[:min(16, len(name))]+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = io.Copy(f, src); err == nil && check != nil {
		err = check(tmp)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, name))
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

func writeFileDurably(tmpDir, path string, data []byte) error {
	return writeAtomically(tmpDir, filepath.Dir(path), filepath.Base(path), bytes.NewReader(data), nil)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
