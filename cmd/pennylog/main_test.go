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
