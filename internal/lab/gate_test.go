package lab

import (
	"bytes"
	"testing"

	"github.com/thejusdutt/pennylog"
)

// Each mutation breaks one promise. The gate must object to every one.
func TestGateCatches(t *testing.T) {
	s := LambdaAPI("x", 1, 1, 120).Streams[0]
	find := func(evs [][]byte, sub string) int {
		for i, e := range evs {
			if bytes.Contains(e, []byte(sub)) {
				return i
			}
		}
		t.Fatalf("no event with %s", sub)
		return 0
	}
	rep := func(a, b string) func([][]byte) [][]byte {
		return func(evs [][]byte) [][]byte {
			i := find(evs, a)
			evs[i] = bytes.Replace(evs[i], []byte(a), []byte(b), 1)
			return evs
		}
	}
	cases := []struct {
		name  string
		quiet bool
		mut   func([][]byte) [][]byte
	}{
		{"event lost", false, func(e [][]byte) [][]byte { return append(e[:3:3], e[4:]...) }},
		{"event doubled", false, func(e [][]byte) [][]byte { return append(e, e[2]) }},
		{"message changed", false, rep(`"msg":"auth ok"`, `"msg":"auth OK"`)},
		{"level lost", false, rep(`"level":"DEBUG",`, ``)},
		{"field lost", false, rep(`"scope":"orders:read orders:write",`, ``)},
		{"field value changed", false, rep(`"items":1`, `"items":2`)},
		{"time off by 2 us", false, func(e [][]byte) [][]byte {
			i := bytes.Index(e[0], []byte(`"t":-`)) + 5
			e[0][i] ^= 1
			return e
		}},
		{"shared field moved behind message", false, func(e [][]byte) [][]byte {
			i := bytes.Index(e[0], []byte(`"request_id"`))
			j := i + bytes.IndexByte(e[0][i:], ',') + 1
			f := bytes.Clone(e[0][i:j])
			x := append(bytes.Clone(e[0][:i]), e[0][j:]...)
			k := bytes.Index(x, []byte(`"before"`))
			e[0] = append(append(bytes.Clone(x[:k]), f...), x[k:]...)
			return e
		}},
		{"lines swapped", false, func(e [][]byte) [][]byte {
			i := bytes.Index(e[0], []byte(`{"t":`))
			j := i + bytes.Index(e[0][i:], []byte(`},{`)) + 1
			k := j + 1 + bytes.Index(e[0][j+1:], []byte(`}`)) + 1
			e[0] = append(append(append(append(bytes.Clone(e[0][:i]), e[0][j+1:k]...), ','), e[0][i:j]...), e[0][k:]...)
			return e
		}},
		{"broken JSON", false, func(e [][]byte) [][]byte { e[1] = e[1][:len(e[1])-1]; return e }},
		{"encoded body", false, func(e [][]byte) [][]byte {
			e[1] = append(e[1][:len(e[1])-1:len(e[1])-1], []byte(`,"z":"`+string(bytes.Repeat([]byte("Q7x"), 40))+`"}`)...)
			return e
		}},
		{"error line folded away", false, func(e [][]byte) [][]byte {
			i := find(e, `"level":"ERROR"`)
			return append(e[:i:i], e[i+1:]...)
		}},
		{"error line changed", false, rep(`"attempt":3`, `"attempt":4`)},
		{"dropped count wrong", true, rep(`"dropped":6`, `"dropped":5`)},
		{"grew", false, func(e [][]byte) [][]byte {
			return append(e, bytes.Repeat([]byte("x "), 60000))
		}},
	}
	for _, c := range cases {
		o := &pennylog.Options{Quiet: c.quiet}
		m := &Mode{Name: c.name, Opts: o}
		cp := &capture{keep: true}
		st := play(cp, o, s).Stats()
		if err := Gate(m, o, s, cp.events, st); err != nil {
			t.Fatalf("%s: unmutated output fails: %v", c.name, err)
		}
		if err := Gate(m, o, s, c.mut(cp.events), st); err == nil {
			t.Errorf("gate misses: %s", c.name)
		} else {
			t.Logf("%s: %.90s", c.name, err)
		}
	}
}

func TestGateCatchesLossOnFailure(t *testing.T) {
	// A failed request that lost lines although the counts add up.
	s := LambdaAPI("x", 1, 1, 200).Streams[0]
	var fail int
	for _, op := range s {
		if op.Plain {
			fail = op.Req
			break
		}
	}
	soft := append(Stream{}, s...)
	for i := range soft {
		if soft[i].Req == fail {
			soft[i].Plain = false
			if soft[i].Line != nil {
				soft[i].Line = bytes.Replace(soft[i].Line, []byte(`"ERROR"`), []byte(`"INFO"`), 1)
			}
		}
	}
	o := &pennylog.Options{Quiet: true, KeepOneIn: -1}
	c := &capture{keep: true}
	st := play(c, o, soft).Stats()
	for i := range soft {
		soft[i].Plain = s[i].Plain
	}
	if err := Gate(&Mode{Opts: o}, o, soft, c.events, st); err == nil {
		t.Error("gate misses a failed request without its trail")
	}
}
