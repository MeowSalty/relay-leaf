package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestParseLevelAndLevelName(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want slog.Level
		name string
	}{
		{"debug", slog.LevelDebug, "debug"},
		{" INFO ", slog.LevelInfo, "info"},
		{"Warn", slog.LevelWarn, "warn"},
		{"ERROR", slog.LevelError, "error"},
	} {
		got, err := ParseLevel(tc.raw)
		if err != nil {
			t.Fatalf("ParseLevel(%q) unexpected error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("ParseLevel(%q) = %v, want %v", tc.raw, got, tc.want)
		}
		if name := LevelName(got); name != tc.name {
			t.Fatalf("LevelName(%v) = %q, want %q", got, name, tc.name)
		}
	}
	for _, invalid := range []string{"", "verbose", "trace", "warning"} {
		if _, err := ParseLevel(invalid); err == nil {
			t.Errorf("ParseLevel(%q) expected error", invalid)
		}
	}
}

func TestControllerHotSwitchAndAutoRevert(t *testing.T) {
	var out safeBuffer
	logger, ctrl := NewWithController(Config{
		Level:     slog.LevelInfo,
		Format:    FormatJSON,
		AddSource: true,
	}, &out)
	defer ctrl.Close()

	st := ctrl.Status()
	if st.CurrentLevel != "info" || st.StartupLevel != "info" || st.Format != FormatJSON || !st.AddSource || st.RevertAt != nil {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	logger.Debug("debug.before")
	if strings.Contains(out.String(), "debug.before") {
		t.Fatalf("debug message should be suppressed at info level: %s", out.String())
	}

	// Switch to debug with a short auto-revert duration.
	st = ctrl.SetLevel(slog.LevelDebug, 120*time.Millisecond)
	if st.CurrentLevel != "debug" || st.RevertAt == nil {
		t.Fatalf("expected debug with revert_at, got %+v", st)
	}
	logger.Debug("debug.active")
	if !strings.Contains(out.String(), "debug.active") {
		t.Fatalf("expected debug message to be emitted after hot switch: %s", out.String())
	}

	// Wait for automatic revert to startup level.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ctrl.Status().CurrentLevel == "info" && ctrl.Status().RevertAt == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st = ctrl.Status()
	if st.CurrentLevel != "info" || st.RevertAt != nil {
		t.Fatalf("expected auto-revert to info, got %+v", st)
	}

	logger.Debug("debug.after_revert")
	if strings.Contains(out.String(), "debug.after_revert") {
		t.Fatalf("debug message should be suppressed after revert: %s", out.String())
	}

	// Verify management.runtime.log_level_reverted was logged.
	foundRevert := false
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if entry["msg"] == "management.runtime.log_level_reverted" &&
			entry["from_level"] == "debug" && entry["to_level"] == "info" {
			foundRevert = true
		}
	}
	if !foundRevert {
		t.Fatalf("expected management.runtime.log_level_reverted log entry, got:\n%s", out.String())
	}

	// Permanent switch clears any pending revert timer.
	st = ctrl.SetLevel(slog.LevelWarn, time.Hour)
	if st.RevertAt == nil {
		t.Fatal("expected revert_at to be set")
	}
	st = ctrl.SetLevel(slog.LevelError, 0)
	if st.CurrentLevel != "error" || st.RevertAt != nil {
		t.Fatalf("expected permanent error without revert_at, got %+v", st)
	}

	// Setting back to startup level ignores duration and clears revert_at.
	st = ctrl.SetLevel(slog.LevelInfo, time.Hour)
	if st.CurrentLevel != "info" || st.RevertAt != nil {
		t.Fatalf("expected info without revert_at when matching startup level, got %+v", st)
	}
}
