// Package pennylog reduces AWS CloudWatch Logs and Datadog costs. It is a
// log/slog handler, an io.Writer for other loggers and an AWS Lambda wrapper
// that sends fewer bytes and fewer events, while every line it writes stays
// plain JSON that can be read where it lands.
//
// Lines below WARN that belong to one request or Lambda invocation become one
// event: the last line as usual, with the earlier ones in a "before" array.
// WARN and above are written at once as their own unchanged lines.
package pennylog

import (
	"bytes"
	"context"
	"errors"
	"hash/fnv"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"
)

// Options configures a Writer. The zero value groups lines and drops nothing.
type Options struct {
	// PlainLevel and above are written at once, unchanged. Default WARN.
	PlainLevel slog.Leveler

	// GroupBy names fields, in order of preference, that identify the request
	// of a line written without a request in its context, for example
	// "request_id". Lines with none of them are written as they come.
	GroupBy []string

	// MaxBytes limits one event. Default 200 KB in Lambda, 15 KB elsewhere,
	// because containerd and Docker split longer lines at 16 KB.
	MaxBytes int
	// MaxAge limits how long a line is held back. Default 5 s. In Lambda the
	// end of the invocation comes first.
	MaxAge time.Duration

	// Quiet replaces the lines of a successful request with one summary line.
	// A request that logs at PlainLevel or above, fails, panics, comes near
	// its deadline or takes Slow or longer keeps all its lines.
	Quiet bool
	// KeepOneIn keeps every line of about one in N successful requests.
	// Default 100; negative keeps none.
	KeepOneIn int
	// Slow is the duration from which a request counts as slow. Default 1 s.
	Slow time.Duration
	// Keep names fields copied from dropped lines into the summary.
	// Default: method, path, route, user_id.
	Keep []string

	// Collapse folds consecutive lines of a request that differ only in time
	// into one with a "repeat" count.
	Collapse bool
	// MaxValue cuts longer field values to about this many bytes and notes
	// the original size. 0 means no limit.
	MaxValue int
	// TimeDigits cuts the fraction of timestamps, 3 for milliseconds.
	// 0 leaves them alone.
	TimeDigits int
	// Drop names top-level fields to remove.
	Drop []string

	// BytesPerMinute caps output. Lines below PlainLevel over the cap are
	// dropped and counted. 0 means no cap.
	BytesPerMinute int

	// Attrs returns fields for every line logged through the slog handler
	// within a request, such as the request id.
	Attrs func(context.Context) []slog.Attr

	// DeadlineMargin is how long before the context deadline a Lambda
	// invocation writes everything it holds. Default 200 ms.
	DeadlineMargin time.Duration
}

// Stats counts what went in and out.
type Stats struct {
	LinesIn, LinesDropped, EventsOut int64
	BytesIn, BytesOut                int64
}

// Writer groups lines and writes events to an io.Writer. It is safe for
// concurrent use.
type Writer struct {
	mu     sync.Mutex
	out    io.Writer
	o      Options
	lambda bool
	stats  Stats
	err    error

	part    []byte     // unfinished line from Write
	running []*Request // Lambda invocations
	open    map[*Request]struct{}
	byKey   map[string]*Request
	timer   *time.Timer
	timed   bool // timer is running

	winStart time.Time
	winBytes int
	winDrop  int64
	buf      []byte
	closed   bool
}

// New returns a Writer. o may be nil.
func New(out io.Writer, o *Options) *Writer {
	w := &Writer{out: out, open: map[*Request]struct{}{}, byKey: map[string]*Request{}}
	w.lambda = os.Getenv("AWS_LAMBDA_RUNTIME_API") != ""
	if o != nil {
		w.o = *o
	}
	if w.o.PlainLevel == nil {
		w.o.PlainLevel = slog.LevelWarn
	}
	if w.o.MaxBytes <= 0 {
		w.o.MaxBytes = 15 << 10
		if w.lambda {
			w.o.MaxBytes = 200 << 10
		}
	}
	if w.o.MaxAge <= 0 {
		w.o.MaxAge = 5 * time.Second
	}
	if w.o.KeepOneIn == 0 {
		w.o.KeepOneIn = 100
	}
	if w.o.Slow <= 0 {
		w.o.Slow = time.Second
	}
	if w.o.Keep == nil {
		w.o.Keep = []string{"method", "path", "route", "user_id"}
	}
	if w.o.DeadlineMargin <= 0 {
		w.o.DeadlineMargin = 200 * time.Millisecond
	}
	return w
}

