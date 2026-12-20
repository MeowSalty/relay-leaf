package database

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
	"unicode/utf8"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/attemptobservation"
	"relay-leaf/backend/internal/database/ent/observationattemptrollup"
	"relay-leaf/backend/internal/database/ent/observationerrorrollup"
	"relay-leaf/backend/internal/database/ent/observationrequestrollup"
	"relay-leaf/backend/internal/database/ent/observationretention"
	"relay-leaf/backend/internal/database/ent/requestobservation"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
)

const observationTTL = 7 * 24 * time.Hour
const observationTextTTL = 24 * time.Hour
const observationRollup5mTTL = 48 * time.Hour
const observationRollup1hTTL = 90 * 24 * time.Hour
const maxSavedObservations = 100_000
const observationReclaimBatch = 256
const observationInsertChunk = 50
const observationExactCountThreshold = 1024

var ErrInvalidObservationRange = errors.New("invalid observation time range")

type ObservationRecord struct {
	ID        string
	StartedAt time.Time
	CallerID  int64
	Detail    json.RawMessage
}

type ObservationQuery struct {
	Since, Until     time.Time
	CallerID         int64
	RequestProfileID int64
	Operation        string
	Model            string
	ReasoningEffort  string
	Outcome          string
	Limit            int
	Cursor           string
}

type observationCursor struct {
	StartedAt time.Time `json:"t"`
	ID        string    `json:"id"`
}

