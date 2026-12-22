// Package objects holds manifests, tombstones, metadata validation and search
// matching. Everything here is a pure function: no I/O, no network, no clocks.
//
// Manifests and tombstones are canonical JSON (package canon), so the same
// content always produces the same bytes and therefore the same identifier,
// in this implementation and in the prototype.
package objects

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/mauricio04mh/drop-the-node/native/internal/canon"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
)

// Licenses is the closed list of accepted licenses.
var Licenses = []string{"CC0-1.0", "CC-BY-4.0", "CC-BY-SA-4.0", "CC-BY-NC-4.0", "public-domain"}

const (
	MaxTextChars  = 200
	FormatVersion = 1
)

// Metadata holds the fields supplied by whoever uploads a track.
type Metadata struct {
	Title, Artist, License string
}

// Segment is one audio segment of a track: its object id and its length.
type Segment struct {
	ID         string
	DurationMS int64
}

// Manifest is a track. Its identifier is the SHA-256 of EncodeManifest.
// DurationMS is the sum of the segment durations; Init is the id of the
// initialization segment and Original the id of the uploaded file.
type Manifest struct {
	Title, Artist, License string
	DurationMS             int64
	Init, Original         string
	Segments               []Segment
}

// Tombstone withdraws a track, with one of two scopes. With Original set it
// withdraws the recording: TrackID and any track with that original file. With
// Original empty it withdraws only TrackID, to correct its metadata by
// uploading the same audio again.
type Tombstone struct {
	TrackID, Original, Reason string
}

// TrackOnly reports whether t withdraws one track and not its recording.
func (t Tombstone) TrackOnly() bool { return t.Original == "" }

// Withdraws reports whether t withdraws the track trackID, whose original
// file is original.
func (t Tombstone) Withdraws(trackID, original string) bool {
	return t.TrackID == trackID || (!t.TrackOnly() && t.Original == original)
}

// Covers reports whether, with t stored, withdrawing that track (or, unless
// onlyTrack, its recording) again would change nothing. A track-only tombstone
// never covers the recording, so whoever withdrew a track for its metadata can
// still withdraw the recording for its license.
func (t Tombstone) Covers(trackID, original string, onlyTrack bool) bool {
	return t.Withdraws(trackID, original) && (onlyTrack || !t.TrackOnly())
}

// isSpace matches Python's str.isspace, which also counts the information
// separators U+001C to U+001F as whitespace.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (0x1c <= r && r <= 0x1f)
}

// NormalizeText returns value in NFC form without surrounding whitespace.
//
// The same title typed on two systems can arrive as different code points
// (an accented letter precomposed, or letter plus combining accent). Without
// this, both would give different manifests and therefore two tracks.
func NormalizeText(value string) string {
	return strings.TrimFunc(norm.NFC.String(value), isSpace)
}

func charCount(s string) int { return utf8.RuneCountInString(s) }

// ValidateText normalizes a user-supplied text field and checks its limits,
// which apply after normalizing.
func ValidateText(name, value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", dtnerr.Invalid("%s is not valid text", name)
	}
	value = NormalizeText(value)
	if value == "" {
		return "", dtnerr.Invalid("%s must not be empty", name)
	}
	if charCount(value) > MaxTextChars {
		return "", dtnerr.Invalid("%s is longer than %d characters", name, MaxTextChars)
	}
	return value, nil
}

// ValidateMetadata checks user-supplied metadata and returns it normalized.
func ValidateMetadata(raw Metadata) (Metadata, error) {
	title, err := ValidateText("title", raw.Title)
	if err != nil {
		return Metadata{}, err
	}
	artist, err := ValidateText("artist", raw.Artist)
	if err != nil {
		return Metadata{}, err
	}
	if !validLicense(raw.License) {
		return Metadata{}, dtnerr.Invalid("license must be one of: %s", strings.Join(Licenses, ", "))
	}
	return Metadata{Title: title, Artist: artist, License: raw.License}, nil
}

func validLicense(l string) bool {
	for _, x := range Licenses {
		if l == x {
			return true
		}
	}
	return false
}

// MakeManifest builds the manifest of a track; DurationMS is the sum of the segments.
func MakeManifest(m Metadata, init, original string, segments []Segment) Manifest {
	var total int64
	for _, s := range segments {
		total += s.DurationMS
	}
	return Manifest{
		Title: m.Title, Artist: m.Artist, License: m.License,
		DurationMS: total, Init: init, Original: original,
		Segments: append([]Segment(nil), segments...),
	}
}

// EncodeManifest returns the canonical bytes of a manifest.
func EncodeManifest(m Manifest) []byte {
	segs := make([]any, len(m.Segments))
	for i, s := range m.Segments {
		segs[i] = canon.Object{"duration_ms": s.DurationMS, "id": s.ID}
	}
	return canon.Encode(canon.Object{
		"artist":      m.Artist,
		"duration_ms": m.DurationMS,
		"init":        m.Init,
		"license":     m.License,
		"original":    m.Original,
		"segments":    segs,
		"title":       m.Title,
		"type":        "manifest",
		"version":     FormatVersion,
	})
}

// scopeTrack marks a track-only tombstone. A recording tombstone has no scope
// field, so its bytes are the prototype's, which only knows that kind.
const scopeTrack = "track"

