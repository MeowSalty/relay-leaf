package database

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	entsql "entgo.io/ent/dialect/sql"
	"errors"
	"io"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/observationretention"
	"relay-leaf/backend/internal/database/ent/requestobservation"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
	"time"
	"unicode/utf8"
)

const observationTTL = 7 * 24 * time.Hour
const observationTextTTL = 24 * time.Hour
const maxSavedObservations = 100_000
const observationReclaimBatch = 256

var ErrInvalidObservationRange = errors.New("invalid observation time range")

type ObservationQuery struct {
	Since, Until    time.Time
	CallerID        int64
	Model           string
	ReasoningEffort string
	Outcome         string
	Limit           int
	Cursor          string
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
	Main, Text time.Duration
	MaxGroups  int
}

type observationRetention struct {
	mainUntil, textUntil, textFormedUntil time.Time
	policy                                ObservationRetentionPolicy
}

func readObservationRetention(ctx context.Context, tx transaction) (observationRetention, error) {
	state, err := tx.ObservationRetention.Get(ctx, 1)
	if ent.IsNotFound(err) {
		return observationRetention{policy: ObservationRetentionPolicy{Main: observationTTL, Text: observationTextTTL, MaxGroups: maxSavedObservations}}, nil
	}
	if err != nil {
		return observationRetention{}, dbError("read observation retention", err)
	}
	return observationRetention{
		mainUntil: state.MainUntil, textUntil: state.TextUntil, textFormedUntil: state.TextFormedUntil,
		policy: ObservationRetentionPolicy{Main: time.Duration(state.MainSeconds) * time.Second, Text: time.Duration(state.TextSeconds) * time.Second, MaxGroups: state.MaxGroups},
	}, nil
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
	const maxLifetime = 365 * 24 * time.Hour
	if policy.Main < time.Second || policy.Text < time.Second || policy.Main > maxLifetime || policy.Text > maxLifetime ||
		policy.MaxGroups < 1 || policy.MaxGroups > 1_000_000 || now.IsZero() {
		return ErrInvalidObservationRange
	}
	return s.maintainConfig(ctx, "commit observation retention policy", []string{observationretention.Table}, func(tx transaction) error {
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
		return tx.ObservationRetention.UpdateOneID(1).SetMainSeconds(int(policy.Main / time.Second)).
			SetTextSeconds(int(policy.Text / time.Second)).SetMaxGroups(policy.MaxGroups).Exec(ctx)
	})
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

func (s *Store) SaveObservation(ctx context.Context, id string, started time.Time, caller int64, detail json.RawMessage) error {
	if id == "" || len(detail) > 64<<10 || !json.Valid(detail) {
		return ErrInvalidObservationRange
	}
	started = started.UTC()
	return s.maintainConfig(ctx, "save request observation", []string{observationretention.Table, requestobservation.Table}, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now()
		if !started.After(retention.mainCutoff(now)) {
			return nil
		}
		present, err := tx.RequestObservation.Query().Where(requestobservation.IDEQ(id)).Exist(ctx)
		if err != nil {
			return dbError("check saved observation", err)
		}
		if present {
			return nil
		}
		boundary, err := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(retention.mainCutoff(now))).
			Order(requestobservation.ByStartedAt(entsql.OrderDesc())).Offset(retention.policy.MaxGroups - 1).Limit(1).
			Select(requestobservation.FieldStartedAt).All(ctx)
		if err != nil {
			return dbError("check history capacity before saving", err)
		}
		if len(boundary) != 0 {
			cutoff := boundary[0].StartedAt
			if !started.After(cutoff) {
				return nil
			}
			if err := advanceObservationCutoff(ctx, tx, "main", cutoff); err != nil {
				return err
			}
		}
		facts, diagnostic, err := separateDiagnostics(detail, started, retention, now)
		if err != nil {
			return err
		}
		insert := tx.RequestObservation.Create().SetID(id).SetStartedAt(started).SetFacts(facts)
		if len(diagnostic) != 0 {
			insert.SetDiagnosticText(diagnostic)
		}
		if caller > 0 {
			insert.SetCallerID(caller)
		}
		if err := insert.Exec(ctx); err != nil {
			return dbError("save observation", err)
		}
		return nil
	})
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
	needFactsFilter := input.Model != "" || input.ReasoningEffort != "" || input.Outcome != ""
	err := s.readConfig(ctx, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		cutoff := retention.mainCutoff(time.Now())
		if !needFactsFilter {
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
			if hasCursor {
				query.Where(requestobservation.Or(
					requestobservation.StartedAtLT(cursor.StartedAt),
					requestobservation.And(
						requestobservation.StartedAtEQ(cursor.StartedAt),
						requestobservation.IDLT(cursor.ID),
					),
				))
			}
			rows, err := query.Order(requestobservation.ByStartedAt(entsql.OrderDesc()), requestobservation.ByID(entsql.OrderDesc())).Limit(input.Limit + 1).All(ctx)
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
		}

		var matched []*ent.RequestObservation
		anchorTime := cursor.StartedAt
		anchorID := cursor.ID
		useAnchor := hasCursor
		for {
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
			if useAnchor {
				query.Where(requestobservation.Or(
					requestobservation.StartedAtLT(anchorTime),
					requestobservation.And(
						requestobservation.StartedAtEQ(anchorTime),
						requestobservation.IDLT(anchorID),
					),
				))
			}
			rows, err := query.Order(requestobservation.ByStartedAt(entsql.OrderDesc()), requestobservation.ByID(entsql.OrderDesc())).Limit(observationReclaimBatch).All(ctx)
			if err != nil {
				return dbError("read saved observations", err)
			}
			for _, row := range rows {
				var req observation.Request
				if err := json.Unmarshal(row.Facts, &req); err != nil {
					return ErrUnverifiedDatabase
				}
				if input.Model != "" && req.Model != input.Model {
					continue
				}
				if input.ReasoningEffort != "" && req.ReasoningEffort != input.ReasoningEffort {
					continue
				}
				if input.Outcome != "" && classifyRequestOutcome(req) != input.Outcome {
					continue
				}
				matched = append(matched, row)
				if len(matched) > input.Limit {
					break
				}
			}
			if len(matched) > input.Limit || len(rows) < observationReclaimBatch {
				break
			}
			lastScanned := rows[len(rows)-1]
			anchorTime = lastScanned.StartedAt
			anchorID = lastScanned.ID
			useAnchor = true
		}
		if len(matched) > input.Limit {
			matched = matched[:input.Limit]
			last := matched[len(matched)-1]
			nextCursor = encodeObservationCursor(last.StartedAt, last.ID)
		}
		for _, row := range matched {
			result = append(result, row.Facts)
		}
		return nil
	})
	return result, nextCursor, err
}

