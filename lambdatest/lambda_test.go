// Package lambdatest runs a real aws-lambda-go binary against a fake Lambda
// Runtime API and reads its stdout the way CloudWatch would receive it.
package lambdatest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRealRuntime(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fn")
	if out, err := exec.Command("go", "build", "-o", bin, "./fn").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	events := []string{"ok", "warn", "slow-to-deadline", "error", "ok", "panic"}
	var mu sync.Mutex
	next := 0
	results := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /2018-06-01/runtime/invocation/next", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		i := next
		next++
		mu.Unlock()
		if i >= len(events) {
			<-r.Context().Done() // the sandbox is frozen from here on
			return
		}
		timeout := 3 * time.Second
		if events[i] == "slow-to-deadline" {
			timeout = 600 * time.Millisecond
		}
		w.Header().Set("Lambda-Runtime-Aws-Request-Id", fmt.Sprintf("req-%d", i))
		w.Header().Set("Lambda-Runtime-Deadline-Ms", fmt.Sprint(time.Now().Add(timeout).UnixMilli()))
		w.Header().Set("Lambda-Runtime-Invoked-Function-Arn", "arn:aws:lambda:us-east-1:000000000000:function:fn")
		json.NewEncoder(w).Encode(map[string]string{"case": events[i]})
	})
	mux.HandleFunc("POST /2018-06-01/runtime/invocation/{id}/{kind}", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		results[r.PathValue("id")] = r.PathValue("kind") + " " + string(b)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "AWS_LAMBDA_RUNTIME_API="+strings.TrimPrefix(srv.URL, "http://"),
		"_LAMBDA_SERVER_PORT=", "AWS_LAMBDA_FUNCTION_NAME=fn", "AWS_LAMBDA_FUNCTION_MEMORY_SIZE=128",
		"AWS_LAMBDA_FUNCTION_VERSION=1", "AWS_LAMBDA_LOG_GROUP_NAME=g", "AWS_LAMBDA_LOG_STREAM_NAME=s")
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var lines []string
	done := make(chan bool)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		close(done)
	}()
	kill := time.AfterFunc(20*time.Second, func() { cmd.Process.Kill() })
	defer kill.Stop()
	<-done // the panic ends the process
	cmd.Wait()

	by := map[string][]map[string]any{}
	for _, l := range lines {
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%v: %s", err, l)
		}
		id, _ := m["request_id"].(string)
		by[id] = append(by[id], m)
		t.Log(l)
	}
	count := func(id string) (n int) {
		for _, m := range by[id] {
			b, _ := m["before"].([]any)
			n += 1 + len(b)
		}
		return
	}
	for _, c := range []struct {
		id            string
		events, lines int
	}{{"req-0", 1, 3}, {"req-1", 3, 5}, {"req-2", 2, 3}, {"req-3", 1, 3}, {"req-4", 1, 3}, {"req-5", 1, 2}} {
		if len(by[c.id]) != c.events || count(c.id) != c.lines {
			t.Errorf("%s: %d events with %d lines, want %d with %d", c.id, len(by[c.id]), count(c.id), c.events, c.lines)
		}
	}
	reported := 0
	for _, m := range by[""] {
		if s, _ := m["message"].(string); strings.HasPrefix(s, `{"errorMessage":`) {
			reported++
			if m["level"] != "ERROR" {
				t.Errorf("runtime error report at level %v", m["level"])
			}
		}
	}
	if reported != 2 {
		t.Errorf("%d runtime error reports, want 2", reported)
	}
	if !strings.Contains(results["req-3"], "handler failed") {
		t.Errorf("error lost: %q", results["req-3"])
	}
	if !strings.Contains(results["req-5"], "boom") || !strings.Contains(results["req-5"], "main.go") {
		t.Errorf("panic or its stack trace lost: %q", results["req-5"])
	}
}
