// Package client is the client library: upload, search, list and withdraw
// (contract § 3). It runs in the process of whoever uses the system and
// reaches the stores only through package cluster.
//
// Every operation creates its operation id, which every request it causes
// carries, turns its total timeout into a deadline, and leaves its invocation
// and its outcome in the log and in the history. Every error is a
// *dtnerr.Error with that id.
package client

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/cluster"
	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/media"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/playback"
)

// Track is one search result. Duration is in seconds.
type Track struct {
	TrackID  string  `json:"track_id"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Duration float64 `json:"duration"`
	License  string  `json:"license"`
}

// SearchResult holds the visible tracks found. Complete means that fewer than
// N stores are unreachable, so no confirmed track can be missing.
type SearchResult struct {
	Tracks      []Track  `json:"tracks"`
	Complete    bool     `json:"complete"`
	Unreachable []string `json:"unreachable"`
}

// Encoder checks a file and re-encodes it; replaceable in tests.
type Encoder func(ctx context.Context, path string) (media.Encoded, error)

// Client is safe for concurrent use.
type Client struct {
	cluster *cluster.Cluster
	cfg     config.Client
	encode  Encoder
	log     *slog.Logger
	history *History
}

// New returns a client that encodes with ffmpeg. history may be nil.
func New(c *cluster.Cluster, cfg config.Client, log *slog.Logger, history *History) *Client {
	tools := media.Tools{FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe}
	return &Client{cluster: c, cfg: cfg, log: log, history: history,
		encode: func(ctx context.Context, path string) (media.Encoded, error) {
			version, err := tools.Version(ctx)
			if err != nil {
				return media.Encoded{}, err
			}
			// Another version may give other ids for the same upload (P6).
			log.Info("encoder", "version", version)
			if _, err := tools.Check(ctx, path, media.Limits{Duration: cfg.MaxUploadDuration, Bytes: cfg.MaxUploadBytes}); err != nil {
				return media.Encoded{}, err
			}
			return tools.Encode(ctx, path, media.Settings{SegmentSeconds: cfg.SegmentSeconds, Bitrate: cfg.AudioBitrate})
		}}
}

// NewOpID returns a fresh operation id.
func NewOpID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// operation runs f as one logical operation. result is what the history keeps
// of its value.
func operation[T any](ctx context.Context, c *Client, name string, timeout time.Duration, args any,
	result func(T) any, f func(ctx context.Context, opID string) (T, error)) (T, error) {
	opID := NewOpID()
	c.history.add(record{Event: "invoke", OpID: opID, Operation: name, Args: args})
	c.log.Info("operation", "op_id", opID, "operation", name, "args", args)
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	v, err := f(ctx, opID)

	r := record{Event: "complete", OpID: opID, Operation: name}
	outcome := "ok"
	if err != nil {
		var e *dtnerr.Error
		if !errors.As(err, &e) {
			e = dtnerr.Unavailable("%v", err)
		}
		if e.Class == dtnerr.ClassCorrupt { // never leaves the library
			e = dtnerr.Unavailable("%s", e.Message)
		}
		err = e.WithOp(opID)
		outcome = string(e.Class)
		r.Error, r.Withdrawn = outcome, e.Withdrawn
		c.log.Info("operation failed", "op_id", opID, "operation", name, "error", e.Message)
	} else {
		r.Result = result(v)
	}
	c.history.add(r)
	c.log.Info("operation done", "op_id", opID, "operation", name, "result", outcome,
		"ms", float64(time.Since(started).Microseconds())/1000)
	return v, err
}

// ---------------------------------------------------------------------------
// Upload

type uploadArgs struct {
	File    string `json:"file"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
	License string `json:"license"`
}

// Upload stores a track and returns its id once it is confirmed: every object
// of it, the manifest last, has N replicas. After Unavailable the outcome is
// uncertain, and repeating the same call is safe and completes it.
func (c *Client) Upload(ctx context.Context, path string, m objects.Metadata) (string, error) {
	return operation(ctx, c, "upload", c.cfg.UploadTimeout, uploadArgs{path, m.Title, m.Artist, m.License},
		func(id string) any { return map[string]string{"track_id": id} },
		func(ctx context.Context, opID string) (string, error) { return c.upload(ctx, opID, path, m) })
}

