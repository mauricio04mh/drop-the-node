// Package config reads the explicit configuration (principle P6).
//
// Every tunable value comes from a DTN_* environment variable with a
// documented default, read here and nowhere else, with one rule for every
// variable: unset or empty keeps the default, anything else must parse and
// pass validation before the process does anything. Components receive a
// config value instead of reading the environment themselves, and log
// Values() when they start, so every run records the exact values it used.
//
// Store holds what a store process needs, Supervisor what the node
// supervisor needs and Client what the client library and dtn need. Every
// error is an *Error, which is outside the contract: fixing it means changing
// the configuration, not retrying the operation.
package config

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/members"
)

// Error is a configuration value that is missing, malformed or inconsistent.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func errorf(format string, args ...any) error {
	return &Error{fmt.Sprintf(format, args...)}
}

// Lookup reads one variable; os.LookupEnv is the real one.
type Lookup func(name string) (string, bool)

// Map turns a map into a Lookup, for tests and tools.
func Map(env map[string]string) Lookup {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

// Cluster is what every process of one system must agree on: S, N and how to
// reach each store. S fixes where each object lives and N how many copies it
// needs, so both are checked against every store at connection time.
type Cluster struct {
	NumStores   int    // S
	Replicas    int    // N
	MembersFile string // logical name -> address of every store
	TLS         TLS
}

// TLS are the files that give a process its identity: see package identity,
// which reads them. Every process that talks to another needs the three.
type TLS struct {
	CA, Cert, Key string
}

// Store is the configuration of one store process.
type Store struct {
	Cluster
	Name                  string // logical name of this store (principle P1)
	DataDir               string
	Concurrency           int // all requests at once
	BackgroundConcurrency int // repair, collection and scrubbing at once
	RepairInterval        time.Duration
	ProbeInterval         time.Duration
	StoreLost             time.Duration
	ScrubInterval         time.Duration
	GCGrace               time.Duration
	MaxUploadBytes        int64 // no object is larger than the largest original
	// How long to wait for another store: a request may take Timeout, plus
	// what its size needs at MinWriteMBps. Nobody waits for this work, so it
	// needs no adaptive timeout.
	Timeout      time.Duration
	MinWriteMBps float64

	values map[string]string
}

// Supervisor is the configuration of a node supervisor.
type Supervisor struct {
	RestartFirst, RestartMax time.Duration

	values map[string]string
}

// Client is the configuration of the client library and of dtn.
type Client struct {
	Cluster
	// HedgeDelay, if not nil, replaces the adaptive hedge delay; 0 always asks
	// two replicas. HedgeMin is the floor of the adaptive one.
	HedgeDelay             *time.Duration
	HedgeMin               time.Duration
	TimeoutMin, TimeoutMax time.Duration
	RetryBudget            float64 // retries and hedges per request, over the last 10 s
	MinWriteMBps           float64
	UploadTimeout          time.Duration
	SearchTimeout          time.Duration
	WithdrawTimeout        time.Duration
	UploadParallelism      int
	SegmentSeconds         int
	AudioBitrate           string
	MaxUploadDuration      time.Duration
	MaxUploadBytes         int64
	Buffer                 time.Duration
	Preroll                time.Duration
	GiveUp                 time.Duration
	ReadAttempt            time.Duration
	RetryFirst, RetryMax   time.Duration
	Resume                 time.Duration
	FFmpeg, FFprobe        string
	LogFile                string
	HistoryFile            string

	values map[string]string
}

// Values returns every variable this configuration read, with the value in
// effect (the default when it was unset), for the startup log line.
func (c Store) Values() map[string]string      { return clone(c.values) }
func (c Supervisor) Values() map[string]string { return clone(c.values) }
func (c Client) Values() map[string]string     { return clone(c.values) }

func clone(m map[string]string) map[string]string { return maps.Clone(m) }

// CheckMembers checks that the member file lists exactly S stores. S is
// configuration in its own right, not a count of whatever the file holds, so
// a file with a store missing or added is a configuration error.
func (c Cluster) CheckMembers(m members.Members) error {
	if n := len(m.Stores); n != c.NumStores {
		return errorf("DTN_NUM_STORES is %d but %s lists %d stores", c.NumStores, c.MembersFile, n)
	}
	return nil
}

// LoadStore builds the configuration of a store process.
func LoadStore(lookup Lookup) (Store, error) {
	r := newReader(lookup)
	c := Store{
		Cluster:               r.cluster(),
		Name:                  r.str("DTN_STORE_NAME", ""),
		DataDir:               r.str("DTN_DATA_DIR", "./data"),
		Concurrency:           r.integer("DTN_STORE_CONCURRENCY", 8),
		BackgroundConcurrency: r.integer("DTN_BACKGROUND_CONCURRENCY", 2),
		RepairInterval:        r.seconds("DTN_REPAIR_INTERVAL_SECONDS", 30),
		ProbeInterval:         r.seconds("DTN_PROBE_INTERVAL_SECONDS", 5),
		StoreLost:             r.seconds("DTN_STORE_LOST_SECONDS", 60),
		ScrubInterval:         r.seconds("DTN_SCRUB_INTERVAL_SECONDS", 3600),
		GCGrace:               r.seconds("DTN_GC_GRACE_SECONDS", 86400),
		MaxUploadBytes:        int64(r.integer("DTN_MAX_UPLOAD_BYTES", 209_715_200)),
		Timeout:               r.millis("DTN_TIMEOUT_MAX_MS", 2000),
		MinWriteMBps:          r.float("DTN_MIN_WRITE_MBPS", 2.5),
	}
	if r.err != nil {
		return Store{}, r.err
	}
	c.values = r.values
	return c, c.validate()
}

func (c Store) validate() error {
	if err := c.Cluster.validate(); err != nil {
		return err
	}
	if c.Name == "" {
		return errorf("DTN_STORE_NAME is required: the logical name of this store")
	}
	if c.Concurrency < 1 {
		return errorf("DTN_STORE_CONCURRENCY must be at least 1")
	}
	// Background work must leave room for reads: a large repair never takes
	// every slot from a playback.
	if c.BackgroundConcurrency < 1 || c.BackgroundConcurrency >= c.Concurrency {
		return errorf("need 1 <= DTN_BACKGROUND_CONCURRENCY < DTN_STORE_CONCURRENCY")
	}
	return positive(map[string]float64{
		"DTN_TIMEOUT_MAX_MS":          c.Timeout.Seconds(),
		"DTN_REPAIR_INTERVAL_SECONDS": c.RepairInterval.Seconds(),
		"DTN_PROBE_INTERVAL_SECONDS":  c.ProbeInterval.Seconds(),
		"DTN_STORE_LOST_SECONDS":      c.StoreLost.Seconds(),
		"DTN_SCRUB_INTERVAL_SECONDS":  c.ScrubInterval.Seconds(),
		"DTN_GC_GRACE_SECONDS":        c.GCGrace.Seconds(),
		"DTN_MAX_UPLOAD_BYTES":        float64(c.MaxUploadBytes),
		"DTN_MIN_WRITE_MBPS":          c.MinWriteMBps,
	})
}

// LoadSupervisor builds the configuration of a node supervisor.
func LoadSupervisor(lookup Lookup) (Supervisor, error) {
	r := newReader(lookup)
	c := Supervisor{
		RestartFirst: r.millis("DTN_RESTART_FIRST_MS", 100),
		RestartMax:   r.millis("DTN_RESTART_MAX_MS", 10000),
	}
	if r.err != nil {
		return Supervisor{}, r.err
	}
	c.values = r.values
	if c.RestartFirst <= 0 || c.RestartFirst > c.RestartMax {
		return c, errorf("need 0 < DTN_RESTART_FIRST_MS <= DTN_RESTART_MAX_MS")
	}
	return c, nil
}

// LoadClient builds the configuration of the client library and of dtn.
func LoadClient(lookup Lookup) (Client, error) {
	r := newReader(lookup)
	c := Client{
		Cluster:           r.cluster(),
		HedgeDelay:        r.optionalMillis("DTN_HEDGE_DELAY_MS"),
		HedgeMin:          r.millis("DTN_HEDGE_MIN_MS", 20),
		TimeoutMin:        r.millis("DTN_TIMEOUT_MIN_MS", 200),
		TimeoutMax:        r.millis("DTN_TIMEOUT_MAX_MS", 2000),
		RetryBudget:       r.float("DTN_RETRY_BUDGET", 0.2),
		MinWriteMBps:      r.float("DTN_MIN_WRITE_MBPS", 2.5),
		UploadTimeout:     r.seconds("DTN_UPLOAD_TIMEOUT_SECONDS", 600),
		SearchTimeout:     r.millis("DTN_SEARCH_TIMEOUT_MS", 2000),
		WithdrawTimeout:   r.seconds("DTN_WITHDRAW_TIMEOUT_SECONDS", 30),
		UploadParallelism: r.integer("DTN_UPLOAD_PARALLELISM", 8),
		SegmentSeconds:    r.integer("DTN_SEGMENT_SECONDS", 2),
		AudioBitrate:      r.str("DTN_AUDIO_BITRATE", "128k"),
		MaxUploadDuration: r.seconds("DTN_MAX_UPLOAD_SECONDS", 1200),
		MaxUploadBytes:    int64(r.integer("DTN_MAX_UPLOAD_BYTES", 209_715_200)),
		Buffer:            r.seconds("DTN_BUFFER_SECONDS", 16),
		Preroll:           r.seconds("DTN_PREROLL_SECONDS", 4),
		GiveUp:            r.seconds("DTN_GIVE_UP_SECONDS", 30),
		ReadAttempt:       r.seconds("DTN_READ_ATTEMPT_SECONDS", 5),
		RetryFirst:        r.millis("DTN_RETRY_FIRST_MS", 100),
		RetryMax:          r.millis("DTN_RETRY_MAX_MS", 2000),
		Resume:            r.seconds("DTN_RESUME_SECONDS", 0.5),
		FFmpeg:            r.str("DTN_FFMPEG", "ffmpeg"),
		FFprobe:           r.str("DTN_FFPROBE", "ffprobe"),
		LogFile:           r.str("DTN_LOG_FILE", "logs/dtn.log"),
		HistoryFile:       r.str("DTN_HISTORY_FILE", "logs/history.jsonl"),
	}
	if r.err != nil {
		return Client{}, r.err
	}
	c.values = r.values
	return c, c.validate()
}

var bitrate = regexp.MustCompile(`^[1-9][0-9]*k$`)

func (c Client) validate() error {
	if err := c.Cluster.validate(); err != nil {
		return err
	}
	if err := checkTimeouts(c.TimeoutMin, c.TimeoutMax); err != nil {
		return err
	}
	if c.HedgeDelay != nil && *c.HedgeDelay < 0 {
		return errorf("DTN_HEDGE_DELAY_MS must not be negative")
	}
	if c.HedgeMin < 0 {
		return errorf("DTN_HEDGE_MIN_MS must not be negative")
	}
	if c.RetryBudget < 0 {
		return errorf("DTN_RETRY_BUDGET must not be negative")
	}
	if err := positive(map[string]float64{
		"DTN_MIN_WRITE_MBPS":           c.MinWriteMBps,
		"DTN_UPLOAD_TIMEOUT_SECONDS":   c.UploadTimeout.Seconds(),
		"DTN_SEARCH_TIMEOUT_MS":        c.SearchTimeout.Seconds(),
		"DTN_WITHDRAW_TIMEOUT_SECONDS": c.WithdrawTimeout.Seconds(),
		"DTN_UPLOAD_PARALLELISM":       float64(c.UploadParallelism),
		"DTN_SEGMENT_SECONDS":          float64(c.SegmentSeconds),
		"DTN_MAX_UPLOAD_SECONDS":       c.MaxUploadDuration.Seconds(),
		"DTN_MAX_UPLOAD_BYTES":         float64(c.MaxUploadBytes),
		"DTN_BUFFER_SECONDS":           c.Buffer.Seconds(),
		"DTN_PREROLL_SECONDS":          c.Preroll.Seconds(),
		"DTN_GIVE_UP_SECONDS":          c.GiveUp.Seconds(),
		"DTN_READ_ATTEMPT_SECONDS":     c.ReadAttempt.Seconds(),
		"DTN_RETRY_FIRST_MS":           c.RetryFirst.Seconds(),
		"DTN_RETRY_MAX_MS":             c.RetryMax.Seconds(),
		"DTN_RESUME_SECONDS":           c.Resume.Seconds(),
	}); err != nil {
		return err
	}
	switch {
	case c.Preroll > c.Buffer:
		return errorf("DTN_PREROLL_SECONDS must not exceed DTN_BUFFER_SECONDS")
	case c.Resume > c.Buffer:
		return errorf("DTN_RESUME_SECONDS must not exceed DTN_BUFFER_SECONDS")
	case c.RetryFirst > c.RetryMax:
		return errorf("DTN_RETRY_FIRST_MS must not exceed DTN_RETRY_MAX_MS")
	case !bitrate.MatchString(c.AudioBitrate):
		return errorf("DTN_AUDIO_BITRATE must look like 128k")
	}
	return nil
}

func (c Cluster) validate() error {
	if c.NumStores < 1 {
		return errorf("DTN_NUM_STORES must be at least 1")
	}
	if c.Replicas < 1 || c.Replicas > c.NumStores {
		return errorf("DTN_REPLICAS must be between 1 and DTN_NUM_STORES")
	}
	set := 0
	for _, f := range []string{c.TLS.CA, c.TLS.Cert, c.TLS.Key} {
		if f != "" {
			set++
		}
	}
	if set != 0 && set != 3 {
		return errorf("DTN_TLS_CA, DTN_TLS_CERT and DTN_TLS_KEY go together: set all three")
	}
	return nil
}

func checkTimeouts(lo, hi time.Duration) error {
	if lo <= 0 || lo > hi {
		return errorf("need 0 < DTN_TIMEOUT_MIN_MS <= DTN_TIMEOUT_MAX_MS")
	}
	return nil
}

// positive reports the first non-positive value, in name order so that the
// message does not depend on map iteration.
func positive(values map[string]float64) error {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if v := values[name]; !(v > 0) {
			return errorf("%s must be positive", name)
		}
	}
	return nil
}

