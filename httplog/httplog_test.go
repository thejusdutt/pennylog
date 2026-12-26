package httplog

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/thejusdutt/pennylog"
)

func TestHandler(t *testing.T) {
	var b bytes.Buffer
	w := pennylog.New(&b, &pennylog.Options{Quiet: true, KeepOneIn: -1})
	log := slog.New(w.Handler(nil))
	h := Handler(w, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		log.InfoContext(r.Context(), "in", "path", r.URL.Path)
		log.InfoContext(r.Context(), "work")
		log.InfoContext(r.Context(), "out", "id", ID(r.Context()))
		switch r.URL.Path {
		case "/fail":
			rw.WriteHeader(503)
		case "/panic":
			panic("x")
		}
	}))
	for path, full := range map[string]bool{"/ok": false, "/fail": true, "/panic": true} {
		b.Reset()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Request-Id", "abc")
		func() {
			defer func() { recover() }()
			h.ServeHTTP(httptest.NewRecorder(), req)
		}()
		out := b.String()
		if strings.Count(out, "\n") != 1 || strings.Contains(out, `"before"`) != full ||
			strings.Contains(out, `"dropped":2`) == full || !strings.Contains(out, `"request_id":"abc"`) {
			t.Errorf("%s: %s", path, out)
		}
	}
}

// WebSocket libraries take the connection over by asserting http.Hijacker.
func TestHijack(t *testing.T) {
	w := pennylog.New(io.Discard, nil)
	srv := httptest.NewServer(Handler(w, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		h, ok := rw.(http.Hijacker)
		if !ok {
			return
		}
		c, _, err := h.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		io.WriteString(c, "HTTP/1.1 418 x\r\nContent-Length: 0\r\n\r\n")
	})))
	defer srv.Close()
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 418 {
		t.Fatal(res.Status)
	}
}
