package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServeInvalidLogConfig(t *testing.T) {
	cfg := database.Config{SQLitePath: filepath.Join(t.TempDir(), "test.db")}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"serve", "--listen", "127.0.0.1:0", "--log-level", "verbose"}, cfg, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("invalid --log-level exit = %d, want 2; stderr = %q", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}

	t.Setenv("RELAY_LEAF_LOG_FORMAT", "xml")
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"serve", "--listen", "127.0.0.1:0"}, cfg, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("invalid RELAY_LEAF_LOG_FORMAT exit = %d, want 2; stderr = %q", code, stderr.String())
	}
}

func TestServeJSONLifecycleAndAdminSilence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "serve.db")
	cfg := database.Config{SQLitePath: dbPath}
	t.Setenv("RELAY_LEAF_LOG_LEVEL", "debug")
	t.Setenv("RELAY_LEAF_LOG_FORMAT", "json")

	// Admin CLI remains silent even when RELAY_LEAF_LOG_LEVEL=debug.
	var adminOut, adminErr bytes.Buffer
	read := func() ([]byte, error) { return []byte("test password"), nil }
	if code := run(context.Background(), []string{"admin", "init", "--username", "admin"}, cfg, read, &adminOut, &adminErr); code != 0 || adminOut.String() != "initialized\n" || adminErr.Len() != 0 {
		t.Fatalf("admin init = %d, stdout = %q, stderr = %q", code, adminOut.String(), adminErr.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "--listen", "127.0.0.1:0"}, cfg, nil, &stdout, &stderr)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(stdout.String(), "Listening on ") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(stdout.String(), "Listening on ") {
		cancel()
		<-done
		t.Fatalf("serve did not emit Listening on; stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	cancel()
	code := <-done
	if code != 0 {
		t.Fatalf("serve exit = %d, stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), `"level"`) {
		t.Fatalf("stdout polluted with JSON logs: %q", stdout.String())
	}

	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	seen := make(map[string]bool)
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("stderr line is not valid JSON: %q (%v)", line, err)
		}
		if msg, ok := entry["msg"].(string); ok {
			seen[msg] = true
		}
	}
	for _, want := range []string{
		"server.starting",
		"server.db_opened",
		"server.initial_refresh_completed",
		"server.started",
		"server.shutdown_starting",
		"server.stopped",
	} {
		if !seen[want] {
			t.Errorf("missing lifecycle event %q in stderr:\n%s", want, stderr.String())
		}
	}
}
