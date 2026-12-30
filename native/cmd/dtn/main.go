// Command dtn uses the system from a terminal or a script (contract § 6):
//
//	dtn upload FILE --title T --artist A --license L
//	dtn search TEXT
//	dtn list
//	dtn withdraw TRACK_ID --reason REASON [--only-track]
//	dtn play TRACK_ID [--headless]
//	dtn panel [--port PORT] [--with NAME]... [--faults SCRIPT] [--headless]
//
// Its exit code (play also exits with 130 when stopped with Ctrl-C) tells how the operation ended: 0 success, 2 Invalid,
// 3 NotFound, 4 Unavailable (an uncertain outcome in upload and withdraw),
// 5 Conflict, 6 Forbidden, and 1 anything else, such as a configuration
// error. Every command accepts --json and -v. The configuration is the DTN_*
// variables; the log goes to DTN_LOG_FILE and never mixes with the output.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mauricio04mh/drop-the-node/native/internal/client"
	"github.com/mauricio04mh/drop-the-node/native/internal/cluster"
	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/logs"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/panel"
	"github.com/mauricio04mh/drop-the-node/native/internal/playback"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

const (
	exitInterrupted = 130

	exitOK    = 0
	exitOther = 1
	exitUsage = 2 // a malformed command is a malformed request
)

var exitCodes = map[dtnerr.Class]int{
	dtnerr.ClassInvalid:     2,
	dtnerr.ClassNotFound:    3,
	dtnerr.ClassUnavailable: 4,
	dtnerr.ClassConflict:    5,
	dtnerr.ClassForbidden:   6,
}

