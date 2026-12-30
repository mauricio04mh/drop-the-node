package panel

import (
	"net/http/httptest"
	"testing"
)

func TestOnlyThisMachineGivesOrders(t *testing.T) {
	h := New(Options{}).Handler(8410)
	for _, c := range []struct {
		method, remote, host string
		order                bool
		want                 int
	}{
		{"GET", "127.0.0.1:5000", "127.0.0.1:8410", false, 200},
		{"GET", "[::1]:5000", "localhost:8410", false, 200},
		{"GET", "10.77.0.1:5000", "127.0.0.1:8410", false, 403},    // another machine
		{"GET", "127.0.0.1:5000", "evil.example:8410", false, 403}, // DNS rebinding
		{"POST", "127.0.0.1:5000", "127.0.0.1:8410", false, 403},   // an order without the header
		{"POST", "127.0.0.1:5000", "127.0.0.1:8410", true, 405},    // with it: on to the routes
	} {
		r := httptest.NewRequest(c.method, "/panel.js", nil)
		r.RemoteAddr, r.Host = c.remote, c.host
		if c.order {
			r.Header.Set(orderHeader, "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s from %s to %s (header %v): %d, want %d", c.method, c.remote, c.host, c.order, w.Code, c.want)
		}
		if c.want == 200 && w.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("no Content-Security-Policy")
		}
	}
}
