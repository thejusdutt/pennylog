package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/thejusdutt/pennylog"
)

type template struct {
	name         string
	lines, bytes int
}

type mode struct {
	name          string
	bytes, events int64
	dropped       int64
}

type report struct {
	lines, bytes, keyed, requests int
	templates                     []template
	modes                         []mode
}

type counter struct{ bytes, events int64 }

func (c *counter) Write(p []byte) (int, error) {
	c.bytes += int64(len(p)) - 1
	c.events++
	return len(p), nil
}

// analyze sends the file through the library once per mode. A request ends
// at the last line that carries its id.
func analyze(in io.Reader, by []string) (*report, error) {
	r := &report{}
	var lines [][]byte
	var ids []string
	last := map[string]int{}
	ts := map[string]*template{}
	br := bufio.NewReaderSize(in, 1<<20)
	for {
		l, err := br.ReadBytes('\n')
		l = bytes.TrimSuffix(l, []byte("\n"))
		if len(l) > 0 {
			id, name := inspect(l, by)
			if id != "" {
				r.keyed++
				last[id] = len(lines)
			}
			t := ts[name]
			if t == nil {
				t = &template{name: name}
				ts[name] = t
			}
			t.lines++
			t.bytes += len(l)
			r.bytes += len(l)
			lines, ids = append(lines, l), append(ids, id)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	r.lines, r.requests = len(lines), len(last)
	for _, t := range ts {
		r.templates = append(r.templates, *t)
	}
	sort.Slice(r.templates, func(i, j int) bool {
		a, b := r.templates[i], r.templates[j]
		return a.bytes > b.bytes || a.bytes == b.bytes && a.name < b.name
	})
	for _, m := range []struct {
		name string
		o    pennylog.Options
	}{
		{"group", pennylog.Options{}},
		{"group, ms times", pennylog.Options{TimeDigits: 3}},
		{"group, values to 1 KB", pennylog.Options{MaxValue: 1024}},
		{"quiet", pennylog.Options{Quiet: true}},
	} {
		c := &counter{}
		w := pennylog.New(c, &m.o)
		open := map[string]*pennylog.Request{}
		for i, l := range lines {
			nl := append(l[:len(l):len(l)], '\n')
			id := ids[i]
			if id == "" {
				w.Write(nl)
				continue
			}
			q := open[id]
			if q == nil {
				_, q = w.Request(context.Background(), id)
				open[id] = q
			}
			q.Write(nl)
			if last[id] == i {
				q.End(nil)
				delete(open, id)
			}
		}
		w.Close()
		r.modes = append(r.modes, mode{m.name, c.bytes, c.events, w.Stats().LinesDropped})
	}
	return r, nil
}

// inspect returns the request id of a line and a name for its kind: the
// message of a JSON line, or the text with numbers masked.
func inspect(l []byte, by []string) (id, name string) {
	var m map[string]json.RawMessage
	if l[0] == '{' && json.Unmarshal(l, &m) == nil {
		for _, k := range by {
			if v := string(m[k]); v != "" && v != `""` && v != "null" {
				id = k + v
				break
			}
		}
		for _, k := range []string{"message", "msg", "event", "Message", "Output"} {
			var s string
			if json.Unmarshal(m[k], &s) == nil && s != "" {
				return id, mask(s)
			}
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return id, "{" + strings.Join(keys, ",") + "}"
	}
	return "", mask(string(l))
}

func mask(s string) string {
	var b strings.Builder
	for _, w := range strings.Fields(s) {
		if b.Len() > 70 {
			b.WriteString(" ...")
			break
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		if strings.ContainsAny(w, "0123456789") {
			w = "*"
		}
		if len(w) > 40 {
			w = w[:40]
		}
		b.WriteString(strings.ToValidUTF8(w, ""))
	}
	return b.String()
}

const (
	cloudWatchGB = 0.50
	datadogGB    = 0.10
	datadogM     = 1.70
)

func (r *report) print(w io.Writer, top int, gb float64) {
	if r.lines == 0 {
		fmt.Fprintln(w, "no lines")
		return
	}
	fmt.Fprintf(w, "%d lines, %d bytes, %d bytes per line\n", r.lines, r.bytes, r.bytes/r.lines)
	fmt.Fprintf(w, "%d lines carry a request id, %d requests\n", r.keyed, r.requests)
	fmt.Fprintf(w, "\n%7s %9s %6s  message\n", "bytes", "lines", "avg")
	for _, t := range r.templates[:min(top, len(r.templates))] {
		fmt.Fprintf(w, "%6.1f%% %9d %6d  %s\n", 100*float64(t.bytes)/float64(r.bytes), t.lines, t.bytes/t.lines, t.name)
	}
	dd := func(b, e float64) float64 { return b/(1<<30)*datadogGB + e/1e6*datadogM }
	rawDD := dd(float64(r.bytes), float64(r.lines))
	fmt.Fprintf(w, "\n%-24s %8s %8s %12s %10s", "saved", "bytes", "events", "CloudWatch", "Datadog")
	if gb > 0 {
		fmt.Fprintf(w, "  $/month at %g GB: CloudWatch, Datadog", gb)
	}
	fmt.Fprintln(w)
	row := func(name string, b, e float64) {
		fmt.Fprintf(w, "%-24s %7.1f%% %7.1f%% %11.1f%% %9.1f%%", name, 100*(1-b/float64(r.bytes)), 100*(1-e/float64(r.lines)),
			100*(1-b/float64(r.bytes)), 100*(1-dd(b, e)/rawDD))
		if gb > 0 {
			f := gb * (1 << 30) / float64(r.bytes)
			fmt.Fprintf(w, "  %.2f, %.2f", b*f/(1<<30)*cloudWatchGB, dd(b, e)*f)
		}
		fmt.Fprintln(w)
	}
	row("as it is", float64(r.bytes), float64(r.lines))
	for _, m := range r.modes {
		row(m.name, float64(m.bytes), float64(m.events))
	}
	fmt.Fprintf(w, "\nquiet drops %d lines. It is only available where the program marks the end of a request.\n", r.modes[len(r.modes)-1].dropped)
	fmt.Fprintln(w, "CloudWatch is ingestion only. Datadog is ingestion plus 15-day indexing on an annual plan.")
}
