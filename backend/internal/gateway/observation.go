package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"strconv"
	"strings"
	"sync"
	"time"
)

type capturedBody struct {
	io.ReadCloser
	capture      *observation.Capture
	complete     bool
	readErr      error
	onFirstEvent func(time.Time)
}

func (body *capturedBody) Read(buffer []byte) (int, error) {
	n, err := body.ReadCloser.Read(buffer)
	if n > 0 {
		_, _ = body.capture.Write(buffer[:n])
		if body.onFirstEvent != nil {
			if firstAt := body.capture.FirstEventAt(); !firstAt.IsZero() {
				cb := body.onFirstEvent
				body.onFirstEvent = nil
				cb(firstAt)
			}
		}
	}
	if err == io.EOF {
		body.complete = true
	} else if err != nil && body.readErr == nil {
		body.readErr = err
	}
	return n, err
}

func (r *Runtime) observationReclaimInterval() time.Duration {
	sec := r.SystemSettings().Cleanup.ObservationReclaimIntervalSec
	if sec < 10 {
		sec = 60
	}
	return time.Duration(sec) * time.Second
}

func (r *Runtime) trimObservationsOnce(ctx context.Context, now time.Time) {
	limited, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := r.store.TrimObservations(limited, now)
	cancel()
	if errors.Is(err, database.ErrDatabaseUninitialized) {
		return
	}
	r.NoteMaintenanceResult("observations_trim", 0, err)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		r.observationLogger().Warn("observation.trim_failed",
			"err", logging.SanitizeError(err),
		)
	} else if r.observationLogger().Enabled(ctx, slog.LevelDebug) {
		r.observationLogger().Debug("observation.trimmed")
	}
}

const (
	observationBatchMaxSize  = 64
	observationBatchMaxWait  = 150 * time.Millisecond
	observationDrainTimeout  = 2 * time.Second
	observationBatchSaveWait = 5 * time.Second
)

func (r *Runtime) flushObservationBatch(ctx context.Context, batch []observation.Request) {
	if len(batch) == 0 {
		return
	}
	records := make([]database.ObservationRecord, 0, len(batch))
	originals := make([]observation.Request, 0, len(batch))
	for _, record := range batch {
		value := struct {
			observation.Request
			UsageViews observation.UsageViews `json:"usage_views"`
		}{Request: record, UsageViews: record.UsageViews()}
		encoded, err := json.Marshal(value)
		if err != nil {
			r.observationGaps.add(record, "encoding_failed")
			r.observationLogger().Warn("observation.encode_failed",
				"request_id", record.ID,
				"err", logging.SanitizeError(err),
			)
			continue
		}
		records = append(records, database.ObservationRecord{
			ID:        record.ID,
			StartedAt: record.StartedAt,
			CallerID:  record.CallerID,
			Detail:    encoded,
		})
		originals = append(originals, record)
	}
	if len(records) == 0 {
		return
	}
	limited, cancel := context.WithTimeout(ctx, observationBatchSaveWait)
	err := r.store.SaveObservations(limited, records)
	cancel()
	if err != nil {
		sanitized := logging.SanitizeError(err)
		unknown := errors.Is(err, database.ErrCommitOutcomeUnknown)
		for _, record := range originals {
			if unknown {
				r.observationLogger().Warn("observation.save_commit_unknown",
					"request_id", record.ID,
					"batch_size", len(originals),
					"err", sanitized,
				)
			} else {
				r.observationGaps.add(record, "save_failed")
				r.observationLogger().Warn("observation.save_failed",
					"request_id", record.ID,
					"batch_size", len(originals),
					"err", sanitized,
				)
			}
		}
	}
}

func (r *Runtime) drainObservationsOnShutdown(initial []observation.Request) {
	drainCtx, cancel := context.WithTimeout(context.Background(), observationDrainTimeout)
	defer cancel()
	batch := initial
	if len(batch) > 0 {
		r.flushObservationBatch(drainCtx, batch)
		batch = batch[:0]
	}
	if drainCtx.Err() != nil {
		return
	}
	for {
		select {
		case record := <-r.observations:
			batch = append(batch, record)
			if len(batch) >= observationBatchMaxSize {
				r.flushObservationBatch(drainCtx, batch)
				batch = batch[:0]
				if drainCtx.Err() != nil {
					return
				}
			}
		default:
			if len(batch) > 0 {
				r.flushObservationBatch(drainCtx, batch)
			}
			return
		}
	}
}

