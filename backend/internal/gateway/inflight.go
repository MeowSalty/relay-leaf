package gateway

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

const (
	defaultInFlightLimit = 200
	maxInFlightLimit     = 200
)

type InFlightQuery struct {
	CallerID     int64
	UpstreamID   int64
	CredentialID int64
	WireModel    string
	Limit        int
}

type InFlightSnapshot struct {
	Scope      string            `json:"scope"`
	CapturedAt time.Time         `json:"captured_at"`
	Total      int               `json:"total"`
	Truncated  bool              `json:"truncated"`
	Items      []InFlightRequest `json:"items"`
}

type InFlightRequest struct {
	ID                string           `json:"id"`
	StartedAt         time.Time        `json:"started_at"`
	ElapsedMs         int64            `json:"elapsed_ms"`
	CallerID          int64            `json:"caller_id,string,omitempty"`
	RequestProfileID  int64            `json:"request_profile_id,string,omitempty"`
	Operation         string           `json:"operation,omitempty"`
	Model             string           `json:"model,omitempty"`
	Stage             string           `json:"stage"`
	AttemptsCompleted int              `json:"attempts_completed"`
	CurrentAttempt    *InFlightAttempt `json:"current_attempt,omitempty"`
}

type InFlightAttempt struct {
	Ordinal      int       `json:"ordinal"`
	StartedAt    time.Time `json:"started_at"`
	ElapsedMs    int64     `json:"elapsed_ms"`
	UpstreamID   int64     `json:"upstream_id,string"`
	CredentialID int64     `json:"credential_id,string"`
	Native       string    `json:"native"`
	Version      string    `json:"version"`
	Operation    string    `json:"operation"`
	WireModel    string    `json:"wire_model,omitempty"`
	Phase        string    `json:"phase"`
	Status       int       `json:"status,omitempty"`
	ResponseMode string    `json:"response_mode,omitempty"`
	TTFBMs       *int64    `json:"ttfb_ms,omitempty"`
	TTFTMs       *int64    `json:"ttft_ms,omitempty"`
}

type activeAttempt struct {
	ordinal      int
	startedAt    time.Time
	upstreamID   int64
	credentialID int64
	native       string
	version      string
	operation    string
	wireModel    string
	phase        string
	status       int
	responseMode string
	ttfbMs       *int64
	ttftMs       *int64
}

type activeRequest struct {
	id        string
	startedAt time.Time

	mu                sync.Mutex
	callerID          int64
	requestProfileID  int64
	operation         string
	model             string
	stage             string
	attemptsCompleted int
	currentAttempt    *activeAttempt
}

func (a *activeRequest) setOperation(op string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.operation = op
	a.mu.Unlock()
}

func (a *activeRequest) setStage(stage string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.stage = stage
	a.mu.Unlock()
}

func (a *activeRequest) setCaller(callerID int64, stage string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.callerID = callerID
	a.stage = stage
	a.mu.Unlock()
}

func (a *activeRequest) setProfile(profileID int64, stage string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.requestProfileID = profileID
	a.stage = stage
	a.mu.Unlock()
}

func (a *activeRequest) setModel(model, stage string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.model = model
	if stage != "" {
		a.stage = stage
	}
	a.mu.Unlock()
}

func (a *activeRequest) beginAttempt(ordinal int, startedAt time.Time, upstreamID, credentialID int64, native, version, op, wireModel string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.stage = "attempt"
	a.currentAttempt = &activeAttempt{
		ordinal:      ordinal,
		startedAt:    startedAt.UTC(),
		upstreamID:   upstreamID,
		credentialID: credentialID,
		native:       native,
		version:      version,
		operation:    op,
		wireModel:    wireModel,
		phase:        "waiting_response",
	}
	a.mu.Unlock()
}

func (a *activeRequest) setResponseHeaders(status int, responseMode string, ttfbMs int64) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.currentAttempt != nil {
		a.currentAttempt.status = status
		a.currentAttempt.responseMode = responseMode
		v := ttfbMs
		a.currentAttempt.ttfbMs = &v
		if a.currentAttempt.phase == "waiting_response" {
			a.currentAttempt.phase = "response_headers"
		}
	}
	a.mu.Unlock()
}

func (a *activeRequest) setFirstEvent(ttftMs int64) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.currentAttempt != nil {
		v := ttftMs
		a.currentAttempt.ttftMs = &v
		if a.currentAttempt.responseMode == "sse" {
			a.currentAttempt.phase = "streaming"
		}
	}
	a.mu.Unlock()
}