func encodeObservationCursor(startedAt time.Time, id string) string {
	raw, _ := json.Marshal(observationCursor{StartedAt: startedAt.UTC(), ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeObservationCursor(encoded string) (observationCursor, error) {
	if len(encoded) == 0 || len(encoded) > 512 {
		return observationCursor{}, ErrInvalidObservationRange
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return observationCursor{}, ErrInvalidObservationRange
	}
	var cursor observationCursor
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cursor); err != nil {
		return observationCursor{}, ErrInvalidObservationRange
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return observationCursor{}, ErrInvalidObservationRange
	}
	if cursor.StartedAt.IsZero() || cursor.ID == "" {
		return observationCursor{}, ErrInvalidObservationRange
	}
	cursor.StartedAt = cursor.StartedAt.UTC()
	return cursor, nil
}

type ObservationRetentionPolicy struct {
	Main, Text       time.Duration
	MaxGroups        int
	Rollup5m, Rollup1h time.Duration
}

type observationRetention struct {
	mainUntil, textUntil, textFormedUntil time.Time
	rollup5mUntil, rollup1hUntil          time.Time
	policy                                ObservationRetentionPolicy
}

func readObservationRetention(ctx context.Context, tx transaction) (observationRetention, error) {
	state, err := tx.ObservationRetention.Get(ctx, 1)
	if ent.IsNotFound(err) {
		return observationRetention{
			policy: ObservationRetentionPolicy{
				Main:      observationTTL,
				Text:      observationTextTTL,
				MaxGroups: maxSavedObservations,
				Rollup5m:  observationRollup5mTTL,
				Rollup1h:  observationRollup1hTTL,
			},
		}, nil
	}
	if err != nil {
		return observationRetention{}, dbError("read observation retention", err)
	}
	rollup5m := time.Duration(state.Rollup5mSeconds) * time.Second
	if rollup5m <= 0 {
		rollup5m = observationRollup5mTTL
	}
	rollup1h := time.Duration(state.Rollup1hSeconds) * time.Second
	if rollup1h <= 0 {
		rollup1h = observationRollup1hTTL
	}
	return observationRetention{
		mainUntil:       state.MainUntil,
		textUntil:       state.TextUntil,
		textFormedUntil: state.TextFormedUntil,
		rollup5mUntil:   state.Rollup5mUntil,
		rollup1hUntil:   state.Rollup1hUntil,
		policy: ObservationRetentionPolicy{
			Main:      time.Duration(state.MainSeconds) * time.Second,
			Text:      time.Duration(state.TextSeconds) * time.Second,
			MaxGroups: state.MaxGroups,
			Rollup5m:  rollup5m,
			Rollup1h:  rollup1h,
		},
	}, nil
}

func (s *Store) invalidateObservationCount() {
	s.obsCountMu.Lock()
	s.obsKnown = false
	s.obsCount = 0
	s.obsCountMu.Unlock()
}

func (s *Store) observationCountEstimate() (int, bool) {
	s.obsCountMu.Lock()
	defer s.obsCountMu.Unlock()
	return s.obsCount, s.obsKnown
}

func (s *Store) setObservationCountEstimate(n int) {
	if n < 0 {
		n = 0
	}
	s.obsCountMu.Lock()
	s.obsCount = n
	s.obsKnown = true
	s.obsCountMu.Unlock()
}

func (s *Store) ConfigureObservationRetention(ctx context.Context, policy ObservationRetentionPolicy, now time.Time) error {
	if policy.Main == 0 {
		policy.Main = observationTTL
	}
	if policy.Text == 0 {
		policy.Text = observationTextTTL
	}
	if policy.MaxGroups == 0 {
		policy.MaxGroups = maxSavedObservations
	}
	if policy.Rollup5m == 0 {
		policy.Rollup5m = observationRollup5mTTL
	}
	if policy.Rollup1h == 0 {
		policy.Rollup1h = observationRollup1hTTL
	}
	const maxLifetime = 365 * 24 * time.Hour
	if policy.Main < time.Second || policy.Text < time.Second || policy.Main > maxLifetime || policy.Text > maxLifetime ||
		policy.MaxGroups < 1 || policy.MaxGroups > 1_000_000 ||
		policy.Rollup5m < minRollup5mTTL || policy.Rollup5m > maxRollup5mTTL ||
		policy.Rollup1h < minRollup1hTTL || policy.Rollup1h > maxRollup1hTTL || now.IsZero() {
		return ErrInvalidObservationRange
	}
	err := s.maintainConfig(ctx, "commit observation retention policy", []string{observationretention.Table}, func(tx transaction) error {
		previous, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		if err := advanceObservationCutoff(ctx, tx, "main", now.Add(-min(previous.policy.Main, policy.Main))); err != nil {
			return err
		}
		if err := advanceObservationCutoff(ctx, tx, "formed", now.Add(-min(previous.policy.Text, policy.Text))); err != nil {
			return err
		}
		if err := advanceObservationCutoff(ctx, tx, "rollup_5m", alignRollupBucket(now.Add(-min(previous.policy.Rollup5m, policy.Rollup5m)), rollupGranularity5m)); err != nil {
			return err
		}
		if err := advanceObservationCutoff(ctx, tx, "rollup_1h", alignRollupBucket(now.Add(-min(previous.policy.Rollup1h, policy.Rollup1h)), rollupGranularity1h)); err != nil {
			return err
		}
		return tx.ObservationRetention.UpdateOneID(1).
			SetMainSeconds(int(policy.Main / time.Second)).
			SetTextSeconds(int(policy.Text / time.Second)).
			SetMaxGroups(policy.MaxGroups).
			SetRollup5mSeconds(int(policy.Rollup5m / time.Second)).
			SetRollup1hSeconds(int(policy.Rollup1h / time.Second)).
			Exec(ctx)
	})
	if err == nil {
		s.invalidateObservationCount()
	}
	return err
}

func observationCutoff(ctx context.Context, tx transaction) (time.Time, error) {
	state, err := readObservationRetention(ctx, tx)
	return state.mainUntil, err
}

func (r observationRetention) mainCutoff(now time.Time) time.Time {
	earliest := now.UTC().Add(-r.policy.Main)
	if earliest.After(r.mainUntil) {
		return earliest
	}
	return r.mainUntil.UTC()
}

// observationStartedAtByAscOffset returns the started_at value at 0-based ascending
// index ascOffset among rows strictly newer than cutoff, choosing whichever scan
// direction (ASC or DESC) touches fewer index entries.
func observationStartedAtByAscOffset(ctx context.Context, tx transaction, cutoff time.Time, total, ascOffset int) (time.Time, bool, error) {
	if ascOffset < 0 || ascOffset >= total {
		return time.Time{}, false, nil
	}
	descOffset := total - 1 - ascOffset
	query := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(cutoff))
	if ascOffset <= descOffset {
		query.Order(requestobservation.ByStartedAt(entsql.OrderAsc())).Offset(ascOffset)
	} else {
		query.Order(requestobservation.ByStartedAt(entsql.OrderDesc())).Offset(descOffset)
	}
	rows, err := query.Limit(1).Select(requestobservation.FieldStartedAt).All(ctx)
	if err != nil {
		return time.Time{}, false, dbError("check observation capacity", err)
	}
	if len(rows) == 0 {
		return time.Time{}, false, nil
	}
	return rows[0].StartedAt.UTC(), true, nil
}

// findObservationOverflowCutoff checks whether visible rows (started_at > cutoff)
// exceed maxGroups and returns the started_at of the (maxGroups+1)-th newest row
// without scanning O(maxGroups) index entries when excess is small.
func findObservationOverflowCutoff(ctx context.Context, tx transaction, cutoff time.Time, maxGroups int) (time.Time, bool, int, error) {
	total, err := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(cutoff)).Count(ctx)
	if err != nil {
		return time.Time{}, false, 0, dbError("count observation capacity", err)
	}
	if total <= maxGroups {
		return time.Time{}, false, total, nil
	}
	at, found, err := observationStartedAtByAscOffset(ctx, tx, cutoff, total, total-maxGroups-1)
	return at, found, total, err
}

