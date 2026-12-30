// Package panel serves a web page on 127.0.0.1 that shows the stores and the
// playback in progress: which store delivers each segment, and when it changes.
// It is the client: it uses the same library and certificates as dtn, and it
// adds no request of its own. A certificate has one role, so uploading and
// withdrawing go through the client whose role allows it, if there is one. The
// audio plays in this process.
//
// Only this machine can use it: it listens on the loopback interface, refuses
// foreign Host headers, and every order needs the X-DTN-Panel header, which
// another web page cannot send without a permission the panel never gives.
package panel

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/client"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/playback"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
)

//go:embed static
var static embed.FS

const orderHeader = "X-DTN-Panel"

// Options is everything the panel needs.
type Options struct {
	Client    *client.Client
	Uploader  *client.Client // nil: this panel does not upload
	Curator   *client.Client // nil: this panel does not withdraw
	MaxUpload int64          // bytes
	Members   members.Members
	Conns     []*rpc.Conn // one per store, in the order of Members
	Output    func() (playback.Output, error)
	Faults    func(ctx context.Context, args ...string) error // an order of cluster.sh; nil: this panel causes no faults
	PingLimit time.Duration
	Log       *slog.Logger
}

type Panel struct {
	o      Options
	names  []string
	faults *faults

	turn sync.Mutex // one order to play at a time, from the old session's end to the new one's start

	mu      sync.Mutex
	session *playback.Session
	opening context.CancelFunc // of the track being opened, or nil
}

func New(o Options) *Panel {
	p := &Panel{o: o}
	for _, s := range o.Members.Stores {
		p.names = append(p.names, s.Name)
	}
	p.faults = &faults{run: o.Faults, names: p.names, active: map[string][]string{}}
	return p
}

// Serve listens on 127.0.0.1:port until ctx ends; ready gets the address.
func (p *Panel) Serve(ctx context.Context, port int, ready func(url string)) error {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return dtnerr.Unavailable("the panel cannot listen: %v", err)
	}
	srv := &http.Server{Handler: p.Handler(ln.Addr().(*net.TCPAddr).Port), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		p.stop()
		srv.Close()
	}()
	ready(fmt.Sprintf("http://%s", ln.Addr()))
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler serves the page and its API, for a server on port.
func (p *Panel) Handler(port int) http.Handler {
	hosts := map[string]bool{}
	for _, h := range []string{"127.0.0.1", "localhost", "[::1]"} {
		hosts[fmt.Sprintf("%s:%d", h, port)] = true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", p.file("static/index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /panel.js", p.file("static/panel.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /api/tracks", p.api(func(r *http.Request) (any, error) {
		return p.o.Client.Search(r.Context(), r.URL.Query().Get("q"))
	}))
	mux.HandleFunc("GET /api/system", p.api(func(r *http.Request) (any, error) { return p.system(r.Context()), nil }))
	mux.HandleFunc("GET /api/allowed", p.api(func(*http.Request) (any, error) {
		return map[string]any{"upload": p.o.Uploader != nil, "withdraw": p.o.Curator != nil, "faults": p.o.Faults != nil, "licenses": objects.Licenses}, nil
	}))
	mux.HandleFunc("POST /api/upload", p.api(p.upload))
	mux.HandleFunc("POST /api/withdraw", p.api(p.withdraw))
	mux.HandleFunc("POST /api/fault", p.api(p.fault))
	mux.HandleFunc("GET /api/playback", p.api(p.playback))
	mux.HandleFunc("POST /api/play", p.api(p.play))
	mux.HandleFunc("POST /api/stop", p.api(p.stopOrder))
	mux.HandleFunc("POST /api/pause", p.api(func(*http.Request) (any, error) { return p.with(func(s *playback.Session) { s.Pause() }) }))
	mux.HandleFunc("POST /api/resume", p.api(func(*http.Request) (any, error) { return p.with(func(s *playback.Session) { s.Resume() }) }))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		switch ip := net.ParseIP(host); {
		case ip == nil || !ip.IsLoopback():
			send(w, http.StatusForbidden, problem("Forbidden", "the panel only serves this machine", ""))
		case !hosts[r.Host]:
			// A page that points its own name at this machine (DNS rebinding).
			send(w, http.StatusForbidden, problem("Forbidden", "unexpected Host header", ""))
		case r.Method != http.MethodGet && r.Header.Get(orderHeader) == "":
			// No CORS either: a cross-site request with this header never leaves the browser.
			send(w, http.StatusForbidden, problem("Forbidden", "orders need the "+orderHeader+" header", ""))
		default:
			mux.ServeHTTP(w, r)
		}
	})
}

