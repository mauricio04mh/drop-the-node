package objects

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/testvectors"
)

func TestManifestBytesMatchThePrototype(t *testing.T) {
	for _, v := range testvectors.Load(t).Manifests {
		segs := make([]Segment, len(v.Segments))
		for i, s := range v.Segments {
			segs[i] = Segment{ID: s.ID, DurationMS: s.DurationMS}
		}
		m := MakeManifest(Metadata{Title: v.Title, Artist: v.Artist, License: v.License}, v.Init, v.Original, segs)
		got := EncodeManifest(m)
		want := testvectors.Bytes(t, v.Bytes)
		if !bytes.Equal(got, want) {
			t.Errorf("title %q:\n got %s\nwant %s", v.Title, got, want)
		}
		if ids.Of(got) != v.ID {
			t.Errorf("title %q: id %s, want %s", v.Title, ids.Of(got), v.ID)
		}
	}
}

func TestTombstoneBytesMatchThePrototype(t *testing.T) {
	for _, v := range testvectors.Load(t).Tombstones {
		got := EncodeTombstone(Tombstone{TrackID: v.TrackID, Original: v.Original, Reason: v.Reason})
		if want := testvectors.Bytes(t, v.Bytes); !bytes.Equal(got, want) {
			t.Errorf("reason %q:\n got %s\nwant %s", v.Reason, got, want)
		}
	}
}

func TestDecodeAgreesWithThePrototype(t *testing.T) {
	for i, c := range testvectors.Load(t).Decode {
		d := DecodeObject(testvectors.Bytes(t, c.Bytes))
		var got string
		switch {
		case d.Manifest != nil:
			got = "manifest"
		case d.Tombstone != nil:
			got = "tombstone"
		}
		want := ""
		if c.Kind != nil {
			want = *c.Kind
		}
		if got != want {
			t.Errorf("case %d: decoded as %q, want %q", i, got, want)
		}
	}
}

// Texts with surrounding whitespace are encodable but not decodable, in both
// implementations: only normalized text is a valid manifest or tombstone.
func TestDecodeOfEveryVectorAgreesWithThePrototype(t *testing.T) {
	v := testvectors.Load(t)
	for _, m := range v.Manifests {
		d := DecodeObject(testvectors.Bytes(t, m.Bytes))
		if (d.Manifest != nil) != m.Decodes || (d.Manifest != nil && d.Manifest.Title != m.Title) {
			t.Errorf("manifest %q: decoded %v, prototype %v", m.Title, d.Manifest != nil, m.Decodes)
		}
	}
	for _, ts := range v.Tombstones {
		d := DecodeObject(testvectors.Bytes(t, ts.Bytes))
		if (d.Tombstone != nil) != ts.Decodes || (d.Tombstone != nil && d.Tombstone.Reason != ts.Reason) {
			t.Errorf("tombstone %q: decoded %v, prototype %v", ts.Reason, d.Tombstone != nil, ts.Decodes)
		}
	}
}

func TestNormalizeAgreesWithThePrototype(t *testing.T) {
	for _, c := range testvectors.Load(t).Normalize {
		if got := NormalizeText(c.Input); got != c.Output {
			t.Errorf("NormalizeText(%q) = %q, want %q", c.Input, got, c.Output)
		}
	}
}

func TestMatchesAgreesWithThePrototype(t *testing.T) {
	for _, c := range testvectors.Load(t).Matches {
		m := Manifest{Title: c.Title, Artist: c.Artist}
		if got := Matches(m, c.Query); got != c.Matches {
			t.Errorf("Matches(%q, %q, %q) = %v, want %v", c.Title, c.Artist, c.Query, got, c.Matches)
		}
	}
}

func TestValidateMetadata(t *testing.T) {
	ok, err := ValidateMetadata(Metadata{Title: "  Cafe\u0301 ", Artist: "Ana", License: "CC0-1.0"})
	if err != nil || ok.Title != "Café" {
		t.Fatalf("got %+v, %v", ok, err)
	}
	bad := []Metadata{
		{Title: "", Artist: "a", License: "CC0-1.0"},
		{Title: "   ", Artist: "a", License: "CC0-1.0"},
		{Title: strings.Repeat("ñ", MaxTextChars+1), Artist: "a", License: "CC0-1.0"},
		{Title: "t", Artist: "a", License: "MIT"},
		{Title: "\xff", Artist: "a", License: "CC0-1.0"},
	}
	for _, m := range bad {
		if _, err := ValidateMetadata(m); dtnerr.ClassOf(err) != dtnerr.ClassInvalid {
			t.Errorf("ValidateMetadata(%+v) = %v, want Invalid", m, err)
		}
	}
	if _, err := ValidateMetadata(Metadata{Title: strings.Repeat("ñ", MaxTextChars), Artist: "a", License: "CC0-1.0"}); err != nil {
		t.Errorf("200 characters must be accepted: %v", err)
	}
}

func TestDecodeRejectsWrongSums(t *testing.T) {
	m := MakeManifest(Metadata{Title: "t", Artist: "a", License: "CC0-1.0"},
		ids.Of([]byte("i")), ids.Of([]byte("o")), []Segment{{ID: ids.Of([]byte("s")), DurationMS: 5}})
	m.DurationMS = 6
	if d := DecodeObject(EncodeManifest(m)); d.Manifest != nil {
		t.Fatal("a manifest whose duration is not the sum of its segments must not decode")
	}
}

func TestTrackOnlyTombstone(t *testing.T) {
	track, orig := ids.Of([]byte("track")), ids.Of([]byte("orig"))
	want := Tombstone{TrackID: track, Reason: "título mal escrito"}
	data := EncodeTombstone(want)
	if s := `{"reason":"título mal escrito","scope":"track","track_id":"` + track + `","type":"tombstone","version":1}`; string(data) != s {
		t.Fatalf("got %s\nwant %s", data, s)
	}
	if d := DecodeObject(data); d.Tombstone == nil || *d.Tombstone != want {
		t.Fatalf("decoded %+v", d)
	}
	both := `{"original":"` + orig + `","reason":"r","scope":"track","track_id":"` + track + `","type":"tombstone","version":1}`
	for _, bad := range []string{both, strings.Replace(string(data), `"track"`, `"recording"`, 1)} {
		if d := DecodeObject([]byte(bad)); d.Tombstone != nil {
			t.Errorf("decoded as a tombstone: %s", bad)
		}
	}
}

func TestTombstoneScopes(t *testing.T) {
	const a, b, orig, other = "track-a", "track-b", "orig", "other-orig"
	recording := Tombstone{TrackID: a, Original: orig}
	only := Tombstone{TrackID: a}

	if !recording.Withdraws(a, orig) || !recording.Withdraws(b, orig) || recording.Withdraws(b, other) {
		t.Error("a recording tombstone withdraws every track with that original, and no other")
	}
	if !only.Withdraws(a, orig) || only.Withdraws(b, orig) || only.Withdraws(b, "") {
		t.Error("a track-only tombstone withdraws its track and no other")
	}
	for _, c := range []struct {
		t         Tombstone
		onlyTrack bool
		want      bool
	}{{only, true, true}, {only, false, false}, {recording, true, true}, {recording, false, true}} {
		if got := c.t.Covers(a, orig, c.onlyTrack); got != c.want {
			t.Errorf("%+v covers a withdrawal with onlyTrack=%v: %v, want %v", c.t, c.onlyTrack, got, c.want)
		}
	}
}
