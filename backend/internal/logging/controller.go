package logging

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// LogStatus describes the current runtime logging configuration and any
// scheduled automatic level revert.
type LogStatus struct {
	CurrentLevel string     `json:"current_level"`
	StartupLevel string     `json:"startup_level"`
	Format       string     `json:"format"`
	AddSource    bool       `json:"add_source"`
	RevertAt     *time.Time `json:"revert_at,omitempty"`
}

// ParseLevel parses a runtime log level name ("debug", "info", "warn", "error").
func ParseLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("invalid log level %q: use debug, info, warn, or error", raw)
	}
}

// LevelName returns the canonical lowercase name for a slog.Level.
func LevelName(level slog.Level) string {
	switch {
	case level <= slog.LevelDebug:
		return "debug"
	case level < slog.LevelWarn:
		return "info"
	case level < slog.LevelError:
		return "warn"
	default:
		return "error"
	}
}

// Controller manages dynamic in-process log level switching backed by a
// *slog.LevelVar, with optional timed automatic revert to the startup level.
type Controller struct {
	mu           sync.Mutex
	levelVar     *slog.LevelVar
	startupLevel slog.Level
	format       string
	addSource    bool
	revertAt     *time.Time
	timer        *time.Timer
	timerGen     uint64
	closed       bool
	logger       *slog.Logger
}

// NewWithController creates a structured logger backed by a *slog.LevelVar and
// returns a Controller that can switch the log level at runtime without
// restarting the process.
func NewWithController(cfg Config, output io.Writer) (*slog.Logger, *Controller) {
	format := FormatText
	if cfg.Format == FormatJSON {
		format = FormatJSON
	}
	levelVar := new(slog.LevelVar)
	levelVar.Set(cfg.Level)

	ctrl := &Controller{
		levelVar:     levelVar,
		startupLevel: cfg.Level,
		format:       format,
		addSource:    cfg.AddSource,
		logger:       Discard(),
	}
	if output == nil {
		return Discard(), ctrl
	}
	opts := &slog.HandlerOptions{
		Level:       levelVar,
		AddSource:   cfg.AddSource,
		ReplaceAttr: redactAttr,
	}
	var handler slog.Handler
	if format == FormatJSON {
		handler = slog.NewJSONHandler(output, opts)
	} else {
		handler = slog.NewTextHandler(output, opts)
	}
	logger := slog.New(handler)
	ctrl.logger = logger.With("component", "management")
	return logger, ctrl
}

// SetLevel switches the active log level immediately. When duration > 0 and
// level differs from the startup level, the level automatically reverts to the
// startup level after duration elapses. Otherwise any pending revert timer is
// canceled.
func (c *Controller) SetLevel(level slog.Level, duration time.Duration) LogStatus {
	if c == nil {
		return LogStatus{
			CurrentLevel: LevelName(level),
			StartupLevel: LevelName(slog.LevelInfo),
			Format:       FormatText,
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.revertAt = nil
	c.timerGen++
	gen := c.timerGen

	c.levelVar.Set(level)
	if !c.closed && duration > 0 && level != c.startupLevel {
		revertAt := time.Now().UTC().Add(duration)
		c.revertAt = &revertAt
		c.timer = time.AfterFunc(duration, func() {
			c.revert(gen)
		})
	}
	return c.statusLocked()
}

func (c *Controller) revert(gen uint64) {
	c.mu.Lock()
	if c.closed || c.timerGen != gen {
		c.mu.Unlock()
		return
	}
	prev := c.levelVar.Level()
	c.levelVar.Set(c.startupLevel)
	c.revertAt = nil
	c.timer = nil
	logger := c.logger
	startup := c.startupLevel
	c.mu.Unlock()

	if logger != nil {
		logger.Info("management.runtime.log_level_reverted",
			"from_level", LevelName(prev),
			"to_level", LevelName(startup),
		)
	}
}

// Status returns a snapshot of the current logging level, startup defaults,
// format settings, and any pending automatic revert time.
func (c *Controller) Status() LogStatus {
	if c == nil {
		return LogStatus{
			CurrentLevel: LevelName(slog.LevelInfo),
			StartupLevel: LevelName(slog.LevelInfo),
			Format:       FormatText,
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusLocked()
}

func (c *Controller) statusLocked() LogStatus {
	status := LogStatus{
		CurrentLevel: LevelName(c.levelVar.Level()),
		StartupLevel: LevelName(c.startupLevel),
		Format:       c.format,
		AddSource:    c.addSource,
	}
	if c.revertAt != nil {
		copied := c.revertAt.UTC()
		status.RevertAt = &copied
	}
	return status
}

// Close cancels any pending automatic revert timer to prevent resource leaks.
func (c *Controller) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.timerGen++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.revertAt = nil
}