// EncodeTombstone returns the canonical bytes of a tombstone.
func EncodeTombstone(t Tombstone) []byte {
	if t.TrackOnly() {
		return canon.Encode(canon.Object{
			"reason":   t.Reason,
			"scope":    scopeTrack,
			"track_id": t.TrackID,
			"type":     "tombstone",
			"version":  FormatVersion,
		})
	}
	return canon.Encode(canon.Object{
		"original": t.Original,
		"reason":   t.Reason,
		"track_id": t.TrackID,
		"type":     "tombstone",
		"version":  FormatVersion,
	})
}

// Decoded is the result of DecodeObject: at most one of its fields is set.
type Decoded struct {
	Manifest  *Manifest
	Tombstone *Tombstone
}

// DecodeObject recognizes a stored object. It returns a manifest or a
// tombstone only if data is a well-formed one whose bytes are exactly what
// the matching Encode function produces; anything else (audio segments,
// original files, malformed or non-canonical JSON) is opaque data.
func DecodeObject(data []byte) Decoded {
	// Cheap rejection for audio: a JSON object starts with "{".
	if len(data) == 0 || data[0] != '{' || !utf8.Valid(data) {
		return Decoded{}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if dec.Decode(&doc) != nil || dec.More() {
		return Decoded{}
	}
	if v, ok := count(doc["version"]); !ok || v != FormatVersion {
		return Decoded{}
	}
	switch doc["type"] {
	case "manifest":
		if m, ok := decodeManifest(doc); ok && bytes.Equal(EncodeManifest(m), data) {
			return Decoded{Manifest: &m}
		}
	case "tombstone":
		if t, ok := decodeTombstone(doc); ok && bytes.Equal(EncodeTombstone(t), data) {
			return Decoded{Tombstone: &t}
		}
	}
	return Decoded{}
}

// count accepts a JSON integer >= 0 written without fraction or exponent.
func count(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok || strings.ContainsAny(string(n), ".eE") {
		return 0, false
	}
	x, err := strconv.ParseInt(string(n), 10, 64)
	return x, err == nil && x >= 0
}

func text(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && s != "" && charCount(s) <= MaxTextChars && NormalizeText(s) == s
}

func id(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && ids.Valid(s)
}

func hasKeys(doc map[string]any, keys ...string) bool {
	if len(doc) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := doc[k]; !ok {
			return false
		}
	}
	return true
}

func decodeManifest(doc map[string]any) (Manifest, bool) {
	if !hasKeys(doc, "artist", "duration_ms", "init", "license", "original", "segments", "title", "type", "version") {
		return Manifest{}, false
	}
	title, ok1 := text(doc["title"])
	artist, ok2 := text(doc["artist"])
	license, ok3 := doc["license"].(string)
	init, ok4 := id(doc["init"])
	original, ok5 := id(doc["original"])
	duration, ok6 := count(doc["duration_ms"])
	raw, ok7 := doc["segments"].([]any)
	if !(ok1 && ok2 && ok3 && validLicense(license) && ok4 && ok5 && ok6 && ok7) || len(raw) == 0 {
		return Manifest{}, false
	}
	segs := make([]Segment, 0, len(raw))
	var total int64
	for _, item := range raw {
		obj, ok := item.(map[string]any)
		if !ok || !hasKeys(obj, "duration_ms", "id") {
			return Manifest{}, false
		}
		sid, ok1 := id(obj["id"])
		d, ok2 := count(obj["duration_ms"])
		if !ok1 || !ok2 {
			return Manifest{}, false
		}
		segs = append(segs, Segment{ID: sid, DurationMS: d})
		total += d
	}
	if total != duration {
		return Manifest{}, false
	}
	return Manifest{
		Title: title, Artist: artist, License: license, DurationMS: duration,
		Init: init, Original: original, Segments: segs,
	}, true
}

func decodeTombstone(doc map[string]any) (Tombstone, bool) {
	trackID, ok1 := id(doc["track_id"])
	reason, ok2 := text(doc["reason"])
	if !ok1 || !ok2 {
		return Tombstone{}, false
	}
	switch {
	case hasKeys(doc, "original", "reason", "track_id", "type", "version"):
		original, ok := id(doc["original"])
		return Tombstone{TrackID: trackID, Original: original, Reason: reason}, ok
	case hasKeys(doc, "reason", "scope", "track_id", "type", "version"):
		return Tombstone{TrackID: trackID, Reason: reason}, doc["scope"] == scopeTrack
	}
	return Tombstone{}, false
}

// ValidateQuery returns nil if query has at most MaxTextChars characters.
func ValidateQuery(query string) error {
	if !utf8.ValidString(query) {
		return dtnerr.Invalid("query is not valid text")
	}
	if charCount(query) > MaxTextChars {
		return dtnerr.Invalid("query is longer than %d characters", MaxTextChars)
	}
	return nil
}

// fold lowercases and strips accents, so "Canción" and "CANCION" fold the
// same: case folding, compatibility decomposition, then every mark with a
// non-zero combining class removed, as the prototype does.
func fold(s string) string {
	d := norm.NFKD.String(cases.Fold().String(s))
	var b strings.Builder
	for _, r := range d {
		if norm.NFKD.PropertiesString(string(r)).CCC() == 0 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Matches reports whether every word of query appears inside the title or the
// artist, ignoring case and accents. The empty query matches everything. The
// result depends only on the arguments, so every store computes the same answer.
func Matches(m Manifest, query string) bool {
	title, artist := fold(m.Title), fold(m.Artist)
	for _, w := range strings.FieldsFunc(fold(query), isSpace) {
		if !strings.Contains(title, w) && !strings.Contains(artist, w) {
			return false
		}
	}
	return true
}