func (c *Client) upload(ctx context.Context, opID, path string, raw objects.Metadata) (string, error) {
	// 1. Validate before doing anything expensive.
	meta, err := objects.ValidateMetadata(raw)
	if err != nil {
		return "", err
	}

	// 2. Work on a private copy. The file is read four times (once to encode,
	//    once per replica); if it changed in between, the segments and the
	//    original would be of different recordings.
	tmp, err := os.MkdirTemp("", "dtn-upload-")
	if err != nil {
		return "", dtnerr.Unavailable("no space to prepare the upload: %v", err)
	}
	defer os.RemoveAll(tmp)
	original, copied, err := c.snapshot(ctx, path, tmp)
	if err != nil {
		return "", err
	}

	// 3. Re-encode: the same file and settings give the same bytes.
	encoded, err := c.encode(ctx, copied)
	if err != nil {
		return "", err
	}

	// 4. Build the manifest, and with it the id, before writing anything.
	//    Identical segments (silence) are stored once.
	first := cluster.Bytes(encoded.Init)
	seen := map[string]bool{original.ID: true, first.ID: true}
	parts := []cluster.Object{original}
	if first.ID != original.ID {
		parts = append(parts, first)
	}
	segments := make([]objects.Segment, len(encoded.Segments))
	for i, s := range encoded.Segments {
		obj := cluster.Bytes(s.Data)
		segments[i] = objects.Segment{ID: obj.ID, DurationMS: s.DurationMS}
		if !seen[obj.ID] {
			seen[obj.ID] = true
			parts = append(parts, obj)
		}
	}
	manifest := cluster.Bytes(objects.EncodeManifest(objects.MakeManifest(meta, first.ID, original.ID, segments)))

	// 5. No write at all if the track or its recording is withdrawn, or if
	//    that cannot be ruled out.
	found, conclusive, err := c.tombstones(ctx, opID, manifest.ID, original.ID)
	if err != nil {
		return "", err
	}
	if len(found) > 0 {
		what := "its original recording"
		if found[0].TrackOnly() {
			what = "the track"
		}
		return "", dtnerr.Conflict("track %s cannot be uploaded: %s was withdrawn: %s", manifest.ID, what, found[0].Reason)
	}
	if !conclusive {
		return "", dtnerr.Unavailable("cannot rule out that the track was withdrawn: too many stores unreachable; nothing was written")
	}

	// 6. Everything but the manifest, in bounded parallel.
	if err := c.putAll(ctx, opID, parts); err != nil {
		return "", err
	}

	// 7. The manifest last: from now on the track is visible and, with N
	//    replicas, confirmed.
	if err := c.cluster.Put(ctx, opID, manifest); err != nil {
		return "", err
	}
	return manifest.ID, nil
}

