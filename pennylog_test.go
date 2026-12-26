package pennylog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := strings.TrimSuffix(b.b.String(), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func obj(t *testing.T, s string) map[string]any {
	t.Helper()
	m := map[string]any{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return m
}

func setup(o *Options) (*buffer, *Writer, *slog.Logger) {
	b := &buffer{}
	w := New(b, o)
	return b, w, slog.New(w.Handler(&slog.HandlerOptions{Level: slog.LevelDebug}))
}

func reqID(ctx context.Context) []slog.Attr { return []slog.Attr{slog.String("request_id", "r-1")} }

func TestGroup(t *testing.T) {
	b, w, log := setup(&Options{Attrs: reqID})
	ctx, r := w.Request(context.Background(), "")
	log.InfoContext(ctx, "start", "path", "/a")
	log.DebugContext(ctx, "cache", "hit", true)
	log.InfoContext(ctx, "done", "status", 200)
	if len(b.lines()) != 0 {
		t.Fatal("wrote before the end")
	}
	r.End(nil)
	ls := b.lines()
	if len(ls) != 1 {
		t.Fatal(ls)
	}
	m := obj(t, ls[0])
	bf := m["before"].([]any)
	if m["message"] != "done" || m["status"] != 200.0 || m["request_id"] != "r-1" || len(bf) != 2 {
		t.Fatal(ls[0])
	}
	if x := bf[1].(map[string]any); x["level"] != "DEBUG" || x["msg"] != "cache" || x["request_id"] != nil {
		t.Fatal(ls[0])
	}
}

func TestWarnIsPlainAndOrdered(t *testing.T) {
	b, w, log := setup(&Options{Attrs: reqID, Quiet: true})
	ctx, r := w.Request(context.Background(), "")
	log.InfoContext(ctx, "one")
	log.InfoContext(ctx, "two")
	log.WithGroup("g").ErrorContext(ctx, "bad", "k", 1)
	if n := len(b.lines()); n != 2 {
		t.Fatalf("%d events before End, want trail and error", n)
	}
	log.InfoContext(ctx, "three")
	log.InfoContext(ctx, "four")
	r.End(nil)
	ls := b.lines()
	if len(ls) != 3 || strings.Contains(strings.Join(ls, ""), "dropped") {
		t.Fatal(ls)
	}
	e := obj(t, ls[1])
	if e["level"] != "ERROR" || e["request_id"] != "r-1" || e["g"].(map[string]any)["k"] != 1.0 {
		t.Fatal(ls[1])
	}
}

func TestQuiet(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(*Request)
		full bool
	}{
		{"ok", func(r *Request) { r.End(nil) }, false},
		{"error", func(r *Request) { r.End(errors.New("x")) }, true},
		{"marked", func(r *Request) { r.Fail(); r.End(nil) }, true},
		{"slow", func(r *Request) { time.Sleep(30 * time.Millisecond); r.End(nil) }, true},
	} {
		b, w, log := setup(&Options{Quiet: true, KeepOneIn: -1, Slow: 25 * time.Millisecond})
		ctx, r := w.Request(context.Background(), "a")
		log.InfoContext(ctx, "in", "path", "/a", "noise", 1)
		log.InfoContext(ctx, "mid")
		log.InfoContext(ctx, "out", "status", 200)
		c.do(r)
		ls := b.lines()
		if len(ls) != 1 {
			t.Fatal(c.name, ls)
		}
		m := obj(t, ls[0])
		if c.full != (m["before"] != nil) {
			t.Errorf("%s: %s", c.name, ls[0])
		}
		if !c.full && (m["dropped"] != 2.0 || m["path"] != "/a" || m["noise"] != nil || w.Stats().LinesDropped != 2) {
			t.Errorf("%s: %s", c.name, ls[0])
		}
	}
}

func TestSampling(t *testing.T) {
	_, w, _ := setup(&Options{Quiet: true, KeepOneIn: 10})
	n := 0
	for i := range 10000 {
		if w.sampled(&Request{id: fmt.Sprint(i)}) {
			n++
		}
	}
	if n < 850 || n > 1150 {
		t.Fatalf("kept %d of 10000, want about 1000", n)
	}
}

func TestLambda(t *testing.T) {
	b, w, log := setup(nil)
	h := Lambda(w, func(ctx context.Context, in int) (string, error) {
		log.Info("no context", "n", in) // must still be placed
		log.InfoContext(ctx, "with context")
		if in == 2 {
			panic("boom")
		}
		return "ok", nil
	})
	if out, err := h(context.Background(), 1); out != "ok" || err != nil {
		t.Fatal(out, err)
	}
	if ls := b.lines(); len(ls) != 1 {
		t.Fatal(ls)
	}
	func() {
		defer func() {
			if recover() != "boom" {
				t.Fatal("panic swallowed")
			}
		}()
		h(context.Background(), 2)
	}()
	if ls := b.lines(); len(ls) != 2 {
		t.Fatal(ls)
	}
	log.Info("between invocations")
	if ls := b.lines(); len(ls) != 3 {
		t.Fatal("line outside an invocation was held back", ls)
	}
}

func TestDeadline(t *testing.T) {
	b, w, log := setup(&Options{Quiet: true, DeadlineMargin: 60 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	Lambda(w, func(ctx context.Context, _ int) (int, error) {
		log.Info("a")
		log.Info("b")
		time.Sleep(370 * time.Millisecond)
		if n := len(b.lines()); n != 1 {
			t.Errorf("%d events shortly before the deadline, want 1", n)
		}
		log.Info("late")
		if n := len(b.lines()); n != 2 {
			t.Errorf("late line held back")
		}
		return 0, nil
	})(ctx, 0)
}

func TestConcurrentLambdaLinesWithoutContext(t *testing.T) {
	b, w, log := setup(nil)
	var wg sync.WaitGroup
	gate := make(chan bool)
	h := Lambda(w, func(ctx context.Context, i int) (int, error) {
		<-gate
		log.InfoContext(ctx, "x", "i", i)
		log.InfoContext(ctx, "y", "i", i)
		log.Info("nobody's")
		return 0, nil
	})
	for i := range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); h(context.Background(), i) }()
	}
	close(gate)
	wg.Wait()
	w.Close()
	n := 0
	for _, l := range b.lines() {
		m := obj(t, l)
		n++
		for _, x := range asList(m["before"]) {
			n++
			// A pair must never mix two requests.
			if a, c := x.(map[string]any)["i"], m["i"]; a != nil && c != nil && a != c {
				t.Fatal(l)
			}
		}
	}
	if n != 60 {
		t.Fatalf("%d lines, want 60", n)
	}
}