type parsedObservationRecord struct {
	record    ObservationRecord
	startedAt time.Time
	request   observation.Request
}

type preparedAttempt struct {
	id               string
	requestID        string
	requestStartedAt time.Time
	ordinal          int
	startedAt        *time.Time
	callerID         int64
	upstreamID       int64
	credentialID     int64
	wireModel        string
	reasoningEffort  string
	outcome          string
	responseMode     string
	ttfbMs           *int64
	ttftMs           *int64
	durationMs       *int64
	semantics        string
	usageJSON        json.RawMessage
	attemptJSON      json.RawMessage
	raw              observation.Attempt
}

type preparedObservation struct {
	record             ObservationRecord
	startedAt          time.Time
	request            observation.Request
	facts              json.RawMessage
	diagnostic         json.RawMessage
	outcome            string
	deliveryState      string
	lastAttemptStarted *time.Time
	attempts           []preparedAttempt
}

func (s *Store) SaveObservation(ctx context.Context, id string, started time.Time, caller int64, detail json.RawMessage) error {
	return s.SaveObservations(ctx, []ObservationRecord{{
		ID:        id,
		StartedAt: started,
		CallerID:  caller,
		Detail:    detail,
	}})
}

func (s *Store) SaveObservations(ctx context.Context, records []ObservationRecord) error {
	if len(records) == 0 {
		return nil
	}
	parsed := make([]parsedObservationRecord, 0, len(records))
	for _, rec := range records {
		trimmed := bytes.TrimSpace(rec.Detail)
		if rec.ID == "" || len(rec.Detail) > 64<<10 || len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(rec.Detail) {
			return ErrInvalidObservationRange
		}
		var req observation.Request
		if err := json.Unmarshal(rec.Detail, &req); err != nil {
			return ErrInvalidObservationRange
		}
		parsed = append(parsed, parsedObservationRecord{
			record:    rec,
			startedAt: rec.StartedAt.UTC(),
			request:   req,
		})
	}

	var (
		haveBaseCount    bool
		baseCount        int
		insertedCount    int
		countInvalidated bool
	)
	tables := []string{
		observationretention.Table,
		requestobservation.Table,
		attemptobservation.Table,
		observationrequestrollup.Table,
		observationattemptrollup.Table,
		observationerrorrollup.Table,
	}
	err := s.maintainConfig(ctx, "save request observations", tables, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now()
		cutoff := retention.mainCutoff(now)

		seen := make(map[string]struct{}, len(parsed))
		candidates := make([]parsedObservationRecord, 0, len(parsed))
		ids := make([]string, 0, len(parsed))
		for _, item := range parsed {
			if !item.startedAt.After(cutoff) {
				continue
			}
			if _, dup := seen[item.record.ID]; dup {
				continue
			}
			seen[item.record.ID] = struct{}{}
			candidates = append(candidates, item)
			ids = append(ids, item.record.ID)
		}
		if len(candidates) == 0 {
			return nil
		}

		existingSet := make(map[string]struct{})
		for start := 0; start < len(ids); start += observationReclaimBatch {
			end := min(start+observationReclaimBatch, len(ids))
			foundIDs, err := tx.RequestObservation.Query().Where(requestobservation.IDIn(ids[start:end]...)).IDs(ctx)
			if err != nil {
				return dbError("check saved observations", err)
			}
			for _, id := range foundIDs {
				existingSet[id] = struct{}{}
			}
		}
		pending := make([]parsedObservationRecord, 0, len(candidates))
		for _, item := range candidates {
			if _, exists := existingSet[item.record.ID]; !exists {
				pending = append(pending, item)
			}
		}
		if len(pending) == 0 {
			return nil
		}

		maxGroups := retention.policy.MaxGroups
		est, estKnown := s.observationCountEstimate()
		needExactCheck := maxGroups <= observationExactCountThreshold || !estKnown || est+len(pending) >= maxGroups
		if !needExactCheck {
			haveBaseCount = true
			baseCount = est
		} else {
			count, err := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(cutoff)).Count(ctx)
			if err != nil {
				return dbError("count observations before saving", err)
			}
			haveBaseCount = true
			baseCount = count

			if count+len(pending) > maxGroups {
				if count >= maxGroups {
					boundary, found, err := observationStartedAtByAscOffset(ctx, tx, cutoff, count, count-maxGroups)
					if err != nil {
						return err
					}
					if found {
						filtered := pending[:0]
						for _, item := range pending {
							if item.startedAt.After(boundary) {
								filtered = append(filtered, item)
							}
						}
						pending = filtered
						if len(pending) == 0 {
							return nil
						}
					}
				}
				if count+len(pending) > maxGroups {
					excess := count + len(pending) - maxGroups
					var newCutoff time.Time
					if excess <= maxGroups {
						limit := min(excess, count)
						merged := make([]time.Time, 0, limit+len(pending))
						if limit > 0 {
							oldest, err := tx.RequestObservation.Query().
								Where(requestobservation.StartedAtGT(cutoff)).
								Order(requestobservation.ByStartedAt(entsql.OrderAsc())).
								Limit(limit).
								Select(requestobservation.FieldStartedAt).
								All(ctx)
							if err != nil {
								return dbError("read oldest observations for capacity cutoff", err)
							}
							for _, row := range oldest {
								merged = append(merged, row.StartedAt.UTC())
							}
						}
						for _, item := range pending {
							merged = append(merged, item.startedAt)
						}
						slices.SortFunc(merged, time.Time.Compare)
						if excess-1 < len(merged) {
							newCutoff = merged[excess-1]
						}
					} else {
						limit := min(maxGroups, count)
						merged := make([]time.Time, 0, limit+len(pending))
						if limit > 0 {
							newest, err := tx.RequestObservation.Query().
								Where(requestobservation.StartedAtGT(cutoff)).
								Order(requestobservation.ByStartedAt(entsql.OrderDesc())).
								Limit(limit).
								Select(requestobservation.FieldStartedAt).
								All(ctx)
							if err != nil {
								return dbError("read newest observations for capacity cutoff", err)
							}
							for _, row := range newest {
								merged = append(merged, row.StartedAt.UTC())
							}
						}
						for _, item := range pending {
							merged = append(merged, item.startedAt)
						}
						slices.SortFunc(merged, func(a, b time.Time) int { return b.Compare(a) })
						if maxGroups < len(merged) {
							newCutoff = merged[maxGroups]
						}
					}
					if newCutoff.After(cutoff) {
						if err := advanceObservationCutoff(ctx, tx, "main", newCutoff); err != nil {
							return err
						}
						cutoff = newCutoff
						countInvalidated = true
					}
					filtered := pending[:0]
					for _, item := range pending {
						if item.startedAt.After(cutoff) {
							filtered = append(filtered, item)
						}
					}
					pending = filtered
					if len(pending) == 0 {
						return nil
					}
				}
			}
		}

		prepared := make([]preparedObservation, 0, len(pending))
		totalAttempts := 0
		for _, item := range pending {
			facts, diagnostic, err := separateDiagnostics(item.record.Detail, item.startedAt, retention, now)
			if err != nil {
				return err
			}
			prep, err := buildPreparedObservation(item, facts, diagnostic)
			if err != nil {
				return err
			}
			totalAttempts += len(prep.attempts)
			prepared = append(prepared, prep)
		}

		reqBuilders := make([]*ent.RequestObservationCreate, 0, len(prepared))
		attBuilders := make([]*ent.AttemptObservationCreate, 0, totalAttempts)
		for _, prep := range prepared {
			create := tx.RequestObservation.Create().
				SetID(prep.record.ID).
				SetStartedAt(prep.startedAt).
				SetOperation(prep.request.Operation).
				SetModel(prep.request.Model).
				SetReasoningEffort(prep.request.ReasoningEffort).
				SetOutcome(prep.outcome).
				SetErrorCode(prep.request.ErrorCode).
				SetAttemptCount(len(prep.request.Attempts)).
				SetDeliveryState(prep.deliveryState).
				SetFacts(prep.facts)
			if prep.record.CallerID > 0 {
				create.SetCallerID(prep.record.CallerID)
			}
			if prep.request.RequestProfileID > 0 {
				create.SetRequestProfileID(prep.request.RequestProfileID)
			}
			if prep.lastAttemptStarted != nil {
				create.SetLastAttemptStartedAt(*prep.lastAttemptStarted)
			}
			if len(prep.diagnostic) != 0 {
				create.SetDiagnosticText(prep.diagnostic)
			}
			reqBuilders = append(reqBuilders, create)

			for _, att := range prep.attempts {
				attCreate := tx.AttemptObservation.Create().
					SetID(att.id).
					SetRequestID(att.requestID).
					SetRequestStartedAt(att.requestStartedAt).
					SetOrdinal(att.ordinal).
					SetWireModel(att.wireModel).
					SetReasoningEffort(att.reasoningEffort).
					SetOutcome(att.outcome).
					SetResponseMode(att.responseMode).
					SetSemantics(att.semantics).
					SetAttemptJSON(att.attemptJSON)
				if att.startedAt != nil {
					attCreate.SetStartedAt(*att.startedAt)
				}
				if att.callerID > 0 {
					attCreate.SetCallerID(att.callerID)
				}
				if att.upstreamID > 0 {
					attCreate.SetUpstreamID(att.upstreamID)
				}
				if att.credentialID > 0 {
					attCreate.SetCredentialID(att.credentialID)
				}
				if att.ttfbMs != nil {
					attCreate.SetTtfbMs(*att.ttfbMs)
				}
				if att.ttftMs != nil {
					attCreate.SetTtftMs(*att.ttftMs)
				}
				if att.durationMs != nil {
					attCreate.SetDurationMs(*att.durationMs)
				}
				if len(att.usageJSON) != 0 {
					attCreate.SetUsageJSON(att.usageJSON)
				}
				attBuilders = append(attBuilders, attCreate)
			}
		}

		for start := 0; start < len(reqBuilders); start += observationInsertChunk {
			end := min(start+observationInsertChunk, len(reqBuilders))
			if err := tx.RequestObservation.CreateBulk(reqBuilders[start:end]...).Exec(ctx); err != nil {
				return dbError("save observations", err)
			}
		}
		for start := 0; start < len(attBuilders); start += observationInsertChunk {
			end := min(start+observationInsertChunk, len(attBuilders))
			if err := tx.AttemptObservation.CreateBulk(attBuilders[start:end]...).Exec(ctx); err != nil {
				return dbError("save attempt observations", err)
			}
		}
		if err := accumulateObservationRollups(ctx, tx, retention, now, prepared); err != nil {
			return err
		}
		insertedCount = len(prepared)
		return nil
	})
	if err != nil {
		return err
	}
	if countInvalidated {
		s.invalidateObservationCount()
	} else if haveBaseCount {
		s.setObservationCountEstimate(baseCount + insertedCount)
	}
	return nil
}