const usage = `usage: dtn [--json] [-v] COMMAND

  upload FILE --title T --artist A --license L   upload a track and print its id
  search TEXT                                    tracks whose title or artist contain every word
  list                                           every visible track
  withdraw TRACK_ID --reason REASON              withdraw a recording for good
           [--only-track]                        only this track, to correct its metadata
  play TRACK_ID [--headless]                     play a track
  panel [--port PORT] [--headless]               a web page on 127.0.0.1 with the stores and the playback
        [--with NAME]...                         also use NAME.crt and NAME.key, next to DTN_TLS_CERT, for
                                                 what their role allows: upload or withdraw
        [--faults SCRIPT]                        buttons that cause faults with SCRIPT: deploy/cluster.sh

  --json   machine-readable output
  -v       also show the log on standard error
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

type command struct {
	name                   string
	args                   []string
	json, verbose          bool
	title, artist, license string
	reason                 string
	onlyTrack, headless    bool
	port                   int
	with                   []string
	faults                 string
}

// parse accepts options before and after the arguments they go with.
func parse(argv []string) (command, error) {
	var c command
	fs := flag.NewFlagSet("dtn", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	common := func(fs *flag.FlagSet) {
		fs.BoolVar(&c.json, "json", c.json, "")
		fs.BoolVar(&c.verbose, "v", c.verbose, "")
		fs.BoolVar(&c.verbose, "verbose", c.verbose, "")
	}
	common(fs)
	if err := fs.Parse(argv); err != nil {
		return c, err
	}
	if fs.NArg() == 0 {
		return c, errors.New("a command is required")
	}
	c.name = fs.Arg(0)
	rest := fs.Args()[1:]

	fs = flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	common(fs)
	min, max := 1, 1 // arguments
	var required []string
	switch c.name {
	case "upload":
		fs.StringVar(&c.title, "title", "", "")
		fs.StringVar(&c.artist, "artist", "", "")
		fs.StringVar(&c.license, "license", "", "")
		required = []string{"title", "artist", "license"}
	case "search":
		min, max = 0, math.MaxInt
	case "list":
		min, max = 0, 0
	case "withdraw":
		fs.StringVar(&c.reason, "reason", "", "")
		fs.BoolVar(&c.onlyTrack, "only-track", false, "")
		required = []string{"reason"}
	case "play":
		fs.BoolVar(&c.headless, "headless", false, "")
	case "panel":
		fs.IntVar(&c.port, "port", 8410, "")
		fs.BoolVar(&c.headless, "headless", !playback.HasSpeakers, "")
		fs.StringVar(&c.faults, "faults", "", "")
		fs.Func("with", "", func(name string) error {
			if name == "" || name != filepath.Base(name) {
				return errors.New("a name, not a path")
			}
			c.with = append(c.with, name)
			return nil
		})
		min, max = 0, 0
	default:
		return c, fmt.Errorf("unknown command %q", c.name)
	}
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return c, err
		}
		left := fs.Args()
		if consumed := len(rest) - len(left); consumed > 0 && rest[consumed-1] == "--" {
			c.args = append(c.args, left...) // everything after -- is an argument
			break
		}
		if len(left) == 0 {
			break
		}
		c.args = append(c.args, left[0])
		rest = left[1:]
	}
	if len(c.args) < min || len(c.args) > max {
		return c, fmt.Errorf("%s: wrong number of arguments", c.name)
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for _, name := range required {
		if !given[name] {
			return c, fmt.Errorf("%s: --%s is required", c.name, name)
		}
	}
	return c, nil
}

func run(ctx context.Context, argv []string, lookup config.Lookup, out, errOut io.Writer) int {
	cmd, err := parse(argv)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, usage)
		return exitOK
	}
	if err != nil {
		fmt.Fprintf(errOut, "dtn: %v\n\n%s", err, usage)
		return exitUsage
	}
	cfg, err := config.LoadClient(lookup)
	if err != nil {
		return report(err, cmd, errOut)
	}
	logOut, closeLog := appendTo(cfg.LogFile, errOut)
	defer closeLog()
	if cmd.verbose {
		logOut = io.MultiWriter(logOut, errOut)
	}
	log := logs.New(logOut).With("node", "client", "pid", os.Getpid())
	log.Info("command", "command", cmd.name, "config", cfg.Values())
	code := exitOK
	var ended exitCode
	if err := execute(ctx, cmd, cfg, log, out, errOut); errors.As(err, &ended) {
		code = int(ended)
	} else if err != nil {
		code = report(err, cmd, errOut)
	}
	log.Info("command done", "command", cmd.name, "exit", code)
	return code
}

// appendTo opens a file for appending, creating its folder. If it cannot, it
// says so and the command goes on without it: losing a record must not
// prevent the operation.
func appendTo(path string, errOut io.Writer) (io.Writer, func()) {
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			return f, func() { f.Close() }
		}
	}
	fmt.Fprintf(errOut, "warning: not recording: %v\n", err)
	return io.Discard, func() {}
}

func execute(ctx context.Context, cmd command, cfg config.Client, log *slog.Logger, out, errOut io.Writer) error {
	if cmd.name == "play" && !cmd.headless && !playback.HasSpeakers {
		return dtnerr.Unavailable("this build has no audio output: build it with -tags portaudio, or use --headless")
	}
	creds, err := identity.Load(cfg.TLS)
	if err != nil {
		return err
	}
	log.Info("identity", "caller", creds.String(), "expires", creds.Expires)
	// The stores refuse it too, and theirs is the refusal that counts. This
	// one saves encoding a whole file for nothing.
	for name, kind := range map[string]store.Kind{"upload": store.KindManifest, "withdraw": store.KindTombstone} {
		if cmd.name == name && !rpc.MayPut(creds.Role, kind) {
			return dtnerr.Forbidden("the role %s may not %s", creds.Role, name)
		}
	}
	m, err := members.Load(cfg.MembersFile)
	if err != nil {
		return &config.Error{Message: "DTN_MEMBERS_FILE: " + err.Error()}
	}
	if err := cfg.CheckMembers(m); err != nil {
		return err
	}
	stores, reachable, err := cluster.Connect(ctx, cfg, m, creds, client.NewOpID(), log)
	if err != nil {
		return err
	}
	defer stores.Close()
	// Without any store nothing can be tried, except a search, which always
	// answers with what it found: nothing, and incomplete.
	if reachable == 0 && cmd.name != "search" && cmd.name != "list" {
		return dtnerr.Unavailable("no store of %s answers: is the system running?", cfg.MembersFile)
	}
	historyOut, closeHistory := appendTo(cfg.HistoryFile, errOut)
	defer closeHistory()
	c := client.New(stores, cfg, log, client.NewHistory(historyOut))

	switch cmd.name {
	case "play":
		return play(ctx, c, cmd, log, out, errOut)
	case "panel":
		return servePanel(ctx, c, cfg, m, creds, cmd, log, out, client.NewHistory(historyOut))
	case "upload":
		id, err := c.Upload(ctx, cmd.args[0], objects.Metadata{Title: cmd.title, Artist: cmd.artist, License: cmd.license})
		if err != nil {
			return err
		}
		if cmd.json {
			return printJSON(out, map[string]string{"track_id": id})
		}
		fmt.Fprintln(out, id)
	case "search", "list":
		result, err := c.Search(ctx, strings.Join(cmd.args, " "))
		if err != nil {
			return err
		}
		if cmd.json {
			return printJSON(out, result)
		}
		printSearch(out, result)
	case "withdraw":
		if err := c.Withdraw(ctx, cmd.args[0], cmd.reason, cmd.onlyTrack); err != nil {
			return err
		}
		if cmd.json {
			return printJSON(out, map[string]string{"withdrawn": cmd.args[0]})
		}
	}
	return nil
}

// servePanel serves the panel until Ctrl-C. It plays with the identity of this
// client; it uploads and withdraws with the first one whose role allows it,
// among this and those of --with.
func servePanel(ctx context.Context, c *client.Client, cfg config.Client, m members.Members, creds *identity.Credentials,
	cmd command, log *slog.Logger, out io.Writer, history *client.History) error {
	var conns []*rpc.Conn
	for _, s := range m.Stores {
		conn, err := rpc.Dial(s.Name, s.Address, rpc.Params{NumStores: cfg.NumStores, Replicas: cfg.Replicas}, creds)
		if err != nil {
			return err
		}
		defer conn.Close()
		conns = append(conns, conn)
	}
	o := panel.Options{
		Client: c, Members: m, Conns: conns, PingLimit: cfg.TimeoutMax, Log: log, MaxUpload: cfg.MaxUploadBytes,
		Output: func() (playback.Output, error) {
			if cmd.headless {
				return &playback.Headless{}, nil
			}
			return playback.NewSpeakers(log)
		},
	}
	allow := func(c *client.Client, role identity.Role) {
		if o.Uploader == nil && rpc.MayPut(role, store.KindManifest) {
			o.Uploader = c
		}
		if o.Curator == nil && rpc.MayPut(role, store.KindTombstone) {
			o.Curator = c
		}
	}
	allow(c, creds.Role)
	for _, name := range cmd.with {
		files := cfg.TLS
		files.Cert = filepath.Join(filepath.Dir(cfg.TLS.Cert), name+".crt")
		files.Key = filepath.Join(filepath.Dir(cfg.TLS.Cert), name+".key")
		other, err := identity.Load(files)
		if err != nil {
			return err
		}
		log.Info("identity", "caller", other.String(), "expires", other.Expires)
		stores, _, err := cluster.Connect(ctx, cfg, m, other, client.NewOpID(), log)
		if err != nil {
			return err
		}
		defer stores.Close()
		allow(client.New(stores, cfg, log, history), other.Role)
	}
	if cmd.faults != "" {
		script, err := exec.LookPath(cmd.faults)
		if err != nil {
			return &config.Error{Message: "--faults: " + err.Error()}
		}
		o.Faults = func(ctx context.Context, args ...string) error {
			said, err := exec.CommandContext(ctx, script, args...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(said)))
			}
			return nil
		}
	}
	p := panel.New(o)
	return p.Serve(ctx, cmd.port, func(url string) {
		log.Info("panel", "url", url, "caller", creds.String())
		fmt.Fprintf(out, "panel: %s (as %s; Ctrl-C ends it)\n", url, creds.String())
	})
}

// exitCode ends the command with a code whose cause was already printed.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// play prints one line per event while the track plays, then the summary.
func play(ctx context.Context, c *client.Client, cmd command, log *slog.Logger, out, errOut io.Writer) error {
	var output playback.Output = &playback.Headless{}
	if !cmd.headless {
		speakers, err := playback.NewSpeakers(log)
		if err != nil {
			return dtnerr.Unavailable("%v", err)
		}
		output = speakers
	}
	session, err := c.OpenPlayback(ctx, cmd.args[0], output)
	if err != nil {
		return err
	}
	session.Subscribe(func(e playback.Event) {
		if cmd.json {
			printJSON(out, e)
		} else {
			fmt.Fprintln(out, e)
		}
	})
	session.Start()
	select {
	case <-ctx.Done():
		session.Stop()
	case <-session.Done():
	}
	s := session.Wait()
	if cmd.json {
		printJSON(out, map[string]any{"summary": s})
	} else {
		fmt.Fprintf(out, "%s: %d/%d segments, %d stalls (%.3f s), %d source switches, by store %v [op %s]\n",
			s.Outcome, s.SegmentsDelivered, s.SegmentsTotal, s.Stalls, s.StallSeconds, s.SourceSwitches, s.SegmentsByStore, s.OpID)
	}
	switch s.Outcome {
	case "finished":
		return nil
	case "stopped":
		return exitCode(exitInterrupted)
	}
	if !cmd.json {
		fmt.Fprintf(errOut, "error: %s: %s [op %s]\n", s.Error, s.Message, s.OpID)
	}
	if code, ok := exitCodes[dtnerr.Class(s.Error)]; ok {
		return exitCode(code)
	}
	return exitCode(exitOther)
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func printSearch(w io.Writer, r client.SearchResult) {
	for _, t := range r.Tracks {
		s := int(math.RoundToEven(t.Duration))
		fmt.Fprintf(w, "%s  %s — %s  (%d:%02d, %s)\n", t.TrackID, t.Artist, t.Title, s/60, s%60, t.License)
	}
	plural := "s"
	if len(r.Tracks) == 1 {
		plural = ""
	}
	if r.Complete {
		fmt.Fprintf(w, "%d track%s · complete result\n", len(r.Tracks), plural)
	} else {
		fmt.Fprintf(w, "%d track%s · INCOMPLETE result: no answer from %s\n", len(r.Tracks), plural, strings.Join(r.Unreachable, ", "))
	}
}

// report prints an error and returns the exit code of its class.
func report(err error, cmd command, w io.Writer) int {
	code, name, message := exitOther, "InternalError", err.Error()
	var opID *string
	var e *dtnerr.Error
	var badConfig *config.Error
	var mismatch *rpc.MismatchError
	switch {
	case errors.As(err, &e):
		name, message = string(e.Class), e.Message
		if e.OpID != "" {
			opID = &e.OpID
		}
		if c, ok := exitCodes[e.Class]; ok {
			code = c
		}
	case errors.As(err, &badConfig), errors.As(err, &mismatch):
		name = "ConfigError"
	}
	if cmd.json {
		printJSON(w, map[string]any{"error": name, "message": message, "op_id": opID})
		return code
	}
	suffix := ""
	if opID != nil {
		suffix = fmt.Sprintf(" [op %s]", *opID)
		// Without an op_id the operation never started: nothing is uncertain.
		if name == string(dtnerr.ClassUnavailable) && (cmd.name == "upload" || cmd.name == "withdraw") {
			suffix += " (uncertain outcome: repeating is safe)"
		}
	}
	fmt.Fprintf(w, "error: %s: %s%s\n", name, message, suffix)
	return code
}