func (s *Store) ClearObservations(ctx context.Context, scope string, until time.Time) (bool, error) {
	if until.IsZero() || until.After(time.Now()) || (scope != "main" && scope != "text") {
		return false, ErrInvalidObservationRange
	}
	until = until.UTC()
	tables := []string{observationretention.Table, requestobservation.Table}
	err := s.maintainConfig(ctx, "commit observation retention cutoff", tables, func(tx transaction) error {
		return advanceObservationCutoff(ctx, tx, scope, until)
	})
	if err != nil {
		return false, err
	}
	// Authorization for the lasting effect was checked before the cutoff commit.
	// Physical cleanup of the committed cutoff can finish after session loss.
	cleanup, cancel := context.WithTimeout(WithoutAdminAuthorization(context.WithoutCancel(ctx)), 4*time.Second)
	defer cancel()
	if scope == "text" {
		err = s.reclaimObservationText(cleanup, time.Now(), until)
	} else {
		err = s.reclaimObservations(cleanup, until)
	}
	if err != nil {
		logging.FromContext(ctx).Warn("observation.physical_reclaim_failed", "scope", scope, "until", until, "err", err.Error())
		return false, nil
	}
	return true, nil
}

func advanceObservationCutoff(ctx context.Context, tx transaction, scope string, until time.Time) error {
	until = until.UTC()
	state, err := tx.ObservationRetention.Get(ctx, 1)
	if ent.IsNotFound(err) {
		create := tx.ObservationRetention.Create().SetID(1)
		if scope == "main" {
			create.SetMainUntil(until)
		} else if scope == "text" {
			create.SetTextUntil(until)
		} else {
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
	if err := update.Exec(ctx); err != nil {
		return dbError("save retention state", err)
	}
	return nil
}

func (s *Store) reclaimObservations(ctx context.Context, until time.Time) error {
	for {
		var n int
		err := s.maintainConfig(ctx, "reclaim old observations", []string{requestobservation.Table}, func(tx transaction) error {
			ids, err := tx.RequestObservation.Query().Where(requestobservation.StartedAtLTE(until)).Limit(observationReclaimBatch).IDs(ctx)
			if err != nil {
				return dbError("read old observation identifiers", err)
			}
			n = len(ids)
			if n == 0 {
				return nil
			}
			if _, err := tx.RequestObservation.Delete().Where(requestobservation.IDIn(ids...)).Exec(ctx); err != nil {
				return dbError("delete old observations", err)
			}
			return nil
		})
		if err != nil || n < observationReclaimBatch {
			return err
		}
	}
}

func (s *Store) TrimObservations(ctx context.Context, now time.Time) error {
	var cutoff time.Time
	tables := []string{observationretention.Table, requestobservation.Table}
	err := s.maintainConfig(ctx, "retain recent observation groups", tables, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		cutoff = retention.mainCutoff(now)
		extra, err := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(cutoff)).
			Order(requestobservation.ByStartedAt(entsql.OrderDesc())).Offset(retention.policy.MaxGroups).Limit(1).All(ctx)
		if err != nil {
			return dbError("check observation capacity", err)
		}
		if len(extra) == 1 {
			cutoff = extra[0].StartedAt
		}
		if err := advanceObservationCutoff(ctx, tx, "formed", now.Add(-retention.policy.Text)); err != nil {
			return err
		}
		return advanceObservationCutoff(ctx, tx, "main", cutoff)
	})
	if err != nil {
		return err
	}
	if err := s.reclaimObservations(ctx, cutoff); err != nil {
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
