// Command lab prints cost tables for the workloads in internal/lab.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"

	"pennylog/internal/lab"
)

func main() {
	data := flag.String("data", "internal/lab/testdata", "directory with gotest.jsonl.gz")
	hub := flag.String("loghub", "", "checkout of github.com/logpai/loghub")
	reps := flag.Int("reps", 1, "timing repetitions")
	brief := flag.Bool("brief", false, "one line per method: ratios, then CPU")
	par := flag.Int("p", 4, "cells run at once; use 1 for real CPU numbers")
	only := flag.String("m", "", "only methods containing this text (comma separated)")
	wl := flag.String("w", "", "only workloads containing this text")
	flag.Parse()

	plain := lab.PlainLine
	ws := lab.Synthetic()
	g, err := lab.GoTest(*data, plain)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ws = append(ws, g)
	if *hub != "" {
		h, err := lab.Loghub(*hub, plain)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		ws = append(ws, h...)
	}
	type cell struct {
		w *lab.Workload
		r *lab.Result
	}
	var cells []*cell
	var wg sync.WaitGroup
	sem := make(chan struct{}, *par)
	for _, w := range ws {
		if !strings.Contains(w.Name, *wl) {
			continue
		}
		for _, m := range lab.Baselines() {
			ok := *only == ""
			for _, p := range strings.Split(*only, ",") {
				ok = ok || strings.Contains(m.Name, p)
			}
			if !ok {
				continue
			}
			c := &cell{w: w}
			cells = append(cells, c)
			wg.Add(1)
			go func() {
				sem <- struct{}{}
				defer func() { <-sem; wg.Done() }()
				c.r = lab.Run(m, w, *reps)
			}()
		}
	}
	wg.Wait()
	if *brief {
		for _, m := range lab.Baselines() {
			line, seen, hb, hr := "", false, 0, 0
			var us, raw float64
			for _, c := range cells {
				if c.r.Method != m.Name {
					continue
				}
				seen = true
				if c.r.Err != nil {
					fmt.Println("GATE FAILED", c.r.Workload, c.r.Err)
				}
				us += float64(c.r.CPU.Microseconds())
				raw += float64(c.r.RawBytes)
				if strings.HasPrefix(c.w.Name, "loghub") {
					hb, hr = hb+c.r.Bytes, hr+c.r.RawBytes
					continue
				}
				line += fmt.Sprintf("%s %.3f  ", c.w.Name, 100*float64(c.r.Bytes)/float64(c.r.RawBytes))
			}
			if seen {
				fmt.Printf("%-24s %s loghub %.3f  us/KB %.0f\n", m.Name, line, 100*float64(hb)/float64(max(hr, 1)), us/raw*1024)
			}
		}
		return
	}
	last := ""
	bad := false
	sum := map[string][2]int{}
	for _, c := range cells {
		r := c.r
		if r.Workload != last && !strings.HasPrefix(r.Workload, "loghub") {
			kind := "real"
			if c.w.Synthetic {
				kind = "synthetic"
			}
			n, l := c.w.Size()
			fmt.Printf("\n%s (%s, %d lines, %d bytes)\n%-32s %10s %8s %7s %8s %8s %8s\n", r.Workload, kind, l, n, "method", "bytes", "events", "ratio", "us/KB", "save k0", "save k26")
			last = r.Workload
		}
		if r.Err != nil {
			fmt.Printf("%-32s %s GATE FAILED: %v\n", r.Method, r.Workload, r.Err)
			bad = true
			continue
		}
		if strings.HasPrefix(r.Workload, "loghub") {
			s := sum[r.Method]
			sum[r.Method] = [2]int{s[0] + r.Bytes, s[1] + r.RawBytes}
			if *wl == "" {
				continue
			}
		}
		fmt.Printf("%-32s %10d %8d %6.2f%% %8.1f %7.2f%% %7.2f%% %s\n", r.Method, r.Bytes, r.Events, 100*float64(r.Bytes)/float64(r.RawBytes),
			float64(r.CPU.Microseconds())/float64(r.RawBytes)*1024, 100*r.Saving(0), 100*r.Saving(26), strings.TrimPrefix(r.Workload, last))
	}
	if len(sum) > 0 {
		fmt.Println("\nloghub, 16 real system logs, total")
		for _, m := range lab.Baselines() {
			if s, ok := sum[m.Name]; ok {
				fmt.Printf("%-32s %10d %6.2f%%\n", m.Name, s[0], 100*float64(s[0])/float64(s[1]))
			}
		}
	}
	if bad {
		os.Exit(1)
	}
}
