// Command lab prints cost tables for the workloads in internal/lab and fails
// when any mode breaks the gate.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/thejusdutt/pennylog/internal/lab"
)

func main() {
	data := flag.String("data", "internal/lab/testdata", "directory with gotest.jsonl.gz")
	hub := flag.String("loghub", "", "checkout of github.com/logpai/loghub")
	reps := flag.Int("reps", 1, "timing repetitions")
	par := flag.Int("p", 4, "cells run at once; use 1 for real CPU numbers")
	only := flag.String("m", "", "only modes containing this text")
	wl := flag.String("w", "", "only workloads containing this text")
	brief := flag.Bool("brief", false, "print failures only")
	flag.Parse()

	ws := lab.Synthetic()
	g, err := lab.GoTest(*data)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ws = append(ws, g)
	if *hub != "" {
		h, err := lab.Loghub(*hub)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		ws = append(ws, h...)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, *par)
	rows := make([][]*lab.Result, len(ws))
	for i, w := range ws {
		if !strings.Contains(w.Name, *wl) {
			continue
		}
		for _, m := range lab.Modes() {
			if !strings.Contains(m.Name, *only) {
				continue
			}
			j := len(rows[i])
			rows[i] = append(rows[i], nil)
			wg.Add(1)
			go func() {
				sem <- struct{}{}
				defer func() { <-sem; wg.Done() }()
				rows[i][j] = lab.Run(m, w, *reps)
			}()
			if *par == 1 {
				wg.Wait()
			}
		}
	}
	wg.Wait()
	bad := false
	for i, w := range ws {
		if len(rows[i]) == 0 {
			continue
		}
		kind := "real"
		if w.Synthetic {
			kind = "synthetic"
		} else if strings.HasSuffix(w.Name, "-as-json") {
			kind = "real lines, re-encoded as JSON by the lab"
		}
		n, l := w.Size()
		if !*brief {
			fmt.Printf("\n%s (%s, %d lines, %d bytes)\n%-28s %9s %7s %7s %7s %7s %7s %7s %7s\n", w.Name, kind, l, n, "saved, %", "out bytes", "events", "bytes", "events", "cw k0", "cw k26", "datadog", "us/line")
		}
		for _, r := range rows[i] {
			if r.Err != nil {
				fmt.Printf("%-28s %s GATE FAILED: %v\n", r.Mode, r.Workload, r.Err)
				bad = true
			} else if !*brief {
				fmt.Printf("%-28s %9d %7d %7.1f %7.1f %7.1f %7.1f %7.1f %7.2f\n", r.Mode, r.Out, r.Events,
					100*(1-float64(r.Out)/float64(r.In)), 100*(1-float64(r.Events)/float64(r.LinesIn)),
					100*r.CloudWatch(0), 100*r.CloudWatch(26), 100*r.Datadog(), float64(r.CPU.Nanoseconds())/1e3/float64(r.LinesIn))
			}
		}
	}
	if bad {
		os.Exit(1)
	}
}