func buildPreparedObservation(item parsedObservationRecord, facts, diagnostic json.RawMessage) (preparedObservation, error) {
	req := item.request
	deliveryState := ""
	if req.Delivery != nil {
		deliveryState = req.Delivery.State
	}
	callerID := item.record.CallerID
	if callerID <= 0 {
		callerID = req.CallerID
	}
	var lastAttemptStarted *time.Time
	attempts := make([]preparedAttempt, 0, len(req.Attempts))
	for i, attempt := range req.Attempts {
		ordinal := i + 1
		var startedPtr *time.Time
		if !attempt.StartedAt.IsZero() {
			u := attempt.StartedAt.UTC()
			startedPtr = &u
			if lastAttemptStarted == nil || u.After(*lastAttemptStarted) {
				cp := u
				lastAttemptStarted = &cp
			}
		}
		var durPtr *int64
		if dur, ok := observation.AttemptDurationMs(attempt); ok {
			d := dur
			durPtr = &d
		}
		var semantics string
		var usageJSON json.RawMessage
		if group, ok := attempt.UsageGroup(); ok {
			semantics = group.Semantics
			encodedUsage, err := json.Marshal(group)
			if err != nil {
				return preparedObservation{}, ErrInvalidObservationRange
			}
			usageJSON = encodedUsage
		}
		attemptJSON, err := json.Marshal(attempt)
		if err != nil {
			return preparedObservation{}, ErrInvalidObservationRange
		}
		attempts = append(attempts, preparedAttempt{
			id:               fmt.Sprintf("%s#%d", item.record.ID, ordinal),
			requestID:        item.record.ID,
			requestStartedAt: item.startedAt,
			ordinal:          ordinal,
			startedAt:        startedPtr,
			callerID:         callerID,
			upstreamID:       attempt.UpstreamID,
			credentialID:     attempt.CredentialID,
			wireModel:        attempt.WireModel,
			reasoningEffort:  attempt.ReasoningEffort,
			outcome:          observation.ClassifyAttemptOutcome(attempt),
			responseMode:     attempt.ResponseMode,
			ttfbMs:           attempt.TTFBMs,
			ttftMs:           attempt.TTFTMs,
			durationMs:       durPtr,
			semantics:        semantics,
			usageJSON:        usageJSON,
			attemptJSON:      attemptJSON,
			raw:              attempt,
		})
	}
	return preparedObservation{
		record:             item.record,
		startedAt:          item.startedAt,
		request:            req,
		facts:              facts,
		diagnostic:         diagnostic,
		outcome:            classifyRequestOutcome(req),
		deliveryState:      deliveryState,
		lastAttemptStarted: lastAttemptStarted,
		attempts:           attempts,
	}, nil
}