func (p *Panel) file(name, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := static.ReadFile(name)
		headers(w, kind)
		w.Write(body)
	}
}

func (p *Panel) api(f func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := f(r)
		if r.Method != http.MethodGet {
			p.o.Log.Info("panel order", "path", r.URL.Path, "error", err)
		}
		if err == nil {
			send(w, http.StatusOK, v)
			return
		}
		var e *dtnerr.Error
		if !errors.As(err, &e) {
			e = dtnerr.Unavailable("%v", err)
		}
		status, ok := map[dtnerr.Class]int{dtnerr.ClassInvalid: 400, dtnerr.ClassNotFound: 404, dtnerr.ClassConflict: 409,
			dtnerr.ClassForbidden: 403, dtnerr.ClassUnavailable: 503}[e.Class]
		if !ok {
			status = 500
		}
		send(w, status, problem(string(e.Class), e.Message, e.OpID))
	}
}

// ---------------------------------------------------------------------------
// Stores

type storeView struct {
	OK      bool           `json:"ok"`
	Address string         `json:"address"`
	Reply   map[string]any `json:"reply,omitempty"`
	Error   string         `json:"error,omitempty"`
	MS      float64        `json:"ms"`
}

// system pings every store at once, with the same certificate as the rest.
func (p *Panel) system(ctx context.Context) map[string]any {
	views := make([]storeView, len(p.o.Conns))
	var wg sync.WaitGroup
	for i, conn := range p.o.Conns {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, p.o.PingLimit)
			defer cancel()
			begin := time.Now()
			info, err := conn.Ping(ctx, rpc.Call{OpID: "panel-ping", Attempt: 1})
			v := storeView{Address: p.o.Members.Stores[i].Address, MS: float64(time.Since(begin).Microseconds()) / 1000}
			if err != nil {
				v.Error = err.Error()
			} else {
				v.OK = true
				v.Reply = map[string]any{"incarnation": info.Incarnation, "objects": info.Objects}
			}
			views[i] = v
		})
	}
	wg.Wait()
	stores := map[string]storeView{}
	for i, v := range views {
		stores[p.names[i]] = v
	}
	return map[string]any{"stores": stores, "order": p.names, "faults": p.faults.view()}
}

// ---------------------------------------------------------------------------
// Writing

// upload takes the file as the body and the metadata as parameters.
func (p *Panel) upload(r *http.Request) (any, error) {
	if p.o.Uploader == nil {
		return nil, dtnerr.Forbidden("this panel has no certificate that may upload")
	}
	dir, err := os.MkdirTemp("", "dtn-panel-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "upload")
	if err := receive(path, http.MaxBytesReader(nil, r.Body, p.o.MaxUpload)); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return nil, dtnerr.Invalid("the file is larger than %d bytes", large.Limit)
		}
		return nil, dtnerr.Invalid("the file did not arrive whole: %v", err)
	}
	q := r.URL.Query()
	id, err := p.o.Uploader.Upload(r.Context(), path,
		objects.Metadata{Title: q.Get("title"), Artist: q.Get("artist"), License: q.Get("license")})
	if err != nil {
		return nil, err
	}
	return map[string]string{"track_id": id}, nil
}

func receive(path string, body io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, body)
	return errors.Join(err, f.Close())
}