func (r *Runtime) Observe(ctx context.Context) {
	currentInterval := r.observationReclaimInterval()
	reclaim := time.NewTicker(currentInterval)
	defer reclaim.Stop()
	batch := make([]observation.Request, 0, observationBatchMaxSize)
	var batchTimer *time.Timer
	var batchC <-chan time.Time
	stopBatchTimer := func() {
		if batchTimer != nil {
			if !batchTimer.Stop() {
				select {
				case <-batchTimer.C:
				default:
				}
			}
			batchC = nil
		}
	}
	startBatchTimer := func() {
		if batchTimer == nil {
			batchTimer = time.NewTimer(observationBatchMaxWait)
		} else {
			if !batchTimer.Stop() {
				select {
				case <-batchTimer.C:
				default:
				}
			}
			batchTimer.Reset(observationBatchMaxWait)
		}
		batchC = batchTimer.C
	}
	flush := func() {
		stopBatchTimer()
		if len(batch) == 0 {
			return
		}
		r.flushObservationBatch(ctx, batch)
		batch = batch[:0]
	}
	defer stopBatchTimer()

	for {
		select {
		case <-ctx.Done():
			stopBatchTimer()
			r.drainObservationsOnShutdown(batch)
			return
		case now := <-reclaim.C:
			flush()
			r.trimObservationsOnce(ctx, now)
		case <-r.observeWake:
			flush()
			if nextInterval := r.observationReclaimInterval(); nextInterval != currentInterval {
				reclaim.Reset(nextInterval)
				currentInterval = nextInterval
			}
			r.trimObservationsOnce(ctx, time.Now().UTC())
		case <-batchC:
			batchC = nil
			flush()
		case record := <-r.observations:
			batch = append(batch, record)
		drainReady:
			for len(batch) < observationBatchMaxSize {
				select {
				case next := <-r.observations:
					batch = append(batch, next)
				default:
					break drainReady
				}
			}
			if len(batch) >= observationBatchMaxSize {
				flush()
			} else if batchC == nil {
				startBatchTimer()
			}
		}
	}
}

type ObservationGap struct {
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
}

type observationGap struct {
	requestStart time.Time
	attemptFirst time.Time
	attemptLast  time.Time
	reason       string
}

type observationGaps struct {
	mu     sync.Mutex
	recent [256]observationGap
	next   int
}