type observationText struct {
	Index   int       `json:"index"`
	At      time.Time `json:"at"`
	Text    string    `json:"text"`
	Expires time.Time `json:"expires_at"`
}

func separateDiagnostics(detail json.RawMessage, started time.Time, retention observationRetention, now time.Time) (json.RawMessage, json.RawMessage, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(detail, &envelope); err != nil || envelope == nil {
		return nil, nil, ErrInvalidObservationRange
	}
	raw := envelope["diagnostics"]
	if len(raw) == 0 {
		return detail, nil, nil
	}
	var diagnostics []observation.Diagnostic
	if json.Unmarshal(raw, &diagnostics) != nil {
		return nil, nil, ErrInvalidObservationRange
	}
	if len(diagnostics) > 32 {
		diagnostics = diagnostics[:32]
	}
	var texts []observationText
	textBudget := 4096
	for i := range diagnostics {
		d := &diagnostics[i]
		text := d.Text
		d.Text = ""
		if text == "" {
			continue
		}
		expires := d.At.Add(retention.policy.Text)
		if !started.After(retention.textUntil) || !d.At.After(retention.textFormedUntil) || d.At.Before(started) ||
			!expires.After(now) || d.At.After(now) {
			d.TextState = "policy_excluded"
			continue
		}
		limit := min(512, textBudget)
		if limit == 0 {
			d.TextState = "omitted"
			continue
		}
		if len(text) > limit {
			for limit > 0 && !utf8.RuneStart(text[limit]) {
				limit--
			}
			text = text[:limit]
			d.Truncated = true
		}
		d.TextState = "recorded"
		textBudget -= len(text)
		texts = append(texts, observationText{Index: i, At: d.At, Text: text, Expires: expires})
	}
	envelope["diagnostics"], _ = json.Marshal(diagnostics)
	facts, err := json.Marshal(envelope)
	if err != nil || len(facts) > 64<<10 {
		return nil, nil, ErrInvalidObservationRange
	}
	if len(texts) == 0 {
		return facts, nil, nil
	}
	payload, err := json.Marshal(texts)
	return facts, payload, err
}