func asList(v any) []any { l, _ := v.([]any); return l }

func TestEMFUntouched(t *testing.T) {
	b, w, _ := setup(&Options{Quiet: true, MaxValue: 10, TimeDigits: 3})
	_, r := w.Request(context.Background(), "")
	emf := `{"_aws":{"Timestamp":1,"CloudWatchMetrics":[{"Namespace":"a long namespace here"}]},"n":1}`
	fmt.Fprintln(r, `{"message":"a","field":"shared"}`+"\n"+emf+"\n"+`{"message":"b","field":"shared"}`)
	r.End(nil)
	if ls := b.lines(); len(ls) != 2 || ls[0] != emf {
		t.Fatal(ls)
	}
}

func TestReentrantLogValuer(t *testing.T) {
	b, w, log := setup(nil)
	done := make(chan bool)
	go func() {
		log.Info("outer", "v", valuer{log})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock")
	}
	w.Close()
	if len(b.lines()) != 2 {
		t.Fatal(b.lines())
	}
}

type valuer struct{ l *slog.Logger }

func (v valuer) LogValue() slog.Value { v.l.Info("inner"); return slog.IntValue(1) }

func TestGroupByKeyAndAge(t *testing.T) {
	b := &buffer{}
	w := New(b, &Options{GroupBy: []string{"request_id"}, MaxAge: 60 * time.Millisecond})
	for i := range 3 {
		for _, id := range []string{"a", "b"} {
			fmt.Fprintf(w, `{"level":"info","request_id":"%s","msg":"m%d"}`+"\n", id, i)
		}
	}
	fmt.Fprintln(w, "plain text goes straight out")
	if ls := b.lines(); len(ls) != 1 {
		t.Fatal(ls)
	}
	time.Sleep(150 * time.Millisecond)
	if ls := b.lines(); len(ls) != 3 {
		t.Fatal(ls)
	}
	w.mu.Lock()
	n := len(w.byKey)
	w.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d idle groups kept", n)
	}
}