// Request collects the lines of one request.
type Request struct {
	w       *Writer
	id      string
	key     string  // set for groups found through GroupBy
	attrs   []field // extra fields for lines from the slog handler
	start   time.Time
	firstTS int64
	lastTS  int64
	lines   []line
	size    int
	since   time.Time // when the oldest held line arrived
	full    bool      // keep everything: failed, slow or sampled
	direct  bool      // stop holding lines back
	ended   bool
}

type ctxKey struct{}

// Request starts a request and returns a context that carries it. id decides
// which requests KeepOneIn keeps; it may be empty. Unless Options.Attrs is
// set, slog lines of the request get it as "request_id".
func (w *Writer) Request(ctx context.Context, id string) (context.Context, *Request) {
	r := &Request{w: w, id: id, start: time.Now()}
	if w.o.Attrs == nil && id != "" {
		r.attrs = encodeAttrs([]slog.Attr{slog.String("request_id", id)})
	} else if w.o.Attrs != nil {
		r.attrs = encodeAttrs(w.o.Attrs(ctx))
		if id == "" && len(r.attrs) > 0 {
			r.id = string(r.attrs[0].val)
		}
	}
	w.mu.Lock()
	w.open[r] = struct{}{}
	w.mu.Unlock()
	return context.WithValue(ctx, ctxKey{}, r), r
}

// FromContext returns the request in ctx, or nil.
func FromContext(ctx context.Context) *Request {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(ctxKey{}).(*Request)
	return r
}

// End writes what the request still holds. A non-nil err marks it failed.
func (r *Request) End(err error) {
	w := r.w
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.ended {
		return
	}
	if err != nil {
		r.full = true
	}
	w.finish(r)
	r.ended = true
	delete(w.open, r)
}

// Fail keeps every line of the request in quiet mode.
func (r *Request) Fail() {
	r.w.mu.Lock()
	r.full = true
	r.w.mu.Unlock()
}

// Write adds log lines to the request, for loggers that write to an
// io.Writer. p must end at a line end.
func (r *Request) Write(p []byte) (int, error) {
	r.w.mu.Lock()
	defer r.w.mu.Unlock()
	for q := p; len(q) > 0; {
		var l []byte
		l, q, _ = bytes.Cut(q, []byte("\n"))
		r.w.raw(r, l)
	}
	return len(p), r.w.takeErr()
}

// maxPart limits an unfinished line. A program that writes no line ends, such
// as a progress bar, would otherwise fill the memory.
const maxPart = 16 << 20

// Write takes newline-terminated log lines from any logger. An unfinished
// last line is held until the rest arrives or Close, or until it reaches
// 16 MB.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for q := p; len(q) > 0; {
		i := bytes.IndexByte(q, '\n')
		if i < 0 {
			w.part = append(w.part, q...)
			if len(w.part) >= maxPart {
				w.raw(w.single(), w.part)
				w.part = nil
			}
			break
		}
		l := q[:i]
		if len(w.part) > 0 {
			w.part = append(w.part, l...)
			l = w.part
		}
		w.raw(w.single(), l)
		w.part = w.part[:0]
		q = q[i+1:]
	}
	return len(p), w.takeErr()
}

// single returns the running Lambda invocation when there is exactly one, the
// only case in which a line without a context can be placed for certain.
func (w *Writer) single() *Request {
	if len(w.running) == 1 {
		return w.running[0]
	}
	return nil
}

func (w *Writer) takeErr() error {
	err := w.err
	w.err = nil
	return err
}

// raw handles a line of unknown origin. l is only valid during the call.
func (w *Writer) raw(r *Request, l []byte) {
	l = bytes.Clone(l)
	ln, ok := parseLine(l, false)
	w.add(r, &ln, ok, levelOf(&ln, ok))
}

var emf = []byte(`"_aws"`)

