// Package media checks uploaded audio and re-encodes it into segments, by
// running ffmpeg and ffprobe.
//
// The first audio stream becomes Opus in fragmented MP4: one initialization
// segment plus audio segments that can be decoded on their own. The same file
// with the same settings and the same ffmpeg version gives the same bytes, so
// repeating an upload gives the same identifiers, here and in the prototype:
// the arguments must stay the same in both.
package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
)

// Tools runs the two programs.
type Tools struct{ FFmpeg, FFprobe string }

// Limits are the largest upload accepted.
type Limits struct {
	Duration time.Duration
	Bytes    int64
}

// Settings change the encoded bytes, and therefore the identifiers.
type Settings struct {
	SegmentSeconds int
	Bitrate        string
}

// Segment is one encoded audio segment.
type Segment struct {
	Data       []byte
	DurationMS int64
}

// Encoded is the result of re-encoding a file.
type Encoded struct {
	Init     []byte
	Segments []Segment
}

// Version is the first line of ffmpeg -version. It is part of the
// configuration: another version may give other bytes for the same file.
func (t Tools) Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := command(ctx, "", t.FFmpeg, "-version").Output()
	if err != nil {
		return "", dtnerr.Unavailable("ffmpeg is not usable: %v", err)
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line), nil
}

func command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second // do not wait forever for its output once killed
	return cmd
}

// failure tells a program that could not run, or ran out of time, from one
// that ran and rejected the file, for which it returns nil.
func failure(ctx context.Context, err error, name, doing string) error {
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return dtnerr.Unavailable("%s did not finish: %v", doing, ctx.Err())
	case err != nil && !errors.As(err, &exit):
		return dtnerr.Unavailable("%s is not usable: %v", name, err)
	}
	return nil
}

// Check returns the duration of the audio in path. Invalid if the file is too
// large, is not audio or lasts too long.
func (t Tools) Check(ctx context.Context, path string, limits Limits) (time.Duration, error) {
	// Absolute: a relative name starting with "-" would be read as an option,
	// and one with ":" as a protocol.
	path, err := filepath.Abs(path)
	if err != nil {
		return 0, dtnerr.Invalid("cannot read %s: %v", path, err)
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return 0, dtnerr.Invalid("cannot read %s: %v", path, err)
	case info.Size() > limits.Bytes:
		return 0, dtnerr.Invalid("file is %d bytes, more than the limit of %d", info.Size(), limits.Bytes)
	case info.Size() == 0:
		return 0, dtnerr.Invalid("file is empty")
	}
	out, err := command(ctx, "", t.FFprobe, "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_type,duration:format=duration", "-of", "json", path).Output()
	if f := failure(ctx, err, "ffprobe", "probing the file"); f != nil {
		return 0, f
	}
	var doc struct {
		Streams []struct{ Duration string }
		Format  struct{ Duration string }
	}
	if err != nil || json.Unmarshal(out, &doc) != nil || len(doc.Streams) == 0 {
		return 0, dtnerr.Invalid("file is not decodable audio")
	}
	// Some containers only state the duration of the stream, not of the file.
	seconds, err := strconv.ParseFloat(doc.Format.Duration, 64)
	if err != nil {
		seconds, err = strconv.ParseFloat(doc.Streams[0].Duration, 64)
	}
	if err != nil || !(seconds > 0) {
		return 0, dtnerr.Invalid("cannot determine the duration of the audio")
	}
	if seconds > limits.Duration.Seconds() {
		return 0, dtnerr.Invalid("audio lasts %.0f s, more than the limit of %.0f s", seconds, limits.Duration.Seconds())
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// Encode re-encodes path. Only the audio is kept: cover art, other streams,
// metadata and chapters are dropped, and ffmpeg writes no version strings, so
// the result depends only on the audio and the settings. Invalid if ffmpeg
// cannot decode the file.
func (t Tools) Encode(ctx context.Context, path string, s Settings) (Encoded, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return Encoded{}, dtnerr.Invalid("cannot read %s: %v", path, err)
	}
	tmp, err := os.MkdirTemp("", "dtn-encode-")
	if err != nil {
		return Encoded{}, dtnerr.Unavailable("no space to encode: %v", err)
	}
	defer os.RemoveAll(tmp)
	cmd := command(ctx, tmp, t.FFmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-i", path,
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-map_metadata", "-1", "-map_chapters", "-1",
		"-c:a", "libopus", "-b:a", s.Bitrate, "-ar", "48000", "-ac", "2",
		"-fflags", "+bitexact", "-flags:a", "+bitexact",
		"-f", "hls", "-hls_time", strconv.Itoa(s.SegmentSeconds),
		"-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_playlist_type", "vod", "-hls_segment_filename", "seg%05d.m4s",
		"list.m3u8")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	if f := failure(ctx, err, "ffmpeg", "re-encoding"); f != nil {
		return Encoded{}, f
	}
	if err != nil {
		msg := strings.ToValidUTF8(strings.TrimSpace(stderr.String()), "?")
		return Encoded{}, dtnerr.Invalid("ffmpeg could not re-encode the file: %s", msg[max(0, len(msg)-300):])
	}
	playlist, err := os.ReadFile(filepath.Join(tmp, "list.m3u8"))
	if err != nil {
		return Encoded{}, dtnerr.Invalid("re-encoding produced no audio")
	}
	entries := parsePlaylist(string(playlist))
	out := Encoded{}
	if out.Init, err = os.ReadFile(filepath.Join(tmp, "init.mp4")); err != nil || len(entries) == 0 {
		return Encoded{}, dtnerr.Invalid("re-encoding produced no audio")
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(tmp, filepath.Base(e.name)))
		if err != nil {
			return Encoded{}, dtnerr.Unavailable("reading the encoded audio: %v", err)
		}
		out.Segments = append(out.Segments, Segment{Data: data, DurationMS: e.ms})
	}
	return out, nil
}

type entry struct {
	name string
	ms   int64
}

var extinf = regexp.MustCompile(`^#EXTINF:([0-9.]+),`)

// parsePlaylist returns the segment files in playback order with their
// durations, rounded to milliseconds as the prototype does.
func parsePlaylist(text string) []entry {
	var out []entry
	ms := int64(-1)
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if m := extinf.FindStringSubmatch(line); m != nil {
			if seconds, err := strconv.ParseFloat(m[1], 64); err == nil {
				ms = int64(math.RoundToEven(seconds * 1000))
			}
		} else if line != "" && line[0] != '#' && ms >= 0 {
			out = append(out, entry{line, ms})
			ms = -1
		}
	}
	return out
}
