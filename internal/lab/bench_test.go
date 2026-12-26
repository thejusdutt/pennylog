package lab

import "testing"

func BenchmarkMix(b *testing.B) {
	ws := Synthetic()
	for _, w := range []*Workload{ws[0], ws[2]} {
		b.Run(w.Name, func(b *testing.B) {
			ms := Baselines()
			n, _ := w.Size()
			b.SetBytes(int64(n))
			for b.Loop() {
				for _, s := range w.Streams {
					k := ms[len(ms)-1].New(true)
					for _, op := range s {
						if op.Line == nil {
							k.Flush()
						} else {
							k.Line(op.Line, op.Plain)
						}
					}
					k.Close()
				}
			}
		})
	}
}