func TestBudget(t *testing.T) {
	b, w, log := setup(&Options{BytesPerMinute: 2000})
	for i := range 1000 {
		log.Info("runaway", "i", i)
	}
	log.Error("still here")
	w.Close()
	ls := b.lines()
	if len(ls) > 40 || !strings.Contains(ls[len(ls)-2], "still here") {
		t.Fatal(len(ls), ls[len(ls)-1])
	}
	m := obj(t, ls[len(ls)-1])
	if int(m["dropped"].(float64)) != 1001-(len(ls)-1) || w.Stats().LinesDropped != int64(m["dropped"].(float64)) {
		t.Fatalf("%d events, %v", len(ls), m)
	}
}

func TestBudgetCountsQuietSummaries(t *testing.T) {
	b, w, log := setup(&Options{Quiet: true, KeepOneIn: -1, BytesPerMinute: 600})
	const reqs, per = 50, 4
	for i := range reqs {
		ctx, r := w.Request(context.Background(), fmt.Sprint(i))
		for j := range per {
			log.InfoContext(ctx, "work", "j", j)
		}
		r.End(nil)
	}
	w.Close()
	total := 0
	for _, l := range b.lines() {
		m := obj(t, l)
		if m["message"] == "work" {
			total++
		}
		if d, ok := m["dropped"].(float64); ok {
			total += int(d)
		}
	}
	if total != reqs*per {
		t.Fatalf("written plus dropped is %d, want %d", total, reqs*per)
	}
}

func TestLevers(t *testing.T) {
	b, w, _ := setup(&Options{Collapse: true, MaxValue: 60, TimeDigits: 3, Drop: []string{"noise"}})
	_, r := w.Request(context.Background(), "")
	long := strings.Repeat("aé\\n", 100)
	for i := range 4 {
		fmt.Fprintf(r, `{"timestamp":"2026-01-02T03:04:05.%d23456789Z","level":"INFO","message":"retry","noise":1}`+"\n", i)
	}
	fmt.Fprintf(r, `{"timestamp":"2026-01-02T03:04:06.5Z","level":"INFO","message":"end","s":"%s","o":{"a":"%s","b":2},"l":[1,2,3,"%s"]}`+"\n", long, long, long)
	r.End(nil)
	m := obj(t, b.lines()[0])
	bf := m["before"].([]any)
	if len(bf) != 1 || bf[0].(map[string]any)["repeat"] != 4.0 || bf[0].(map[string]any)["noise"] != nil {
		t.Fatal(b.lines()[0])
	}
	if !strings.Contains(m["s"].(string), "[cut, 502 bytes]") {
		t.Fatal(m["s"])
	}
	if _, ok := m["o"].(map[string]any); !ok {
		t.Fatal(m["o"])
	}
	if l, ok := m["l"].([]any); !ok || l[0] != 1.0 {
		t.Fatal(m["l"])
	}
}

