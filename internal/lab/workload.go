// Package lab holds the workloads, the cost meter and the correctness gate
// used to judge every codec round.
package lab

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Op is one step of a stream: a log line, or the end of request Req when
// Line is nil.
type Op struct {
	Line  []byte // without newline
	Plain bool   // WARN and above
	Req   int    // 0 means unknown
}

// Stream is what one Lambda sandbox or one container writes.
type Stream []Op

// Workload is a set of streams.
type Workload struct {
	Name      string
	Synthetic bool
	Lambda    bool     // one request at a time
	GroupBy   []string // how to group lines whose request is unknown
	Streams   []Stream
}

// Size returns raw bytes (with newlines) and line count.
func (w *Workload) Size() (n, lines int) {
	for _, s := range w.Streams {
		for _, op := range s {
			if op.Line != nil {
				n += len(op.Line) + 1
				lines++
			}
		}
	}
	return
}

// clocked is a slog sink that stamps records with simulated time.
type clocked struct {
	rng *rand.Rand
	now time.Time
	buf bytes.Buffer
	h   slog.Handler
	out Stream
	req int
}

func newClocked(rng *rand.Rand, start time.Time) *clocked {
	c := &clocked{rng: rng, now: start}
	c.h = slog.NewJSONHandler(&c.buf, &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		switch a.Key {
		case slog.TimeKey:
			a.Key = "timestamp"
		case slog.MessageKey:
			a.Key = "message"
		}
		return a
	}})
	return c
}

func (c *clocked) tick(mean time.Duration) {
	c.now = c.now.Add(time.Duration(c.rng.ExpFloat64()*float64(mean)) + time.Duration(c.rng.Intn(1000)))
}

func (c *clocked) log(level slog.Level, msg string, args ...any) {
	r := slog.NewRecord(c.now, level, msg, 0)
	r.Add(args...)
	c.h.Handle(context.Background(), r)
	line := bytes.TrimSuffix(c.buf.Bytes(), []byte("\n"))
	c.out = append(c.out, Op{Line: bytes.Clone(line), Plain: level >= slog.LevelWarn, Req: c.req})
	c.buf.Reset()
}

func (c *clocked) end() { c.out = append(c.out, Op{Req: c.req}) }