// reader applies the one rule to every variable and remembers the first
// error and the value in effect of each variable.
type reader struct {
	lookup Lookup
	values map[string]string
	err    error
}

func newReader(lookup Lookup) *reader {
	return &reader{lookup: lookup, values: map[string]string{}}
}

// raw returns the trimmed value, or "" when the default applies.
func (r *reader) raw(name string) string {
	v, _ := r.lookup(name)
	return strings.TrimSpace(v)
}

func (r *reader) fail(name, raw string) {
	if r.err == nil {
		r.err = errorf("%s=%q is not a valid value", name, raw)
	}
}

func (r *reader) cluster() Cluster {
	return Cluster{
		NumStores:   r.integer("DTN_NUM_STORES", 5),
		Replicas:    r.integer("DTN_REPLICAS", 3),
		MembersFile: r.str("DTN_MEMBERS_FILE", "members.json"),
		TLS: TLS{
			CA:   r.str("DTN_TLS_CA", ""),
			Cert: r.str("DTN_TLS_CERT", ""),
			Key:  r.str("DTN_TLS_KEY", ""),
		},
	}
}

func (r *reader) str(name, def string) string {
	v := r.raw(name)
	if v == "" {
		v = def
	}
	r.values[name] = v
	return v
}

func (r *reader) integer(name string, def int) int {
	v := r.raw(name)
	if v == "" {
		r.values[name] = strconv.Itoa(def)
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.fail(name, v)
		return def
	}
	r.values[name] = v
	return n
}

func (r *reader) float(name string, def float64) float64 {
	v := r.raw(name)
	if v == "" {
		r.values[name] = strconv.FormatFloat(def, 'g', -1, 64)
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		r.fail(name, v)
		return def
	}
	r.values[name] = v
	return f
}

func (r *reader) seconds(name string, def float64) time.Duration {
	return time.Duration(r.float(name, def) * float64(time.Second))
}

// millis reads a whole number of milliseconds.
func (r *reader) millis(name string, def int) time.Duration {
	return time.Duration(r.integer(name, def)) * time.Millisecond
}

func (r *reader) optionalMillis(name string) *time.Duration {
	v := r.raw(name)
	if v == "" {
		r.values[name] = ""
		return nil
	}
	d := r.millis(name, 0)
	return &d
}