func (p *Panel) withdraw(r *http.Request) (any, error) {
	if p.o.Curator == nil {
		return nil, dtnerr.Forbidden("this panel has no certificate that may withdraw")
	}
	var body struct {
		TrackID   string `json:"track_id"`
		Reason    string `json:"reason"`
		OnlyTrack bool   `json:"only_track"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&body); err != nil {
		return nil, dtnerr.Invalid("the body must be {\"track_id\": ..., \"reason\": ...}")
	}
	if err := p.o.Curator.Withdraw(r.Context(), body.TrackID, body.Reason, body.OnlyTrack); err != nil {
		return nil, err
	}
	return map[string]string{"withdrawn": body.TrackID}, nil
}

// ---------------------------------------------------------------------------
// Playback: one at a time, as in a music player.

// play ends what sounds and opens another track. Opening may take seconds with
// a store that does not answer: a later play or stop takes its place.
func (p *Panel) play(r *http.Request) (any, error) {
	var body struct {
		TrackID string `json:"track_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&body); err != nil {
		return nil, dtnerr.Invalid("the body must be {\"track_id\": ...}")
	}
	superseded := map[string]bool{"superseded": true}
	// The session outlives this request: it ends with stop, or by itself.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	p.mu.Lock()
	if p.opening != nil {
		p.opening()
	}
	p.opening = cancel
	p.mu.Unlock()

	p.turn.Lock()
	defer p.turn.Unlock()
	if ctx.Err() != nil {
		return superseded, nil
	}
	p.mu.Lock()
	old := p.session
	p.mu.Unlock()
	end(old)
	out, err := p.o.Output()
	if err != nil {
		return nil, dtnerr.Unavailable("%v", err)
	}
	s, err := p.o.Client.OpenPlayback(ctx, body.TrackID, out)

	p.mu.Lock()
	if ctx.Err() != nil { // whoever cancelled it already took p.opening
		p.mu.Unlock()
		if err == nil {
			end(s)
		}
		return superseded, nil
	}
	defer p.mu.Unlock()
	p.opening = nil
	if err != nil {
		return nil, err
	}
	p.session = s
	s.Start()
	return map[string]string{"op_id": s.OpID()}, nil
}

// stop ends what sounds and what is being opened, and tells whether there was
// anything.
func (p *Panel) stop() bool {
	p.mu.Lock()
	s, opening := p.session, p.opening
	if opening != nil {
		opening()
		p.opening = nil
	}
	p.mu.Unlock()
	end(s)
	return s != nil || opening != nil
}

func (p *Panel) stopOrder(*http.Request) (any, error) {
	if !p.stop() {
		return nil, dtnerr.NotFound("nothing is playing")
	}
	return map[string]bool{"ok": true}, nil
}

func end(s *playback.Session) {
	if s != nil {
		s.Stop()
		s.Wait()
	}
}

func (p *Panel) with(f func(*playback.Session)) (any, error) {
	p.mu.Lock()
	s := p.session
	p.mu.Unlock()
	if s == nil {
		return nil, dtnerr.NotFound("nothing is playing")
	}
	f(s)
	return map[string]bool{"ok": true}, nil
}

type segmentView struct {
	Index     int     `json:"index"`
	Start     float64 `json:"start"`
	Duration  float64 `json:"duration"`
	Preferred string  `json:"preferred"`
}

// playback is the session, its segments and its events from index since on,
// exactly as dtn play --json prints them.
func (p *Panel) playback(r *http.Request) (any, error) {
	p.mu.Lock()
	s := p.session
	p.mu.Unlock()
	if s == nil {
		return map[string]any{"session": nil, "events": []any{}, "next": 0}, nil
	}
	since, _ := strconv.Atoi(r.URL.Query().Get("since"))
	events := s.Events()
	since = max(0, min(since, len(events)))
	m := s.Manifest()
	var segments []segmentView
	start := 0.0
	for i, seg := range m.Segments {
		d := float64(seg.DurationMS) / 1000
		segments = append(segments, segmentView{i, start, d, placement.Order(seg.ID, p.names)[0]})
		start += d
	}
	st := s.Status()
	var summary any
	if st.State == "finished" || st.State == "failed" || st.State == "stopped" {
		summary = s.Summary()
	}
	return map[string]any{
		"session": map[string]any{
			"op_id": s.OpID(),
			"track": map[string]any{"title": m.Title, "artist": m.Artist, "duration": float64(m.DurationMS) / 1000},
			"status": map[string]any{"state": st.State, "position_seconds": st.Position.Seconds(),
				"buffered_seconds": st.Buffered.Seconds()},
			"segments": segments,
			"summary":  summary,
		},
		"events": events[since:],
		"next":   len(events),
	}, nil
}

// ---------------------------------------------------------------------------

func problem(class, message, opID string) map[string]any {
	var op any
	if opID != "" {
		op = opID
	}
	return map[string]any{"error": class, "message": message, "op_id": op}
}

func headers(w http.ResponseWriter, kind string) {
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'")
}

func send(w http.ResponseWriter, status int, v any) {
	headers(w, "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