func (w *Writer) add(r *Request, l *line, ok bool, level slog.Level) {
	w.stats.LinesIn++
	w.stats.BytesIn += int64(len(l.raw)) + 1
	plain := level >= w.o.PlainLevel.Level()
	if r == nil && ok && (!w.lambda || len(w.running) > 0) {
		r = w.keyed(l, plain)
	}
	if bytes.Contains(l.raw, emf) {
		w.emit(l.raw, 1, true)
		return
	}
	if plain {
		if r != nil {
			r.full = true
			w.flush(r)
			if r.key != "" {
				delete(w.byKey, r.key)
			}
		}
		w.emit(l.raw, 1, true)
		return
	}
	if ok && w.o.trim(l) {
		l.raw = l.render(nil)
	}
	if r == nil || r.ended || r.direct || w.closed {
		w.emit(l.raw, 1, false)
		return
	}
	if !ok || len(l.raw) > w.o.MaxBytes/2 {
		w.flush(r)
		w.emit(l.raw, 1, false)
		return
	}
	w.hold(r, l)
}

// keyed finds the group of a line by its fields.
func (w *Writer) keyed(l *line, plain bool) *Request {
	for _, k := range w.o.GroupBy {
		v := l.find([]byte(k), 0)
		if len(v) == 0 || string(v) == `""` || string(v) == "null" {
			continue
		}
		id := k + "=" + string(v)
		r := w.byKey[id]
		if r == nil && !plain {
			if len(w.byKey) >= 4096 {
				w.flushAll()
			}
			r = &Request{w: w, id: id, key: id, start: time.Now(), full: true}
			w.byKey[id] = r
		}
		return r
	}
	return nil
}

func (w *Writer) hold(r *Request, l *line) {
	if n := len(r.lines); n > 0 {
		p := &r.lines[n-1]
		// One event names its time, level and message keys once.
		if (p.t < 0) != (l.t < 0) || (p.l < 0) != (l.l < 0) || !sameKey(p, p.t, l, l.t) || !sameKey(p, p.l, l, l.l) || !sameKey(p, p.m, l, l.m) ||
			r.size+len(l.raw) > w.o.MaxBytes ||
			l.t >= 0 && l.ts-r.lines[0].ts > int64(w.o.MaxAge) {
			w.flush(r)
		} else if w.o.Collapse && len(l.raw) >= 40 && sameFields(p, l) { // shorter lines would grow
			p.repeat++
			if l.t >= 0 {
				r.lastTS = l.ts
			}
			return
		}
	}
	if len(r.lines) == 0 {
		r.since = time.Now()
		w.arm()
	}
	if l.t >= 0 {
		if r.firstTS == 0 {
			r.firstTS = l.ts
		}
		r.lastTS = l.ts
	}
	r.lines = append(r.lines, *l)
	r.size += len(l.raw)
}

func sameKey(a *line, i int, b *line, j int) bool {
	return i < 0 || j < 0 || bytes.Equal(a.fields[i].key, b.fields[j].key)
}

// count is how many original lines ls stands for.
func count(ls []line) (n int) {
	for i := range ls {
		n += 1 + ls[i].repeat
	}
	return
}

// flush writes the held lines of r in full.
func (w *Writer) flush(r *Request) {
	ls := r.lines
	if len(ls) == 0 {
		return
	}
	r.lines, r.size = nil, 0
	raw := len(ls) - 1
	folded := false
	for i := range ls {
		raw += len(ls[i].raw)
		folded = folded || ls[i].repeat > 0
	}
	if len(ls) > 1 || folded {
		w.buf = w.o.renderGroup(w.buf[:0], ls)
		if len(ls) == 1 { // one folded line: no empty array
			w.buf = append(bytes.TrimSuffix(w.buf, []byte(`,"before":]}`)), '}')
		}
		if len(w.buf) < raw || folded {
			w.emit(w.buf, count(ls), false)
			return
		}
	}
	for i := range ls {
		w.emit(ls[i].raw, 1, false)
	}
}