func (s *Store) Observations(ctx context.Context, input ObservationQuery) ([]json.RawMessage, error) {
	items, _, err := s.ObservationsPage(ctx, input)
	return items, err
}

func (s *Store) ObservationsPage(ctx context.Context, input ObservationQuery) ([]json.RawMessage, string, error) {
	if input.Limit < 1 || input.Limit > 200 || (!input.Since.IsZero() && !input.Until.IsZero() && input.Since.After(input.Until)) || !validRequestOutcome(input.Outcome) {
		return nil, "", ErrInvalidObservationRange
	}
	var cursor observationCursor
	hasCursor := input.Cursor != ""
	if hasCursor {
		var err error
		cursor, err = decodeObservationCursor(input.Cursor)
		if err != nil {
			return nil, "", err
		}
	}
	result := make([]json.RawMessage, 0)
	var nextCursor string
	err := s.readConfig(ctx, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		cutoff := retention.mainCutoff(time.Now())
		query := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(cutoff))
		if !input.Since.IsZero() {
			query.Where(requestobservation.StartedAtGTE(input.Since.UTC()))
		}
		if !input.Until.IsZero() {
			query.Where(requestobservation.StartedAtLTE(input.Until.UTC()))
		}
		if input.CallerID > 0 {
			query.Where(requestobservation.CallerIDEQ(input.CallerID))
		}
		if input.RequestProfileID > 0 {
			query.Where(requestobservation.RequestProfileIDEQ(input.RequestProfileID))
		}
		if input.Operation != "" {
			query.Where(requestobservation.OperationEQ(input.Operation))
		}
		if input.Model != "" {
			query.Where(requestobservation.ModelEQ(input.Model))
		}
		if input.ReasoningEffort != "" {
			query.Where(requestobservation.ReasoningEffortEQ(input.ReasoningEffort))
		}
		if input.Outcome != "" {
			query.Where(requestobservation.OutcomeEQ(input.Outcome))
		}
		if hasCursor {
			query.Where(requestobservation.Or(
				requestobservation.StartedAtLT(cursor.StartedAt),
				requestobservation.And(
					requestobservation.StartedAtEQ(cursor.StartedAt),
					requestobservation.IDLT(cursor.ID),
				),
			))
		}
		rows, err := query.Order(requestobservation.ByStartedAt(entsql.OrderDesc()), requestobservation.ByID(entsql.OrderDesc())).
			Limit(input.Limit + 1).
			Select(requestobservation.FieldID, requestobservation.FieldStartedAt, requestobservation.FieldFacts).
			All(ctx)
		if err != nil {
			return dbError("read saved observations", err)
		}
		if len(rows) > input.Limit {
			rows = rows[:input.Limit]
			last := rows[len(rows)-1]
			nextCursor = encodeObservationCursor(last.StartedAt, last.ID)
		}
		for _, row := range rows {
			result = append(result, row.Facts)
		}
		return nil
	})
	return result, nextCursor, err
}

