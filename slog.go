package pennylog

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// Handler returns a slog.Handler that writes JSON through w. Time and message
// are named "timestamp" and "message", the names Lambda's JSON log format and
// Datadog look for. o may be nil. If o sets no level, AWS_LAMBDA_LOG_LEVEL is
// used when present.
func (w *Writer) Handler(o *slog.HandlerOptions) slog.Handler {
	var ho slog.HandlerOptions
	if o != nil {
		ho = *o
	}
	if ho.Level == nil {
		ho.Level = envLevel()
	}
	user := ho.ReplaceAttr
	ho.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 {
			switch a.Key {
			case slog.TimeKey:
				if a.Value.Kind() == slog.KindTime {
					a.Key = "timestamp"
				}
			case slog.MessageKey:
				a.Key = "message"
			}
		}
		if user != nil {
			a = user(groups, a)
		}
		return a
	}
	return newHandler(w, &ho, nil)
}

func envLevel() slog.Level {
	switch strings.ToUpper(os.Getenv("AWS_LAMBDA_LOG_LEVEL")) {
	case "TRACE", "DEBUG":
		return slog.LevelDebug
	case "WARN":
		return slog.LevelWarn
	case "ERROR", "FATAL":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// sink receives the one Write a JSONHandler makes per record.
type sink struct {
	h     slog.Handler
	w     *Writer
	r     *Request
	level slog.Level
}

func (s *sink) Write(p []byte) (int, error) {
	n := len(p)
	b := make([]byte, n-1)
	copy(b, p)
	l, ok := parseLine(b, true)
	if s.r != nil {
		l.addFields(s.r.attrs)
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	s.w.add(s.r, &l, ok, s.level)
	return n, s.w.takeErr()
}

// addFields appends the fields the line does not have yet.
func (l *line) addFields(fs []field) {
	for _, f := range fs {
		if len(l.fields) == 0 || l.find(f.key, 0) != nil {
			continue
		}
		b := append(l.raw[:len(l.raw)-1:len(l.raw)-1], ',')
		l.raw = append(bytes.TrimSuffix(appendField(b, f.key, f.val), []byte(",")), '}')
		l.fields = append(l.fields, f)
	}
}

func encodeAttrs(as []slog.Attr) []field {
	if len(as) == 0 {
		return nil
	}
	var b bytes.Buffer
	h := slog.NewJSONHandler(&b, &slog.HandlerOptions{ReplaceAttr: func(g []string, a slog.Attr) slog.Attr {
		if len(g) == 0 && (a.Key == slog.LevelKey || a.Key == slog.MessageKey) {
			return slog.Attr{}
		}
		return a
	}})
	rec := slog.NewRecord(time.Time{}, 0, "", 0)
	rec.AddAttrs(as...)
	h.Handle(context.Background(), rec)
	fs, _ := members(bytes.TrimSpace(b.Bytes()), nil)
	return fs
}

// handler keeps a pool of JSONHandlers, each with its own sink. A call has
// one to itself, so a LogValuer may log and calls do not wait on each other.
type handler struct {
	w    *Writer
	o    *slog.HandlerOptions
	with []func(slog.Handler) slog.Handler
	pool sync.Pool
}

func newHandler(w *Writer, o *slog.HandlerOptions, with []func(slog.Handler) slog.Handler) *handler {
	h := &handler{w: w, o: o, with: with}
	h.pool.New = func() any {
		s := &sink{w: w}
		s.h = slog.NewJSONHandler(s, o)
		for _, f := range with {
			s.h = f(s.h)
		}
		return s
	}
	return h
}

func (h *handler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.o.Level.Level() }

func (h *handler) Handle(ctx context.Context, rec slog.Record) error {
	r := FromContext(ctx)
	if r == nil || r.w != h.w {
		h.w.mu.Lock()
		r = h.w.single()
		h.w.mu.Unlock()
	}
	if rec.Level < slog.LevelError && strings.HasPrefix(rec.Message, `{"errorMessage":`) {
		// aws-lambda-go reports handler errors and panics through the log
		// package, which slog.SetDefault turns into INFO records.
		rec.Level = slog.LevelError
	}
	s := h.pool.Get().(*sink)
	s.r, s.level = r, rec.Level
	err := s.h.Handle(ctx, rec)
	s.r = nil
	h.pool.Put(s)
	return err
}

func (h *handler) derive(f func(slog.Handler) slog.Handler) slog.Handler {
	return newHandler(h.w, h.o, append(h.with[:len(h.with):len(h.with)], f))
}

func (h *handler) WithAttrs(a []slog.Attr) slog.Handler {
	if len(a) == 0 {
		return h
	}
	return h.derive(func(x slog.Handler) slog.Handler { return x.WithAttrs(a) })
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.derive(func(x slog.Handler) slog.Handler { return x.WithGroup(name) })
}
