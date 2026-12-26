package codec

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"os"
	"testing"
)

func frames(tb testing.TB, lines int) [][]byte {
	f, err := os.Open("../lab/testdata/gotest.jsonl.gz")
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	z, _ := gzip.NewReader(f)
	sc := bufio.NewScanner(z)
	var out [][]byte
	var cur []byte
	n := 0
	for sc.Scan() {
		cur = append(append(cur, sc.Bytes()...), '\n')
		if n++; n%lines == 0 {
			out = append(out, bytes.Clone(cur))
			cur = cur[:0]
		}
	}
	return out
}

func BenchmarkEncode(b *testing.B) {
	fr := frames(b, 8)[:2000]
	total, size := 0, 0
	for b.Loop() {
		m := New()
		total, size = 0, 0
		for _, f := range fr {
			z, ok := m.Encode(nil, f, nil)
			if !ok {
				b.Fatal("encode")
			}
			m.Commit()
			if m.History() > 128<<10 {
				m.Freeze()
			}
			total += len(f)
			size += len(z)
		}
	}
	b.SetBytes(int64(total))
	b.ReportMetric(100*float64(size)/float64(total), "%size")
}