type ClearObservationsOptions struct {
	Scope          string
	Until          time.Time
	IncludeRollups bool
}

func (s *Store) ClearObservations(ctx context.Context, scope string, until time.Time) (bool, error) {
	return s.ClearObservationsWithOptions(ctx, ClearObservationsOptions{
		Scope: scope,
		Until: until,
	})
}

func (s *Store) ClearObservationsWithOptions(ctx context.Context, opts ClearObservationsOptions) (bool, error) {
	if opts.Until.IsZero() || opts.Until.After(time.Now()) {
		return false, ErrInvalidObservationRange
	}
	switch opts.Scope {
	case "main", "text", "rollup":
	default:
		return false, ErrInvalidObservationRange
	}
	if opts.IncludeRollups && opts.Scope != "main" {
		return false, ErrInvalidObservationRange
	}
	until := opts.Until.UTC()
	clearMain := opts.Scope == "main"
	clearText := opts.Scope == "text"
	clearRollups := opts.Scope == "rollup" || (opts.Scope == "main" && opts.IncludeRollups)
	cutoff5m := alignRollupBucket(until, rollupGranularity5m)
	cutoff1h := alignRollupBucket(until, rollupGranularity1h)

	tables := []string{
		observationretention.Table,
		requestobservation.Table,
		attemptobservation.Table,
		observationrequestrollup.Table,
		observationattemptrollup.Table,
		observationerrorrollup.Table,
	}
	err := s.maintainConfig(ctx, "commit observation retention cutoff", tables, func(tx transaction) error {
		if clearMain {
			if err := advanceObservationCutoff(ctx, tx, "main", until); err != nil {
				return err
			}
		}
		if clearText {
			if err := advanceObservationCutoff(ctx, tx, "text", until); err != nil {
				return err
			}
		}
		if clearRollups {
			if err := advanceObservationCutoff(ctx, tx, "rollup_5m", cutoff5m); err != nil {
				return err
			}
			if err := advanceObservationCutoff(ctx, tx, "rollup_1h", cutoff1h); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if clearMain {
		s.invalidateObservationCount()
	}
	// Authorization for the lasting effect was checked before the cutoff commit.
	// Physical cleanup of the committed cutoff can finish after session loss.
	cleanup, cancel := context.WithTimeout(WithoutAdminAuthorization(context.WithoutCancel(ctx)), 4*time.Second)
	defer cancel()
	if clearText {
		err = s.reclaimObservationText(cleanup, time.Now(), until)
	}
	if err == nil && clearMain {
		err = s.reclaimObservations(cleanup, until)
	}
	if err == nil && clearRollups {
		err = s.reclaimObservationRollups(cleanup, cutoff5m, cutoff1h)
	}
	if err != nil {
		logging.FromContext(ctx).Warn("observation.physical_reclaim_failed", "scope", opts.Scope, "include_rollups", opts.IncludeRollups, "until", until, "err", err.Error())
		return false, nil
	}
	return true, nil
}

func advanceObservationCutoff(ctx context.Context, tx transaction, scope string, until time.Time) error {
	until = until.UTC()
	if scope == "rollup_5m" {
		until = alignRollupBucket(until, rollupGranularity5m)
	} else if scope == "rollup_1h" {
		until = alignRollupBucket(until, rollupGranularity1h)
	}
	state, err := tx.ObservationRetention.Get(ctx, 1)
	if ent.IsNotFound(err) {
		create := tx.ObservationRetention.Create().SetID(1)
		switch scope {
		case "main":
			create.SetMainUntil(until)
		case "text":
			create.SetTextUntil(until)
		case "rollup_5m":
			create.SetRollup5mUntil(until)
		case "rollup_1h":
			create.SetRollup1hUntil(until)
		default:
			create.SetTextFormedUntil(until)
		}
		return create.Exec(ctx)
	}
	if err != nil {
		return dbError("read retention state", err)
	}
	update := tx.ObservationRetention.UpdateOneID(1)
	if scope == "main" && until.After(state.MainUntil) {
		update.SetMainUntil(until)
	}
	if scope == "text" && until.After(state.TextUntil) {
		update.SetTextUntil(until)
	}
	if scope == "formed" && until.After(state.TextFormedUntil) {
		update.SetTextFormedUntil(until)
	}
	if scope == "rollup_5m" && until.After(state.Rollup5mUntil) {
		update.SetRollup5mUntil(until)
	}
	if scope == "rollup_1h" && until.After(state.Rollup1hUntil) {
		update.SetRollup1hUntil(until)
	}
	if err := update.Exec(ctx); err != nil {
		return dbError("save retention state", err)
	}
	return nil
}

func (s *Store) reclaimObservations(ctx context.Context, until time.Time) error {
	until = until.UTC()
	for {
		var n int
		err := s.maintainConfig(ctx, "reclaim old observations", []string{requestobservation.Table, attemptobservation.Table}, func(tx transaction) error {
			ids, err := tx.RequestObservation.Query().Where(requestobservation.StartedAtLTE(until)).Limit(observationReclaimBatch).IDs(ctx)
			if err != nil {
				return dbError("read old observation identifiers", err)
			}
			n = len(ids)
			if n == 0 {
				return nil
			}
			if _, err := tx.AttemptObservation.Delete().Where(attemptobservation.RequestIDIn(ids...)).Exec(ctx); err != nil {
				return dbError("delete old attempt observations", err)
			}
			if _, err := tx.RequestObservation.Delete().Where(requestobservation.IDIn(ids...)).Exec(ctx); err != nil {
				return dbError("delete old observations", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n < observationReclaimBatch {
			break
		}
	}
	for {
		var n int
		err := s.maintainConfig(ctx, "reclaim old attempt observations", []string{attemptobservation.Table}, func(tx transaction) error {
			ids, err := tx.AttemptObservation.Query().Where(attemptobservation.RequestStartedAtLTE(until)).Limit(observationReclaimBatch).IDs(ctx)
			if err != nil {
				return dbError("read old attempt observation identifiers", err)
			}
			n = len(ids)
			if n == 0 {
				return nil
			}
			if _, err := tx.AttemptObservation.Delete().Where(attemptobservation.IDIn(ids...)).Exec(ctx); err != nil {
				return dbError("delete old attempt observations", err)
			}
			return nil
		})
		if err != nil || n < observationReclaimBatch {
			return err
		}
	}
}

func (s *Store) TrimObservations(ctx context.Context, now time.Time) error {
	var cutoff, rollup5mCutoff, rollup1hCutoff time.Time
	tables := []string{
		observationretention.Table,
		requestobservation.Table,
		attemptobservation.Table,
		observationrequestrollup.Table,
		observationattemptrollup.Table,
		observationerrorrollup.Table,
	}
	err := s.maintainConfig(ctx, "retain recent observation groups", tables, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		cutoff = retention.mainCutoff(now)
		overflowAt, found, _, err := findObservationOverflowCutoff(ctx, tx, cutoff, retention.policy.MaxGroups)
		if err != nil {
			return err
		}
		if found {
			cutoff = overflowAt
		}
		rollup5mCutoff = retention.rollupCutoff(rollupGranularity5m, now)
		rollup1hCutoff = retention.rollupCutoff(rollupGranularity1h, now)
		if err := advanceObservationCutoff(ctx, tx, "formed", now.Add(-retention.policy.Text)); err != nil {
			return err
		}
		if err := advanceObservationCutoff(ctx, tx, "main", cutoff); err != nil {
			return err
		}
		if err := advanceObservationCutoff(ctx, tx, "rollup_5m", rollup5mCutoff); err != nil {
			return err
		}
		return advanceObservationCutoff(ctx, tx, "rollup_1h", rollup1hCutoff)
	})
	if err != nil {
		return err
	}
	s.invalidateObservationCount()
	if err := s.reclaimObservations(ctx, cutoff); err != nil {
		return err
	}
	if err := s.reclaimObservationRollups(ctx, rollup5mCutoff, rollup1hCutoff); err != nil {
		return err
	}
	return s.reclaimObservationText(ctx, now, time.Time{})
}

// ObservationRetainedAfter is the current logical cutoff, including explicit cleanup.
func (s *Store) ObservationRetainedAfter(ctx context.Context, now time.Time) (time.Time, error) {
	var cutoff time.Time
	err := s.readConfig(ctx, func(tx transaction) error {
		state, err := readObservationRetention(ctx, tx)
		if err == nil {
			cutoff = state.mainCutoff(now)
		}
		return err
	})
	return cutoff, err
}
