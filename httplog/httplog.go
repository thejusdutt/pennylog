// Package httplog makes each net/http request one pennylog request.
package httplog

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"

	"github.com/thejusdutt/pennylog"
)

var errStatus = errors.New("server error")

// Handler starts a pennylog request around next. The id comes from the
// X-Request-Id header or is made up. A status of 500 or more, or a panic,
// keeps every line in quiet mode.
func Handler(w *pennylog.Writer, next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		id := req.Header.Get("X-Request-Id")
		if id == "" || len(id) > 128 {
			b := make([]byte, 16)
			rand.Read(b)
			id = hex.EncodeToString(b)
		}
		ctx, r := w.Request(req.Context(), id)
		s := &status{ResponseWriter: rw}
		done := false
		defer func() {
			var err error
			if !done || s.code >= 500 {
				err = errStatus
			}
			r.End(err)
		}()
		next.ServeHTTP(s, req.WithContext(context.WithValue(ctx, idKey{}, id)))
		done = true
	})
}

type idKey struct{}

// ID returns the request id Handler chose, or "".
func ID(ctx context.Context) string { id, _ := ctx.Value(idKey{}).(string); return id }

type status struct {
	http.ResponseWriter
	code int
}

func (s *status) WriteHeader(c int) {
	if s.code == 0 && c >= 200 {
		s.code = c
	}
	s.ResponseWriter.WriteHeader(c)
}

func (s *status) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = 200
	}
	return s.ResponseWriter.Write(b)
}

// Flush keeps handlers that assert http.Flusher working.
func (s *status) Flush() { http.NewResponseController(s.ResponseWriter).Flush() }

// Hijack keeps handlers that assert http.Hijacker working, such as WebSockets.
func (s *status) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}

// Unwrap lets http.ResponseController reach the original writer.
func (s *status) Unwrap() http.ResponseWriter { return s.ResponseWriter }
