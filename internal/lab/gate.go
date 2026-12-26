package lab

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/thejusdutt/pennylog"
)

// The gate reads events the way a person or a log product would: with a
// plain JSON parser and the rules printed in the README, sharing no code with
// the library.

type rec struct {
	raw       []byte // untouched original, or nil
	ts        int64
	hasTS     bool
	level     string
	msg       string
	fields    map[string]string
	repeat    int
	fromGroup bool
}

type kv struct{ k, v string }

func object(b []byte) ([]kv, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, errors.New("not an object")
	}
	var out []kv
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, kv{k.(string), string(v)})
	}
	return out, nil
}

func isTime(k string) bool {
	return k == "timestamp" || k == "time" || k == "ts" || k == "@timestamp" || k == "Time"
}

func toRec(b []byte) (r rec, err error) {
	kvs, err := object(b)
	if err != nil {
		return r, err
	}
	r = rec{raw: b, fields: map[string]string{}, repeat: 1}
	for _, f := range kvs {
		switch {
		case isTime(f.k) && !r.hasTS:
			t, err := time.Parse(time.RFC3339Nano, strings.Trim(f.v, `"`))
			if err != nil {
				return r, err
			}
			r.ts, r.hasTS = t.UnixNano(), true
		case f.k == "level":
			r.level = f.v
		case f.k == "message" || f.k == "msg":
			r.msg = f.v
		default:
			r.fields[f.k] = f.v
		}
	}
	return r, nil
}

// expand turns an event into the lines it stands for. Fields in front of
// "message" hold for every line; those after it belong to the last line.
func expand(ev []byte) ([]rec, error) {
	kvs, err := object(ev)
	if err != nil {
		return []rec{{raw: ev, repeat: 1}}, nil // plain text
	}
	var before string
	last := rec{fields: map[string]string{}, fromGroup: true, repeat: 1}
	common := map[string]string{}
	seen := false
	for _, f := range kvs {
		switch {
		case f.k == "before":
			before = f.v
		case f.k == "repeat":
			fmt.Sscan(f.v, &last.repeat)
		case isTime(f.k):
			t, err := time.Parse(time.RFC3339Nano, strings.Trim(f.v, `"`))
			if err != nil {
				return nil, err
			}
			last.ts, last.hasTS = t.UnixNano(), true
		case f.k == "level":
			last.level = f.v
		case f.k == "message" || f.k == "msg":
			if f.v != `""` {
				last.msg = f.v
			}
			seen = true
		default:
			last.fields[f.k] = f.v
			if !seen {
				common[f.k] = f.v
			}
		}
	}
	if before == "" {
		r, err := toRec(ev)
		if last.repeat > 1 {
			last.fields = r.fields
			delete(last.fields, "repeat")
			return []rec{last}, err
		}
		return []rec{r}, err
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(before), &arr); err != nil {
		return nil, err
	}
	var out []rec
	for _, a := range arr {
		kvs, err := object(a)
		if err != nil {
			return nil, err
		}
		r := rec{level: last.level, fields: map[string]string{}, fromGroup: true, repeat: 1}
		for k, v := range common {
			r.fields[k] = v
		}
		for _, f := range kvs {
			switch f.k {
			case "t":
				var ms float64
				fmt.Sscan(f.v, &ms)
				r.ts, r.hasTS = last.ts+int64(math.Round(ms*1e6)), true
			case "level":
				r.level = f.v
			case "msg":
				r.msg = f.v
			case "repeat":
				fmt.Sscan(f.v, &r.repeat)
			default:
				r.fields[f.k] = f.v
			}
		}
		out = append(out, r)
	}
	return append(out, last), nil
}

func (r *rec) equal(o *rec) error {
	if r.level != o.level || r.msg != o.msg || r.hasTS != o.hasTS {
		return fmt.Errorf("level, message or time differ: %s %s / %s %s", r.level, r.msg, o.level, o.msg)
	}
	if d := r.ts - o.ts; d < -500 || d > 500 {
		return fmt.Errorf("time off by %d ns", d)
	}
	if len(r.fields) != len(o.fields) {
		return fmt.Errorf("%d fields, want %d", len(o.fields), len(r.fields))
	}
	for k, v := range r.fields {
		if o.fields[k] != v {
			return fmt.Errorf("field %s: %s, want %s", k, o.fields[k], v)
		}
	}
	return nil
}