func uuid(r *rand.Rand) string {
	b := make([]byte, 16)
	r.Read(b)
	b[6], b[8] = b[6]&15|64, b[8]&63|128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func hexs(r *rand.Rand, n int) string {
	b := make([]byte, n)
	r.Read(b)
	return fmt.Sprintf("%x", b)
}

func b64(r *rand.Rand, n int) string {
	b := make([]byte, n)
	r.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

var (
	epoch     = time.Date(2026, 3, 9, 8, 0, 0, 0, time.UTC)
	paths     = []string{"/v1/orders", "/v1/orders/{id}", "/v1/cart", "/v1/users/{id}", "/v1/search", "/healthz", "/v1/checkout"}
	methods   = []string{"GET", "GET", "GET", "POST", "PUT"}
	countries = []string{"DE", "US", "FR", "GB", "IN", "BR"}
	agents    = []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_3 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.3 Mobile/15E148 Safari/604.1",
		"okhttp/4.12.0", "python-requests/2.32.3",
	}
)

func ms(r *rand.Rand, mean float64) float64 {
	return float64(int(r.ExpFloat64()*mean*1000)) / 1000
}

// LambdaAPI logs 5 to 9 slog lines per call, about 1% of calls fail.
func LambdaAPI(name string, seed int64, sandboxes, calls int) *Workload {
	w := &Workload{Name: name, Synthetic: true, Lambda: true}
	for s := 0; s < sandboxes; s++ {
		r := rand.New(rand.NewSource(seed + int64(s)))
		c := newClocked(r, epoch.Add(time.Duration(r.Intn(3600))*time.Second+time.Duration(r.Intn(1e9))))
		for i := 0; i < calls; i++ {
			c.req = i + 1
			id, user := uuid(r), 10000+int(r.ExpFloat64()*4000)
			path, method := paths[r.Intn(len(paths))], methods[r.Intn(len(methods))]
			ri := slog.String("request_id", id)
			c.log(slog.LevelInfo, "request received", ri, "method", method, "path", path, "source_ip", fmt.Sprintf("%d.%d.%d.%d", 1+r.Intn(220), r.Intn(256), r.Intn(256), r.Intn(256)))
			c.tick(300 * time.Microsecond)
			c.log(slog.LevelInfo, "auth ok", ri, "user_id", user, "scope", "orders:read orders:write", "token_age_s", r.Intn(3600))
			c.tick(200 * time.Microsecond)
			if r.Intn(3) > 0 {
				c.log(slog.LevelDebug, "cache lookup", ri, "key", fmt.Sprintf("user:%d:profile", user), "hit", r.Intn(4) > 0)
				c.tick(2 * time.Millisecond)
			}
			for q := r.Intn(3); q >= 0; q-- {
				c.log(slog.LevelInfo, "dynamodb query", ri, "table", []string{"orders", "users", "carts"}[r.Intn(3)], "items", r.Intn(50), "consumed_rcu", float64(r.Intn(40))/2, "duration_ms", ms(r, 6))
				c.tick(6 * time.Millisecond)
			}
			if r.Intn(4) == 0 {
				c.log(slog.LevelInfo, "published event", ri, "topic", "order-events", "message_id", uuid(r))
				c.tick(3 * time.Millisecond)
			}
			status := 200
			if r.Intn(100) == 0 {
				status = 502
				c.log(slog.LevelError, "upstream call failed", ri, "error", "payment gateway: context deadline exceeded", "attempt", 3)
				c.tick(time.Millisecond)
			}
			c.log(slog.LevelInfo, "request completed", ri, "status", status, "bytes", 200+r.Intn(4000), "duration_ms", ms(r, 25))
			c.end()
			c.tick(1500 * time.Millisecond)
		}
		w.Streams = append(w.Streams, c.out)
	}
	return w
}

// LambdaPayload logs the full API Gateway v2 style event and the response.
func LambdaPayload(seed int64, sandboxes, calls int) *Workload {
	w := &Workload{Name: "lambda-payload", Synthetic: true, Lambda: true}
	for s := 0; s < sandboxes; s++ {
		r := rand.New(rand.NewSource(seed + int64(s)))
		c := newClocked(r, epoch.Add(time.Duration(r.Intn(3600))*time.Second+time.Duration(r.Intn(1e9))))
		for i := 0; i < calls; i++ {
			c.req = i + 1
			id, path, method := uuid(r), paths[r.Intn(len(paths))], methods[r.Intn(len(methods))]
			ip := fmt.Sprintf("%d.%d.%d.%d", 1+r.Intn(220), r.Intn(256), r.Intn(256), r.Intn(256))
			ua, cc := agents[r.Intn(len(agents))], countries[r.Intn(len(countries))]
			var items []any
			for k := r.Intn(6); k >= 0; k-- {
				items = append(items, map[string]any{"sku": fmt.Sprintf("SKU-%06d", r.Intn(3000)), "qty": 1 + r.Intn(5), "price": float64(r.Intn(20000)) / 100, "currency": "EUR"})
			}
			body, _ := json.Marshal(map[string]any{"customer": 10000 + r.Intn(9000), "items": items, "note": "", "idempotency_key": uuid(r)})
			ev := map[string]any{
				"version": "2.0", "routeKey": method + " " + path, "rawPath": path, "rawQueryString": "",
				"headers": map[string]any{
					"accept": "application/json", "accept-encoding": "gzip, br", "content-type": "application/json",
					"host": "a1b2c3d4e5.execute-api.eu-central-1.amazonaws.com", "user-agent": ua,
					"cloudfront-viewer-country": cc, "x-amzn-trace-id": fmt.Sprintf("Root=1-%x-%s", c.now.Unix(), hexs(r, 12)),
					"x-forwarded-for": ip, "x-forwarded-port": "443", "x-forwarded-proto": "https",
					"authorization": "Bearer eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.[redacted]", "content-length": fmt.Sprint(len(body)),
				},
				"requestContext": map[string]any{
					"accountId": "123456789012", "apiId": "a1b2c3d4e5", "domainName": "a1b2c3d4e5.execute-api.eu-central-1.amazonaws.com",
					"http":      map[string]any{"method": method, "path": path, "protocol": "HTTP/1.1", "sourceIp": ip, "userAgent": ua},
					"requestId": b64(r, 11) + "=", "routeKey": method + " " + path, "stage": "$default",
					"time": c.now.Format("02/Jan/2006:15:04:05 -0700"), "timeEpoch": c.now.UnixMilli(),
				},
				"body": string(body), "isBase64Encoded": false,
			}
			c.log(slog.LevelInfo, "event", "request_id", id, "event", ev)
			c.tick(20 * time.Millisecond)
			if r.Intn(150) == 0 {
				c.log(slog.LevelWarn, "slow downstream", "request_id", id, "duration_ms", 1000+ms(r, 300))
			}
			resp, _ := json.Marshal(map[string]any{"order_id": uuid(r), "status": "accepted", "total": float64(r.Intn(90000)) / 100})
			c.log(slog.LevelInfo, "response", "request_id", id, "status", 201, "body", string(resp), "duration_ms", ms(r, 30))
			c.end()
			c.tick(2 * time.Second)
		}
		w.Streams = append(w.Streams, c.out)
	}
	return w
}

// Container interleaves about a dozen concurrent requests in one stream.
func Container(seed int64, containers, lines int) *Workload {
	w := &Workload{Name: "container", Synthetic: true}
	type req struct {
		id, trace string
		user      int
		step, n   int
	}
	for s := 0; s < containers; s++ {
		r := rand.New(rand.NewSource(seed + int64(s)))
		c := newClocked(r, epoch.Add(time.Duration(r.Intn(1e9))))
		var live []*req
		seq := 0
		for i := 0; i < lines; i++ {
			c.tick(8 * time.Millisecond)
			for len(live) < 12 {
				seq++
				live = append(live, &req{n: seq, id: uuid(r), trace: hexs(r, 16), user: 10000 + int(r.ExpFloat64()*4000)})
			}
			k := r.Intn(len(live))
			q := live[k]
			c.req = q.n
			a := []any{"service", "checkout", "pod", fmt.Sprintf("checkout-7d9f8b6c5-%d", s), "request_id", q.id, "trace_id", q.trace}
			q.step++
			switch q.step {
			case 1:
				c.log(slog.LevelInfo, "http request started", append(a, "method", methods[r.Intn(len(methods))], "path", paths[r.Intn(len(paths))], "user_id", q.user)...)
			case 2:
				c.log(slog.LevelDebug, "sql query", append(a, "stmt", "SELECT id, sku, qty FROM cart_items WHERE user_id = $1", "rows", r.Intn(30), "duration_ms", ms(r, 3))...)
			case 3:
				if r.Intn(60) == 0 {
					c.log(slog.LevelWarn, "inventory retry", append(a, "attempt", 1+r.Intn(3), "error", "connection reset by peer")...)
				} else {
					c.log(slog.LevelInfo, "inventory reserved", append(a, "sku", fmt.Sprintf("SKU-%06d", r.Intn(3000)), "qty", 1+r.Intn(5))...)
				}
			default:
				c.log(slog.LevelInfo, "http request finished", append(a, "status", 200, "bytes", r.Intn(9000), "duration_ms", ms(r, 40))...)
				c.end()
				live = append(live[:k], live[k+1:]...)
			}
		}
		for _, q := range live {
			c.req = q.n
			c.end()
		}
		w.Streams = append(w.Streams, c.out)
	}
	return w
}

// readLines splits rd into lines and keeps any \r.
func readLines(rd io.Reader) (out [][]byte, err error) {
	sc := bufio.NewScanner(rd)
	sc.Buffer(nil, 16<<20)
	sc.Split(func(d []byte, eof bool) (int, []byte, error) {
		if i := bytes.IndexByte(d, '\n'); i >= 0 {
			return i + 1, d[:i], nil
		}
		if eof && len(d) > 0 {
			return len(d), d, nil
		}
		return 0, nil, nil
	})
	for sc.Scan() {
		out = append(out, bytes.Clone(sc.Bytes()))
	}
	return out, sc.Err()
}

func fromLines(name string, lines [][]byte) *Workload {
	w := &Workload{Name: name, Streams: make([]Stream, 1)}
	for _, l := range lines {
		w.Streams[0] = append(w.Streams[0], Op{Line: l, Plain: PlainLine(l)})
	}
	return w
}

// GoTest is real `go test -json` output from 15 standard library packages,
// grouped by test name.
func GoTest(dir string) (*Workload, error) {
	f, err := os.Open(filepath.Join(dir, "gotest.jsonl.gz"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	ls, err := readLines(z)
	w := fromLines("go-test-json", ls)
	w.GroupBy = []string{"Test", "Package"}
	return w, err
}

// Loghub loads the public 2k-line samples of real system logs
// (github.com/logpai/loghub). They are fetched, never shipped. All 16 are
// plain text, which pennylog passes through. Three of them carry a request,
// block or session id; for those a second workload holds the same lines
// re-encoded as JSON by the lab.
func Loghub(dir string) ([]*Workload, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*_2k.log"))
	sort.Strings(files)
	var out []*Workload
	for _, p := range files {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		ls, err := readLines(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(filepath.Base(p), "_2k.log")
		out = append(out, fromLines("loghub-"+name, ls))
		if re := jsonable[name]; re != nil {
			var js [][]byte
			for _, l := range ls {
				m := re.FindSubmatch(l)
				if m == nil {
					continue
				}
				var b bytes.Buffer
				b.WriteByte('{')
				for i, n := range re.SubexpNames() {
					if n == "" {
						continue
					}
					if b.Len() > 1 {
						b.WriteByte(',')
					}
					v := string(m[i])
					if n == "timestamp" {
						v = strings.Replace(v, " ", "T", 1) + "Z"
					}
					q, _ := json.Marshal(v)
					fmt.Fprintf(&b, "%q:%s", n, q)
				}
				b.WriteByte('}')
				js = append(js, b.Bytes())
			}
			w := fromLines("loghub-"+name+"-as-json", js)
			w.GroupBy = []string{"request_id", "block_id", "session"}
			out = append(out, w)
		}
	}
	return out, nil
}

var jsonable = map[string]*regexp.Regexp{
	"OpenStack": regexp.MustCompile(`^(?P<file>\S+) (?P<timestamp>\S+ \S+) (?P<pid>\d+) (?P<level>\w+) (?P<logger>\S+) \[(?P<request_id>\S+) ?(?P<ctx>[^\]]*)\] (?P<message>.*?)\r?$`),
	"Zookeeper": regexp.MustCompile(`^(?P<timestamp>\d\S+ [0-9:]+),\d+ - (?P<level>\w+) +\[(?P<session>[^\]]*\]?[^\]]*)\] - (?P<message>.*?)\r?$`),
	"HDFS":      regexp.MustCompile(`^(?P<date>\d+ \d+) (?P<pid>\d+) (?P<level>\w+) (?P<logger>\S+): (?P<message>.*?(?P<block_id>blk_-?\d+).*?)\r?$`),
}

// Synthetic returns the generated workloads.
func Synthetic() []*Workload {
	return []*Workload{
		LambdaAPI("lambda-api", 1, 10, 300),
		LambdaPayload(2, 4, 250),
		Container(3, 2, 10000),
	}
}
