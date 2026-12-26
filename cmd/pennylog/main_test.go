package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAnalyze(t *testing.T) {
	var in bytes.Buffer
	for i := range 100 {
		fmt.Fprintf(&in, `{"level":"info","request_id":"r%d","message":"start %d","path":"/a"}`+"\n", i, i)
		fmt.Fprintf(&in, `{"level":"info","request_id":"r%d","message":"done","status":200}`+"\n", i)
	}
	fmt.Fprintln(&in, "plain 12")
	r, err := analyze(&in, []string{"request_id"})
	if err != nil {
		t.Fatal(err)
	}
	if r.lines != 201 || r.requests != 100 || r.modes[0].events != 101 || r.templates[0].name != "start *" {
		t.Fatalf("%+v", r)
	}
	var out bytes.Buffer
	r.print(&out, 5, 100)
	if !strings.Contains(out.String(), "as it is") {
		t.Fatal(out.String())
	}
	if r, _ = analyze(strings.NewReader(""), nil); r.lines != 0 {
		t.Fatal(r)
	}
	r.print(&out, 5, 0)
}

func TestRun(t *testing.T) {
	var out bytes.Buffer
	code, err := runCmd([]string{"--", "sh", "-c", `for i in 1 2 3; do echo '{"request_id":"abcdef","message":"m'$i'"}'; done; echo text; exit 3`}, &out)
	if code != 3 || err != nil {
		t.Fatal(code, err)
	}
	want := "text\n" + `{"request_id":"abcdef","message":"m3","before":[{"msg":"m1"},{"msg":"m2"}]}` + "\n"
	if out.String() != want {
		t.Fatalf("got %s", out.String())
	}
	if code, err = runCmd([]string{"--", "/no/such/program"}, &out); code != 127 || err == nil {
		t.Fatal(code, err)
	}
}

// slow takes its time over every write, like a log collector under load.
type slow struct{ bytes.Buffer }

func (s *slow) Write(b []byte) (int, error) {
	if s.Len() == 0 {
		time.Sleep(1500 * time.Millisecond)
	}
	return s.Buffer.Write(b)
}

// What the command wrote just before it ended is in the pipe while the first
// write is still under way. It used to be dropped after a second.
func TestRunSlowOutputLosesNothing(t *testing.T) {
	var out slow
	code, err := runCmd([]string{"--", "sh", "-c", `echo first; sleep 0.2; i=0; while [ $i -lt 2000 ]; do echo "line $i"; i=$((i+1)); done`}, &out)
	if n := strings.Count(out.String(), "\n"); code != 0 || err != nil || n != 2001 {
		t.Fatalf("exit %d, %v, %d lines of 2001", code, err, n)
	}
}

func TestRunForwardsSignals(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "pennylog")
	if b, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%s", b)
	}
	c := exec.Command(bin, "run", "--", "sh", "-c",
		`trap 'echo "{\"request_id\":\"a\",\"message\":\"bye\"}"; exit 0' TERM; echo "{\"request_id\":\"a\",\"message\":\"hi\"}"; while :; do sleep 0.05; done`)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, os.Stderr
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	c.Process.Signal(syscall.SIGTERM)
	if err := c.Wait(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "hi") || !strings.Contains(out.String(), "bye") {
		t.Fatal(out.String())
	}
}

func TestRunChildStates(t *testing.T) {
	line := `echo '{"request_id":"abc","message":"held"}'; `
	for _, c := range []struct {
		name, script string
		code         int
		want         string
	}{
		{"killed", line + `kill -9 $$`, 137, "held"},
		{"grandchild keeps stdout", line + `sleep 6 2>/dev/null & exit 4`, 4, "held"},
		{"unfinished line", `printf 'no newline'`, 0, "no newline"},
	} {
		var out bytes.Buffer
		start := time.Now()
		code, _ := runCmd([]string{"--", "sh", "-c", c.script}, &out)
		if code != c.code || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: code %d, output %q", c.name, code, out.String())
		}
		if time.Since(start) > 5*time.Second {
			t.Errorf("%s: took %v", c.name, time.Since(start))
		}
	}
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

// The child must not block when our output fails.
func TestRunOutputFails(t *testing.T) {
	done := make(chan int)
	go func() {
		code, err := runCmd([]string{"--", "sh", "-c", `i=0; while [ $i -lt 20000 ]; do echo "line $i"; i=$((i+1)); done; exit 7`}, full{})
		if err == nil {
			t.Error("error lost")
		}
		done <- code
	}()
	select {
	case code := <-done:
		if code != 7 {
			t.Error(code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("child blocked")
	}
}