// blob reports a long unbroken run that is not in the input, the mark of an
// encoded body.
func blob(ev []byte, in map[string]bool) bool {
	for _, w := range bytes.FieldsFunc(ev, func(c rune) bool { return strings.ContainsRune(` "{}[],:=/\.&;()`, c) }) {
		if len(w) > 80 && !in[string(w)] {
			return true
		}
	}
	return false
}

// Gate checks what the README promises for a mode.
func Gate(m *Mode, o *pennylog.Options, s Stream, evs [][]byte, st pennylog.Stats) error {
	lossy := o.Collapse || o.MaxValue > 0 || o.TimeDigits > 0 || len(o.Drop) > 0
	in, inLines, out := 0, 0, 0
	words := map[string]bool{}
	reqs := map[string][]Op{} // by request, in order
	failed := map[int]bool{}
	var plain [][]byte
	for _, op := range s {
		if op.Line == nil {
			continue
		}
		in += len(op.Line)
		inLines++
		for _, w := range bytes.FieldsFunc(op.Line, func(c rune) bool { return strings.ContainsRune(` "{}[],:=/\.&;()`, c) }) {
			if len(w) > 80 {
				words[string(w)] = true
			}
		}
		if op.Plain {
			plain = append(plain, op.Line)
			failed[op.Req] = true
		}
	}
	for _, e := range evs {
		out += len(e)
		if e[0] == '{' && !json.Valid(e) {
			return fmt.Errorf("invalid JSON: %.200s", e)
		}
		if blob(e, words) {
			return fmt.Errorf("encoded text in output: %.200s", e)
		}
	}
	if out > in {
		return fmt.Errorf("output %d larger than input %d", out, in)
	}
	if int(st.LinesIn) != inLines {
		return fmt.Errorf("stats count %d lines, want %d", st.LinesIn, inLines)
	}
	// Every WARN and above is an event of its own, in order.
	i := 0
	for _, e := range evs {
		if i < len(plain) && bytes.Equal(e, plain[i]) {
			i++
		}
	}
	if i != len(plain) {
		return fmt.Errorf("WARN line missing or changed: %.200s", plain[i])
	}

	// Key lines by request id field, or as one sequence when unknown.
	key := func(f map[string]string, raw []byte) string {
		for _, k := range append([]string{"request_id"}, o.GroupBy...) {
			if v := f[k]; v != "" && v != `""` && v != "null" {
				return k + v
			}
		}
		return ""
	}
	ids := map[int]string{}
	for _, op := range s {
		if op.Line == nil {
			continue
		}
		k := ""
		if op.Line[0] == '{' {
			r, err := toRec(op.Line)
			if err != nil {
				return fmt.Errorf("input: %w", err)
			}
			k = key(r.fields, op.Line)
		}
		ids[op.Req] = k
		reqs[k] = append(reqs[k], op)
	}
	got := map[string][]rec{}
	dropped := 0
	droppedBy := map[string]int{}
	for _, e := range evs {
		rs, err := expand(e)
		if err != nil {
			return fmt.Errorf("event %.200s: %w", e, err)
		}
		for _, r := range rs {
			k := key(r.fields, r.raw)
			if d := r.fields["dropped"]; d != "" {
				var n int
				fmt.Sscan(d, &n)
				dropped += n
				droppedBy[k] += n
			}
			got[k] = append(got[k], r)
		}
	}
	if dropped != int(st.LinesDropped) {
		return fmt.Errorf("output says %d dropped, stats say %d", dropped, st.LinesDropped)
	}
	for r, k := range ids {
		if failed[r] && droppedBy[k] > 0 && r != 0 {
			return fmt.Errorf("failed request %s lost %d lines", k, droppedBy[k])
		}
	}
	for k, ops := range reqs {
		n := 0
		for _, r := range got[k] {
			n += r.repeat
		}
		if n+droppedBy[k] != len(ops) {
			return fmt.Errorf("request %s: %d lines + %d dropped, want %d", k, n, droppedBy[k], len(ops))
		}
		if droppedBy[k] > 0 || lossy {
			continue
		}
		for i, op := range ops {
			r := got[k][i]
			if r.raw != nil {
				if !bytes.Equal(r.raw, op.Line) {
					return fmt.Errorf("line changed: %.200s", op.Line)
				}
				continue
			}
			want, _ := toRec(op.Line)
			if err := want.equal(&r); err != nil {
				return fmt.Errorf("request %s line %d: %w", k, i, err)
			}
		}
	}
	return nil
}