// snapshot copies path into dir and hashes it on the way.
func (c *Client) snapshot(ctx context.Context, path, dir string) (cluster.Object, string, error) {
	fail := func(err error) (cluster.Object, string, error) {
		return cluster.Object{}, "", dtnerr.Invalid("cannot read %s: %v", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() {
		return fail(errors.New("not a regular file"))
	}
	src, err := os.Open(path)
	if err != nil {
		return fail(err)
	}
	defer src.Close()
	// The extension stays: ffmpeg uses it to recognize some formats.
	copied := filepath.Join(dir, "original"+filepath.Ext(path))
	dst, err := os.OpenFile(copied, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return cluster.Object{}, "", dtnerr.Unavailable("copying the file: %v", err)
	}
	defer dst.Close()
	sum := sha256.New()
	limit := c.cfg.MaxUploadBytes
	size, err := io.Copy(io.MultiWriter(dst, sum), io.LimitReader(contextReader{ctx, src}, limit+1))
	switch {
	case err != nil:
		return cluster.Object{}, "", dtnerr.Unavailable("copying the file: %v", err)
	case size > limit:
		return cluster.Object{}, "", dtnerr.Invalid("file has more than the limit of %d bytes", limit)
	}
	return cluster.File(copied, hex.EncodeToString(sum.Sum(nil)), size), copied, nil
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}

// putAll stores the objects, a few at a time. The first failure stops the
// rest: the upload has already failed.
func (c *Client) putAll(ctx context.Context, opID string, all []cluster.Object) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan cluster.Object)
	var wg sync.WaitGroup
	for range min(c.cfg.UploadParallelism, len(all)) {
		wg.Go(func() {
			for obj := range next {
				if err := c.cluster.Put(ctx, opID, obj); err != nil {
					cancel(err)
				}
			}
		})
	}
	for _, obj := range all {
		if ctx.Err() != nil {
			break
		}
		next <- obj
	}
	close(next)
	wg.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Search

// Search returns the visible tracks whose title or artist contain every word
// of query; the empty query matches all. It never fails for lack of stores:
// it returns what it found and says whether that is complete.
func (c *Client) Search(ctx context.Context, query string) (SearchResult, error) {
	return operation(ctx, c, "search", c.cfg.SearchTimeout, map[string]string{"query": query},
		func(r SearchResult) any {
			found := make([]string, len(r.Tracks))
			for i, t := range r.Tracks {
				found[i] = t.TrackID
			}
			return map[string]any{"tracks": found, "complete": r.Complete, "unreachable": r.Unreachable}
		},
		func(ctx context.Context, opID string) (SearchResult, error) { return c.search(ctx, opID, query) })
}

// List returns every visible track.
func (c *Client) List(ctx context.Context) (SearchResult, error) { return c.Search(ctx, "") }

func (c *Client) search(ctx context.Context, opID, query string) (SearchResult, error) {
	if err := objects.ValidateQuery(query); err != nil {
		return SearchResult{}, err
	}
	answers, unreachable, err := c.cluster.Search(ctx, opID, query)
	if err != nil {
		return SearchResult{}, err
	}
	// A track and its tombstone may be in different stores, so withdrawals are
	// applied after joining every answer.
	manifests := map[string]objects.Manifest{}
	tracks, recordings := map[string]bool{}, map[string]bool{}
	for _, a := range answers {
		for _, m := range a.Manifests {
			manifests[m.TrackID] = m.Manifest
		}
		for _, t := range a.Tombstoned {
			tracks[t.TrackID] = true
			if t.Original != "" { // a track-only tombstone has none
				recordings[t.Original] = true
			}
		}
	}
	result := SearchResult{Tracks: []Track{}, Unreachable: unreachable, Complete: len(unreachable) < c.cluster.Replicas()}
	for id, m := range manifests {
		if tracks[id] || recordings[m.Original] {
			continue
		}
		result.Tracks = append(result.Tracks, Track{id, m.Title, m.Artist, float64(m.DurationMS) / 1000, m.License})
	}
	slices.SortFunc(result.Tracks, func(a, b Track) int {
		return cmp.Or(cmp.Compare(a.Artist, b.Artist), cmp.Compare(a.Title, b.Title), cmp.Compare(a.TrackID, b.TrackID))
	})
	return result, nil
}

// ---------------------------------------------------------------------------
// Withdraw

type withdrawArgs struct {
	TrackID   string `json:"track_id"`
	Reason    string `json:"reason"`
	OnlyTrack bool   `json:"only_track"`
}

// Withdraw withdraws the recording of a track for good: the track and any
// other with the same original file, uploaded before or after. With onlyTrack
// it withdraws just that track, so that the same audio can be uploaded with
// its metadata corrected. If what is asked is already withdrawn it writes
// nothing. After Unavailable the outcome is uncertain; repeating is safe.
func (c *Client) Withdraw(ctx context.Context, trackID, reason string, onlyTrack bool) error {
	_, err := operation(ctx, c, "withdraw", c.cfg.WithdrawTimeout, withdrawArgs{trackID, reason, onlyTrack},
		func(wrote bool) any { return map[string]bool{"wrote": wrote} },
		func(ctx context.Context, opID string) (bool, error) {
			return c.withdraw(ctx, opID, trackID, reason, onlyTrack)
		})
	return err
}

func (c *Client) withdraw(ctx context.Context, opID, trackID, reason string, onlyTrack bool) (wrote bool, err error) {
	if err := ids.Require(trackID); err != nil {
		return false, err
	}
	if reason, err = objects.ValidateText("reason", reason); err != nil {
		return false, err
	}
	m, err := c.manifest(ctx, opID, trackID)
	if err != nil {
		return false, err
	}
	// Missing a tombstone here is harmless: writing one twice changes nothing.
	found, _, err := c.tombstones(ctx, opID, trackID, m.Original)
	if err != nil {
		return false, err
	}
	for _, t := range found {
		if t.Covers(trackID, m.Original, onlyTrack) {
			return false, nil
		}
	}
	t := objects.Tombstone{TrackID: trackID, Original: m.Original, Reason: reason}
	if onlyTrack {
		t.Original = ""
	}
	return true, c.cluster.PutEverywhere(ctx, opID, cluster.Bytes(objects.EncodeTombstone(t)))
}

// ---------------------------------------------------------------------------
// Play

// OpenPlayback prepares the playback of a track; Start makes it go. Before
// anything sounds it fetches the manifest and looks for tombstones: NotFound if
// the track does not exist or was withdrawn, Unavailable if the manifest cannot
// be fetched. If too many stores are unreachable to rule out a withdrawal, the
// session still plays and says so in withdrawal_checked.
func (c *Client) OpenPlayback(ctx context.Context, trackID string, output playback.Output) (*playback.Session, error) {
	started := time.Now()
	opID := NewOpID()
	args := map[string]string{"track_id": trackID}
	c.history.add(record{Event: "invoke", OpID: opID, Operation: "play", Args: args})
	c.log.Info("operation", "op_id", opID, "operation", "play", "args", args)

	ctx, cancel := context.WithTimeout(ctx, c.cfg.GiveUp)
	defer cancel()
	m, conclusive, err := c.openTrack(ctx, opID, trackID)
	if err != nil {
		var e *dtnerr.Error
		if !errors.As(err, &e) {
			e = dtnerr.Unavailable("%v", err)
		}
		c.history.add(record{Event: "complete", OpID: opID, Operation: "play", Error: string(e.Class), Withdrawn: e.Withdrawn})
		c.log.Info("operation failed", "op_id", opID, "operation", "play", "error", e.Message)
		return nil, e.WithOp(opID)
	}
	return playback.New(playback.Config{
		Buffer: c.cfg.Buffer, Preroll: c.cfg.Preroll, GiveUp: c.cfg.GiveUp, ReadAttempt: c.cfg.ReadAttempt,
		RetryFirst: c.cfg.RetryFirst, RetryMax: c.cfg.RetryMax, Resume: c.cfg.Resume, FFmpeg: c.cfg.FFmpeg,
	}, playback.Options{
		Source: c.cluster, TrackID: trackID, Manifest: m, OpID: opID, WithdrawalChecked: conclusive,
		Output: output, Log: c.log, Started: started,
		OnEnd: func(s playback.Summary) {
			c.history.add(record{Event: "complete", OpID: opID, Operation: "play", Result: s, Error: s.Error})
		},
	}), nil
}

func (c *Client) openTrack(ctx context.Context, opID, trackID string) (objects.Manifest, bool, error) {
	if err := ids.Require(trackID); err != nil {
		return objects.Manifest{}, false, err
	}
	m, err := c.manifest(ctx, opID, trackID)
	if err != nil {
		return m, false, err
	}
	found, conclusive, err := c.tombstones(ctx, opID, trackID, m.Original)
	if err != nil {
		return m, false, err
	}
	if len(found) > 0 {
		e := dtnerr.NotFound("track %s was withdrawn: %s", trackID, found[0].Reason)
		e.Withdrawn = true
		return m, false, e
	}
	return m, conclusive, nil
}

// ---------------------------------------------------------------------------
// Shared

// manifest fetches the manifest of a track. NotFound only if its absence is
// certain, and also if the id names something that is not a track.
func (c *Client) manifest(ctx context.Context, opID, trackID string) (objects.Manifest, error) {
	data, err := c.cluster.Get(ctx, opID, trackID)
	if err != nil {
		return objects.Manifest{}, err
	}
	d := objects.DecodeObject(data)
	if d.Manifest == nil {
		return objects.Manifest{}, dtnerr.NotFound("%s is not a track", trackID)
	}
	return *d.Manifest, nil
}

// tombstones returns the tombstones that withdraw the track or its recording.
// Finding none is conclusive only if fewer than N stores were unreachable. It
// waits as long as a search, never the whole operation: one frozen store
// would otherwise hold an upload until its own deadline.
func (c *Client) tombstones(ctx context.Context, opID, trackID, original string) (found []objects.Tombstone, conclusive bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.SearchTimeout)
	defer cancel()
	answers, unreachable, err := c.cluster.Tombstones(ctx, opID, trackID, original)
	if err != nil {
		return nil, false, err
	}
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		for _, t := range answers[name] {
			if t.Withdraws(trackID, original) {
				found = append(found, t)
			}
		}
	}
	return found, len(unreachable) < c.cluster.Replicas(), nil
}