func (a *activeRequest) setDelivering() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.stage = "delivery"
	if a.currentAttempt != nil {
		if a.currentAttempt.responseMode == "sse" {
			a.currentAttempt.phase = "streaming"
		} else {
			a.currentAttempt.phase = "delivering"
		}
	}
	a.mu.Unlock()
}

func (a *activeRequest) finishAttempt() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.currentAttempt != nil {
		a.attemptsCompleted++
		a.currentAttempt = nil
	}
	a.mu.Unlock()
}

func (a *activeRequest) snapshot(now time.Time) InFlightRequest {
	a.mu.Lock()
	defer a.mu.Unlock()

	req := InFlightRequest{
		ID:                a.id,
		StartedAt:         a.startedAt,
		ElapsedMs:         max(int64(0), now.Sub(a.startedAt).Milliseconds()),
		CallerID:          a.callerID,
		RequestProfileID:  a.requestProfileID,
		Operation:         a.operation,
		Model:             a.model,
		Stage:             a.stage,
		AttemptsCompleted: a.attemptsCompleted,
	}
	if a.currentAttempt != nil {
		ca := a.currentAttempt
		attempt := &InFlightAttempt{
			Ordinal:      ca.ordinal,
			StartedAt:    ca.startedAt,
			ElapsedMs:    max(int64(0), now.Sub(ca.startedAt).Milliseconds()),
			UpstreamID:   ca.upstreamID,
			CredentialID: ca.credentialID,
			Native:       ca.native,
			Version:      ca.version,
			Operation:    ca.operation,
			WireModel:    ca.wireModel,
			Phase:        ca.phase,
			Status:       ca.status,
			ResponseMode: ca.responseMode,
		}
		if ca.ttfbMs != nil {
			v := *ca.ttfbMs
			attempt.TTFBMs = &v
		}
		if ca.ttftMs != nil {
			v := *ca.ttftMs
			attempt.TTFTMs = &v
		}
		req.CurrentAttempt = attempt
	}
	return req
}

type inFlightTracker struct {
	mu       sync.RWMutex
	requests map[string]*activeRequest
}

func newInFlightTracker() *inFlightTracker {
	return &inFlightTracker{
		requests: make(map[string]*activeRequest),
	}
}

func (t *inFlightTracker) register(id string, startedAt time.Time) *activeRequest {
	if t == nil || id == "" {
		return nil
	}
	entry := &activeRequest{
		id:        id,
		startedAt: startedAt.UTC(),
		stage:     "operation",
	}
	t.mu.Lock()
	t.requests[id] = entry
	t.mu.Unlock()
	return entry
}

func (t *inFlightTracker) unregister(id string) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	delete(t.requests, id)
	t.mu.Unlock()
}

func (t *inFlightTracker) get(id string) *activeRequest {
	if t == nil || id == "" {
		return nil
	}
	t.mu.RLock()
	entry := t.requests[id]
	t.mu.RUnlock()
	return entry
}

func (r *Runtime) InFlight(now time.Time, query InFlightQuery) InFlightSnapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	limit := query.Limit
	if limit <= 0 || limit > maxInFlightLimit {
		limit = defaultInFlightLimit
	}

	snap := InFlightSnapshot{
		Scope:      "current_process",
		CapturedAt: now,
		Items:      []InFlightRequest{},
	}
	if r == nil || r.inFlight == nil {
		return snap
	}

	r.inFlight.mu.RLock()
	entries := make([]*activeRequest, 0, len(r.inFlight.requests))
	for _, entry := range r.inFlight.requests {
		entries = append(entries, entry)
	}
	r.inFlight.mu.RUnlock()

	requireAttempt := query.UpstreamID > 0 || query.CredentialID > 0 || query.WireModel != ""
	items := make([]InFlightRequest, 0, len(entries))
	for _, entry := range entries {
		item := entry.snapshot(now)
		if query.CallerID > 0 && item.CallerID != query.CallerID {
			continue
		}
		if requireAttempt {
			if item.CurrentAttempt == nil {
				continue
			}
			if query.UpstreamID > 0 && item.CurrentAttempt.UpstreamID != query.UpstreamID {
				continue
			}
			if query.CredentialID > 0 && item.CurrentAttempt.CredentialID != query.CredentialID {
				continue
			}
			if query.WireModel != "" && item.CurrentAttempt.WireModel != query.WireModel {
				continue
			}
		}
		items = append(items, item)
	}

	slices.SortFunc(items, func(a, b InFlightRequest) int {
		if order := b.StartedAt.Compare(a.StartedAt); order != 0 {
			return order
		}
		return cmp.Compare(b.ID, a.ID)
	})

	snap.Total = len(items)
	if len(items) > limit {
		items = items[:limit]
		snap.Truncated = true
	}
	snap.Items = items
	return snap
}