func TestUngroupable(t *testing.T) {
	b, w, _ := setup(nil)
	_, r := w.Request(context.Background(), "")
	in := []string{
		`{"message":"a","n":"shared"}`,
		`{"message":"b","n":"shared"}`,
		`{"message":"dup","x":1,"x":2}`,
		`{"message":"own before","before":[1]}`,
		`{"message":"own t","t":5}`,
		`{"message":"bad json"`,
		`not json`,
		``,
		`{"message":"c","n":1}`,
	}
	fmt.Fprintln(r, strings.Join(in, "\n"))
	r.End(nil)
	want := append([]string{`{"n":"shared","message":"b","before":[{"msg":"a"}]}`}, in[2:]...)
	if got := b.lines(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestLevels(t *testing.T) {
	for s, plain := range map[string]bool{
		`{"level":"info","msg":"error in text"}`:     false,
		`{"level":"warn"}`:                           true,
		`{"level":50}`:                               true,
		`{"level":30}`:                               false,
		`{"severity":"CRITICAL"}`:                    true,
		`{"level":"AUDIT"}`:                          true,
		`{"level":"INFO+2"}`:                         false,
		`{"status":500,"msg":"x"}`:                   false,
		`{"status":"error"}`:                         true,
		`{"status":"shipped"}`:                       false,
		`2026-01-01 ERROR boom`:                      true,
		`level=warning msg=x`:                        true,
		`panic: runtime error`:                       true,
		`terrors and mirrors`:                        false,
		`Traceback (most recent call last):`:         true,
		`{"level":"info","payload":{"level":"bad"}}`: false,
	} {
		l, ok := parseLine([]byte(s), false)
		if got := levelOf(&l, ok) >= slog.LevelWarn; got != plain {
			t.Errorf("%s: plain=%v", s, got)
		}
	}
}

func TestTimes(t *testing.T) {
	want := time.Date(2026, 3, 9, 8, 0, 0, 123e6, time.UTC).UnixNano()
	for _, s := range []string{`"2026-03-09T08:00:00.123Z"`, `"2026-03-09T10:00:00.123+02:00"`, `1773043200.123`, `1773043200123`, `1773043200123000`, `1773043200123000000`} {
		if v, ok := parseTime([]byte(s)); !ok || v != want {
			t.Errorf("%s: %d %v, want %d", s, v, ok, want)
		}
	}
	for _, c := range []struct {
		ns   int64
		d    int
		want string
	}{{-1500, 3, "-0.002"}, {-499, 3, "0"}, {-25104000, 3, "-25.104"}, {-25100000, 3, "-25.1"}, {-1e6, 0, "-1"}, {0, 3, "0"}, {7, 3, "0"}} {
		if g := string(appendMS(nil, c.ns, c.d)); g != c.want {
			t.Errorf("%d: %s, want %s", c.ns, g, c.want)
		}
	}
}

// A number under "time" need not be a time. Read as one, 9999999990 followed by
// 10000000010 gave an offset of -9e12 ms, and the first value was lost.
func TestNumbersThatAreNotTimes(t *testing.T) {
	for _, s := range []string{`95000000000`, `9999999990`, `9999999999999`, `9223372036854775807`, `0`, `-1773043200`, `123456789`} {
		if v, ok := parseTime([]byte(s)); ok {
			t.Errorf("%s read as time %d", s, v)
		}
	}
	b, w, _ := setup(nil)
	_, r := w.Request(context.Background(), "x")
	in := `{"time":9999999990,"level":"info","request_id":"abcdefabcdef","msg":"copy"}` + "\n" +
		`{"time":10000000010,"level":"info","request_id":"abcdefabcdef","msg":"copy"}`
	r.Write([]byte(in + "\n"))
	r.End(nil)
	if got := strings.Join(b.lines(), "\n"); got != in {
		t.Fatalf("got %s", got)
	}
}

// A program that never ends its line must not fill the memory.
func TestEndlessLine(t *testing.T) {
	b := &buffer{}
	w := New(b, nil)
	p := bytes.Repeat([]byte("x"), 1<<20)
	for range maxPart>>20 + 1 {
		w.Write(p)
	}
	if n := len(b.lines()); n != 1 || len(w.part) != len(p) {
		t.Fatalf("%d lines out, %d bytes held", n, len(w.part))
	}
	w.Close()
	if s := w.Stats(); s.BytesOut != maxPart+1+int64(len(p))+1 {
		t.Fatalf("%+v", s)
	}
}

func TestPartialWritesAndClose(t *testing.T) {
	b := &buffer{}
	w := New(b, nil)
	w.Write([]byte("ab"))
	w.Write([]byte("c\nde"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(b.lines(), "|"); got != "abc|de" {
		t.Fatal(got)
	}
	w.Write([]byte("after close\n"))
	if len(b.lines()) != 3 {
		t.Fatal("line after Close lost")
	}
	if w.Close() == nil {
		t.Fatal("second Close must report")
	}
}

func TestWriteError(t *testing.T) {
	w := New(failing{}, nil)
	if _, err := w.Write([]byte("x\n")); err == nil {
		t.Fatal("error lost")
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestLateLinesAndDoubleEnd(t *testing.T) {
	b, w, log := setup(nil)
	ctx, r := w.Request(context.Background(), "")
	log.InfoContext(ctx, "a")
	r.End(nil)
	r.End(nil)
	log.InfoContext(ctx, "from a goroutine that outlived the request")
	if len(b.lines()) != 2 {
		t.Fatal(b.lines())
	}
}

func TestRace(t *testing.T) {
	b, w, log := setup(&Options{Quiet: true, Collapse: true, MaxAge: time.Millisecond, BytesPerMinute: 1 << 30, Attrs: reqID})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				ctx, r := w.Request(context.Background(), fmt.Sprint(g, i))
				log.InfoContext(ctx, "a", "i", i)
				log.With("x", 1).InfoContext(ctx, "b")
				if i%50 == 0 {
					log.WarnContext(ctx, "w")
					w.Flush()
				}
				r.End(nil)
			}
		}()
	}
	wg.Wait()
	w.Close()
	for _, l := range b.lines() {
		obj(t, l)
	}
}

func FuzzLines(f *testing.F) {
	f.Add([]byte(`{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"a","x":{"y":[1,"]"]}}`+"\n"+`{"time":"2026-01-01T00:00:01Z","level":"DEBUG","msg":"b"}`), 0, 0, false)
	f.Add([]byte("{\"msg\":\"\\ud83d\\ude00 long\",\"a\":[{}]}\n{}\n{\"a\" : 1 }"), 8, 3, true)
	f.Fuzz(func(t *testing.T, in []byte, max, digits int, quiet bool) {
		b := &buffer{}
		w := New(b, &Options{MaxValue: max & 255, TimeDigits: digits & 7, Quiet: quiet, KeepOneIn: -1, Collapse: quiet})
		_, r := w.Request(context.Background(), "x")
		r.Write(in)
		r.End(nil)
		w.Close()
		out := b.b.Bytes()
		orig := map[string]bool{}
		for _, l := range bytes.Split(in, []byte("\n")) {
			orig[string(l)] = true
		}
		n := 0
		for _, l := range bytes.Split(bytes.TrimSuffix(out, []byte("\n")), []byte("\n")) {
			if orig[string(l)] {
				n++
				continue
			}
			if !json.Valid(l) {
				t.Fatalf("invalid JSON %q", l)
			}
		}
		if len(out) > len(in)+1 {
			t.Fatalf("grew from %d to %d: %q", len(in), len(out), out)
		}
	})
}

// Lines held under GroupBy must not stay behind when Lambda freezes.
func TestLambdaKeyedLinesFlushAtEnd(t *testing.T) {
	t.Setenv("AWS_LAMBDA_RUNTIME_API", "x")
	b, w, _ := setup(&Options{GroupBy: []string{"job"}, MaxAge: time.Hour})
	line := `{"job":"j1","message":"one long enough"}` + "\n"
	fmt.Fprint(w, line) // init phase, no invocation yet
	if len(b.lines()) != 1 {
		t.Error("init line held back")
	}
	gate := make(chan bool)
	h := Lambda(w, func(ctx context.Context, first bool) (int, error) {
		if first {
			<-gate
			return 0, nil
		}
		fmt.Fprint(w, line+line) // two invocations running: placed by key
		close(gate)
		return 0, nil
	})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); h(context.Background(), true) }()
	for w.count() != 1 {
		time.Sleep(time.Millisecond)
	}
	h(context.Background(), false)
	wg.Wait()
	if n := len(b.lines()); n != 2 {
		t.Errorf("%d events after the last invocation, want 2", n)
	}
}

func (w *Writer) count() int { w.mu.Lock(); defer w.mu.Unlock(); return len(w.running) }

// A long invocation must not hide its lines for minutes.
func TestLambdaLongInvocation(t *testing.T) {
	t.Setenv("AWS_LAMBDA_RUNTIME_API", "x")
	b, w, log := setup(&Options{MaxAge: 40 * time.Millisecond})
	Lambda(w, func(context.Context, int) (int, error) {
		log.Info("a")
		time.Sleep(120 * time.Millisecond)
		if len(b.lines()) != 1 {
			t.Error("line older than MaxAge still held")
		}
		return 0, nil
	})(context.Background(), 0)
}

// After overlapping invocations, a line without a context belongs to the one
// still running, not to a request opened inside it.
func TestLambdaNestedRequest(t *testing.T) {
	_, w, _ := setup(nil)
	_, a := w.Request(context.Background(), "a")
	_, c := w.Request(context.Background(), "c")
	w.enter(a)
	w.enter(c)
	for i := range 20 {
		w.Request(context.Background(), fmt.Sprint("nested", i))
	}
	c.End(nil)
	w.leave(c)
	if w.single() != a {
		t.Error("wrong request")
	}
}

// The budget notice must come out before the sandbox freezes.
func TestLambdaBudgetNotice(t *testing.T) {
	b, w, log := setup(&Options{BytesPerMinute: 300})
	Lambda(w, func(context.Context, int) (int, error) {
		for i := range 50 {
			log.WithGroup("g").Info("x", "i", i)
			w.Flush()
		}
		return 0, nil
	})(context.Background(), 0)
	ls := b.lines()
	if !strings.Contains(ls[len(ls)-1], "over the byte budget") {
		t.Error(ls[len(ls)-1])
	}
}