func (g *observationGaps) add(record observation.Request, reason string) {
	entry := observationGap{requestStart: record.StartedAt, reason: reason}
	for _, attempt := range record.Attempts {
		if attempt.StartedAt.IsZero() {
			continue
		}
		if entry.attemptFirst.IsZero() || attempt.StartedAt.Before(entry.attemptFirst) {
			entry.attemptFirst = attempt.StartedAt
		}
		if attempt.StartedAt.After(entry.attemptLast) {
			entry.attemptLast = attempt.StartedAt
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recent[g.next] = entry
	g.next = (g.next + 1) % len(g.recent)
}

// ObservationCoverage reports evidence that can overlap the query. It carries
// no caller/target attribution and cannot prove coverage of the rest of a range.
func (r *Runtime) ObservationCoverage(since, until, retainedAfter time.Time, attempts bool) []ObservationGap {
	g := &r.observationGaps
	g.mu.Lock()
	defer g.mu.Unlock()
	var gaps []ObservationGap
	for offset := 1; offset <= len(g.recent); offset++ {
		entry := g.recent[(len(g.recent)+g.next-offset)%len(g.recent)]
		if !entry.requestStart.After(retainedAfter) {
			continue
		}
		first, last := entry.requestStart, entry.requestStart
		if attempts {
			first, last = entry.attemptFirst, entry.attemptLast
		}
		if first.IsZero() || (!since.IsZero() && last.Before(since)) || (!until.IsZero() && first.After(until)) {
			continue
		}
		if first.Before(since) {
			first = since
		}
		if !until.IsZero() && last.After(until) {
			last = until
		}
		gaps = append(gaps, ObservationGap{Since: first, Until: last, Reason: entry.reason})
	}
	return gaps
}

type responseDelivery struct {
	http.ResponseWriter
	started  bool
	progress bool
	complete bool
	failed   bool
	onCommit func()
}

type diagnosticPolicy struct {
	text        bool
	secret      []string
	attachments []policyAttachment
	active      *activeRequest
}

func (d diagnosticPolicy) add(record *observation.Request, attempt int, window policy.Window, err error, index int) {
	d.appendEntry(record, attempt, window, err, index, "")
}

func (d diagnosticPolicy) addScoped(record *observation.Request, attempt int, window policy.Window, err error, scope string) {
	d.appendEntry(record, attempt, window, err, -1, scope)
}

func (d diagnosticPolicy) appendEntry(record *observation.Request, attempt int, window policy.Window, err error, index int, scope string) {
	if record == nil || len(record.Diagnostics) >= maxTotalDiagnostics {
		return
	}
	policyCount := 0
	for _, existing := range record.Diagnostics {
		if existing.Source == "" || existing.Source == "policy" {
			policyCount++
		}
	}
	if policyCount >= maxPolicyDiagnostics {
		return
	}
	entry := observation.Diagnostic{
		Source:    "policy",
		Attempt:   attempt,
		Scope:     scope,
		Window:    string(window),
		Category:  policyFailureCategory(err),
		At:        diagnosticTimestamp(record.StartedAt),
		TextState: "disabled",
	}
	if scope == "" && index >= 0 && index < len(d.attachments) {
		active := d.attachments[index]
		entry.OwnerKind = active.owner.OwnerKind
		if active.owner.OwnerID > 0 {
			entry.OwnerID = strconv.FormatInt(active.owner.OwnerID, 10)
		}
		entry.Position = active.position
		if active.owner.PolicyID > 0 {
			entry.PolicyID = strconv.FormatInt(active.owner.PolicyID, 10)
		}
		entry.Revision = active.content
	}
	if d.text {
		var structured *policy.Error
		if errors.As(err, &structured) {
			entry.Text, entry.TextState = logging.SanitizeText(structured.DiagnosticText()), "saved"
			for _, secret := range d.secret {
				if secret != "" {
					entry.Text = strings.ReplaceAll(entry.Text, secret, "[redacted]")
				}
			}
			if truncated, wasTruncated := truncateUTF8(entry.Text, maxDiagnosticTextBytes); wasTruncated {
				entry.Text = truncated
				entry.Truncated = true
			}
		} else {
			entry.TextState = "unavailable"
		}
	}
	record.Diagnostics = append(record.Diagnostics, entry)
	d.active.addDiagnostic(entry)
}

func (d *responseDelivery) Write(body []byte) (int, error) {
	n, err := d.ResponseWriter.Write(body)
	d.failed = d.failed || err != nil
	d.progress = d.progress || n > 0
	return n, err
}

func (d *responseDelivery) Unwrap() http.ResponseWriter { return d.ResponseWriter }

func (d *responseDelivery) FlushError() error {
	err := http.NewResponseController(d.ResponseWriter).Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return err
	}
	d.failed = d.failed || err != nil
	d.progress = d.progress || err == nil
	return err
}

func finishDelivery(w http.ResponseWriter) {
	if delivery, ok := w.(*responseDelivery); ok {
		delivery.complete = true
	}
}

func commitUpstream(w http.ResponseWriter, response *http.Response) {
	if delivery, ok := w.(*responseDelivery); ok {
		delivery.started = true
		if delivery.onCommit != nil {
			cb := delivery.onCommit
			delivery.onCommit = nil
			cb()
		}
	}
	copyHeaders(w.Header(), response.Header)
	w.WriteHeader(response.StatusCode)
}