// finish ends a request: a summary in quiet mode, everything otherwise.
func (w *Writer) finish(r *Request) {
	n := count(r.lines)
	if !w.o.Quiet || r.full || r.key != "" || n < 2 || w.sampled(r) {
		w.flush(r)
		return
	}
	took := time.Since(r.start).Nanoseconds()
	took = max(took, r.lastTS-r.firstTS)
	if took >= int64(w.o.Slow) {
		w.flush(r)
		return
	}
	w.buf = w.o.renderSummary(w.buf[:0], r.lines, n-1, took)
	raw := len(r.lines) - 1
	for i := range r.lines {
		raw += len(r.lines[i].raw)
	}
	if len(w.buf) >= raw {
		w.flush(r)
		return
	}
	r.lines, r.size = nil, 0
	if w.emit(w.buf, n, false) {
		w.stats.LinesDropped += int64(n - 1)
	}
}

func (w *Writer) sampled(r *Request) bool {
	if w.o.KeepOneIn < 0 {
		return false
	}
	h := fnv.New64a()
	if r.id != "" {
		io.WriteString(h, r.id)
	} else {
		io.WriteString(h, strconv.FormatInt(r.start.UnixNano(), 10))
	}
	x := h.Sum64()
	x ^= x >> 32 // FNV's low bits alone are weak for short ids
	return x%uint64(w.o.KeepOneIn) == 0
}

// emit writes one event standing for n lines, unless the budget is spent.
func (w *Writer) emit(b []byte, n int, keep bool) bool {
	if w.o.BytesPerMinute > 0 && !w.budget(len(b)+1, n, keep) {
		return false
	}
	w.write(b)
	return true
}

func (w *Writer) write(b []byte) {
	w.stats.EventsOut++
	w.stats.BytesOut += int64(len(b)) + 1
	b = append(b[:len(b):len(b)], '\n') // one Write call per line
	if _, err := w.out.Write(b); err != nil && w.err == nil {
		w.err = err
	}
}

func (w *Writer) budget(size, n int, keep bool) bool {
	now := time.Now()
	if now.Sub(w.winStart) >= time.Minute {
		w.report()
		w.winStart, w.winBytes = now, 0
	}
	if !keep && w.winBytes+size > w.o.BytesPerMinute {
		w.winDrop += int64(n)
		w.stats.LinesDropped += int64(n)
		w.arm()
		return false
	}
	w.winBytes += size
	return true
}

// report writes how many lines the budget dropped since the last report.
func (w *Writer) report() {
	if w.winDrop == 0 {
		return
	}
	b := time.Now().UTC().AppendFormat([]byte(`{"timestamp":"`), "2006-01-02T15:04:05.000Z07:00")
	b = append(b, `","level":"INFO","message":"pennylog: over the byte budget, lines dropped","dropped":`...)
	b = strconv.AppendInt(b, w.winDrop, 10)
	w.winDrop = 0
	w.write(append(b, '}'))
}

// arm starts the timer that writes lines held for MaxAge.
func (w *Writer) arm() {
	if w.timed || w.closed {
		return
	}
	w.timed = true
	w.timer = time.AfterFunc(w.o.MaxAge/2, w.tick)
}

func (w *Writer) tick() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.timed = false
	if w.closed {
		return
	}
	held := false
	old := time.Now().Add(-w.o.MaxAge / 2)
	check := func(r *Request) {
		if len(r.lines) > 0 && !r.since.After(old) {
			w.flush(r)
		}
		if len(r.lines) > 0 {
			held = true
		} else if r.key != "" {
			delete(w.byKey, r.key)
		}
	}
	for r := range w.open {
		check(r)
	}
	for _, r := range w.byKey {
		check(r)
	}
	if w.winDrop > 0 {
		if time.Since(w.winStart) >= time.Minute {
			w.report()
		} else {
			held = true
		}
	}
	if held {
		w.arm()
	}
}

func (w *Writer) flushAll() {
	for r := range w.open {
		w.flush(r)
	}
	for k, r := range w.byKey {
		w.flush(r)
		delete(w.byKey, k)
	}
}

// Flush writes everything held back, in full.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushAll()
	return w.takeErr()
}

// Close flushes, including an unfinished last line, and stops the timer.
// Lines written later go out unchanged.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("pennylog: already closed")
	}
	if len(w.part) > 0 {
		w.raw(w.single(), w.part)
		w.part = nil
	}
	w.flushAll()
	w.report()
	w.closed = true
	if w.timer != nil {
		w.timer.Stop()
	}
	return w.takeErr()
}

// Stats returns the counts so far.
func (w *Writer) Stats() Stats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stats
}
