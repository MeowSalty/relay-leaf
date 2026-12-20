package database

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"slices"
	"strconv"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/attemptobservation"
	"relay-leaf/backend/internal/database/ent/predicate"
	"relay-leaf/backend/internal/database/ent/requestobservation"
	"relay-leaf/backend/internal/observation"
)

var ErrObservationNotFound = errors.New("observation is no longer available")

type AttemptQuery struct {
	ObservationQuery
	UpstreamID, CredentialID int64
	WireModel                string
	ReasoningEffort          string
	Outcome                  string
	GroupBy                  string
}

type SavedAttempt struct {
	RequestID string `json:"request_id"`
	Ordinal   int    `json:"ordinal"`
	observation.Attempt
}

type ObservationStats struct {
	Count        int                         `json:"count"`
	Groups       []observation.UsageGroup    `json:"groups"`
	Unclassified int                         `json:"unclassified"`
	UnknownStart int                         `json:"unknown_start,omitempty"`
	Outcomes     *observation.OutcomeCounts  `json:"outcomes,omitempty"`
	Latency      *observation.LatencySummary `json:"latency,omitempty"`
}

type AttemptBreakdown struct {
	GroupBy string                 `json:"group_by"`
	Items   []AttemptBreakdownItem `json:"items"`
}

type AttemptBreakdownItem struct {
	Key          string                     `json:"key"`
	Count        int                        `json:"count"`
	Outcomes     observation.OutcomeCounts  `json:"outcomes"`
	Latency      observation.LatencySummary `json:"latency"`
	Groups       []observation.UsageGroup   `json:"groups"`
	Unclassified int                        `json:"unclassified"`
}

type attemptAccumulator struct {
	count        int
	outcomes     observation.OutcomeCounts
	ttfb         []int64
	ttft         []int64
	duration     []int64
	totals       groupTotals
	unclassified int
}

func newAttemptAccumulator() *attemptAccumulator {
	return &attemptAccumulator{totals: make(groupTotals)}
}

func (a *attemptAccumulator) add(attempt observation.Attempt) {
	a.count++
	a.outcomes.Add(attempt)
	if attempt.TTFBMs != nil {
		a.ttfb = append(a.ttfb, *attempt.TTFBMs)
	}
	if attempt.TTFTMs != nil {
		a.ttft = append(a.ttft, *attempt.TTFTMs)
	}
	if dur, ok := observation.AttemptDurationMs(attempt); ok {
		a.duration = append(a.duration, dur)
	}
	if group, ok := attempt.UsageGroup(); ok {
		a.totals.add(group)
	} else {
		a.unclassified++
	}
}

func (a *attemptAccumulator) addRow(row *ent.AttemptObservation) error {
	a.count++
	a.outcomes.AddOutcome(row.Outcome)
	if row.TtfbMs != nil {
		a.ttfb = append(a.ttfb, *row.TtfbMs)
	}
	if row.TtftMs != nil {
		a.ttft = append(a.ttft, *row.TtftMs)
	}
	if row.DurationMs != nil {
		a.duration = append(a.duration, *row.DurationMs)
	}
	if row.Semantics == "" || len(row.UsageJSON) == 0 {
		a.unclassified++
		return nil
	}
	var group observation.UsageGroup
	if err := json.Unmarshal(row.UsageJSON, &group); err != nil {
		return ErrUnverifiedDatabase
	}
	if group.Semantics == "" {
		group.Semantics = row.Semantics
	}
	a.totals.add(group)
	return nil
}

func validRequestOutcome(outcome string) bool {
	switch outcome {
	case "", "ok", "failed", "canceled":
		return true
	default:
		return false
	}
}

func classifyRequestOutcome(req observation.Request) string {
	if req.Stage == "canceled" || req.ErrorCode == "canceled" {
		return "canceled"
	}
	if req.ErrorCode != "" || req.ErrorStatus >= 400 {
		return "failed"
	}
	var effective *observation.Attempt
	if req.Delivery != nil && req.Delivery.Attempt > 0 && req.Delivery.Attempt <= len(req.Attempts) {
		a := req.Attempts[req.Delivery.Attempt-1]
		effective = &a
	} else if len(req.Attempts) > 0 {
		a := req.Attempts[len(req.Attempts)-1]
		effective = &a
	}
	if effective != nil {
		switch observation.ClassifyAttemptOutcome(*effective) {
		case "canceled":
			return "canceled"
		case "success_2xx":
			return "ok"
		default:
			return "failed"
		}
	}
	return "ok"
}

func validAttemptOutcome(outcome string) bool {
	switch outcome {
	case "", "ok", "rate_limited", "client_error", "server_or_transport_error", "canceled", "failed":
		return true
	default:
		return false
	}
}

func attemptOutcomePredicate(filter string) predicate.AttemptObservation {
	switch filter {
	case "ok":
		return attemptobservation.OutcomeEQ("success_2xx")
	case "rate_limited":
		return attemptobservation.OutcomeEQ("rate_limited_429")
	case "client_error":
		return attemptobservation.OutcomeEQ("client_4xx")
	case "server_or_transport_error":
		return attemptobservation.OutcomeEQ("server_or_transport")
	case "canceled":
		return attemptobservation.OutcomeEQ("canceled")
	case "failed":
		return attemptobservation.OutcomeIn("rate_limited_429", "client_4xx", "server_or_transport")
	default:
		return nil
	}
}

func validAttemptGroupBy(groupBy string) bool {
	switch groupBy {
	case "", "upstream", "credential", "wire_model", "caller", "reasoning_effort":
		return true
	default:
		return false
	}
}

func attemptRowGroupKey(groupBy string, row *ent.AttemptObservation) string {
	switch groupBy {
	case "upstream":
		if row.UpstreamID != nil && *row.UpstreamID > 0 {
			return strconv.FormatInt(*row.UpstreamID, 10)
		}
		return ""
	case "credential":
		if row.CredentialID != nil && *row.CredentialID > 0 {
			return strconv.FormatInt(*row.CredentialID, 10)
		}
		return ""
	case "wire_model":
		return row.WireModel
	case "caller":
		if row.CallerID != nil && *row.CallerID > 0 {
			return strconv.FormatInt(*row.CallerID, 10)
		}
		return ""
	case "reasoning_effort":
		return row.ReasoningEffort
	default:
		return ""
	}
}

type attemptCursor struct {
	StartedAt *time.Time `json:"t,omitempty"`
	RequestID string     `json:"r"`
	Ordinal   int        `json:"o"`
}

func encodeAttemptCursor(startedAt time.Time, requestID string, ordinal int) string {
	cursor := attemptCursor{RequestID: requestID, Ordinal: ordinal}
	if !startedAt.IsZero() {
		utc := startedAt.UTC()
		cursor.StartedAt = &utc
	}
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeAttemptCursor(encoded string) (SavedAttempt, error) {
	if len(encoded) == 0 || len(encoded) > 512 {
		return SavedAttempt{}, ErrInvalidObservationRange
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return SavedAttempt{}, ErrInvalidObservationRange
	}
	var cursor attemptCursor
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cursor); err != nil {
		return SavedAttempt{}, ErrInvalidObservationRange
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return SavedAttempt{}, ErrInvalidObservationRange
	}
	if cursor.RequestID == "" || cursor.Ordinal < 1 {
		return SavedAttempt{}, ErrInvalidObservationRange
	}
	anchor := SavedAttempt{RequestID: cursor.RequestID, Ordinal: cursor.Ordinal}
	if cursor.StartedAt != nil {
		anchor.StartedAt = cursor.StartedAt.UTC()
	}
	return anchor, nil
}

func validateAttemptQuery(filter AttemptQuery) error {
	if filter.Limit < 1 || filter.Limit > 200 ||
		(!filter.Since.IsZero() && !filter.Until.IsZero() && filter.Since.After(filter.Until)) ||
		!validAttemptGroupBy(filter.GroupBy) || !validAttemptOutcome(filter.Outcome) {
		return ErrInvalidObservationRange
	}
	return nil
}

func applyAttemptBaseFilters(query *ent.AttemptObservationQuery, mainCutoff time.Time, filter AttemptQuery) *ent.AttemptObservationQuery {
	query.Where(attemptobservation.RequestStartedAtGT(mainCutoff))
	if filter.CallerID > 0 {
		query.Where(attemptobservation.CallerIDEQ(filter.CallerID))
	}
	if filter.UpstreamID > 0 {
		query.Where(attemptobservation.UpstreamIDEQ(filter.UpstreamID))
	}
	if filter.CredentialID > 0 {
		query.Where(attemptobservation.CredentialIDEQ(filter.CredentialID))
	}
	if filter.WireModel != "" {
		query.Where(attemptobservation.WireModelEQ(filter.WireModel))
	}
	if filter.ReasoningEffort != "" {
		query.Where(attemptobservation.ReasoningEffortEQ(filter.ReasoningEffort))
	}
	if pred := attemptOutcomePredicate(filter.Outcome); pred != nil {
		query.Where(pred)
	}
	return query
}

func (s *Store) QueryAttempts(ctx context.Context, filter AttemptQuery, withList bool) ([]SavedAttempt, ObservationStats, error) {
	if err := validateAttemptQuery(filter); err != nil {
		return nil, ObservationStats{}, err
	}
	var cursorAnchor SavedAttempt
	hasCursor := withList && filter.Cursor != ""
	if hasCursor {
		var err error
		cursorAnchor, err = decodeAttemptCursor(filter.Cursor)
		if err != nil {
			return nil, ObservationStats{}, err
		}
	}
	items := make([]SavedAttempt, 0)
	var stats ObservationStats
	err := s.readConfig(ctx, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		mainCutoff := retention.mainCutoff(time.Now())
		stats, _, err = queryAttemptStatsTx(ctx, tx, mainCutoff, filter)
		if err != nil {
			return err
		}
		if withList {
			items, _, err = queryAttemptsPageTx(ctx, tx, mainCutoff, filter, hasCursor, cursorAnchor)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return items, stats, err
}

func (s *Store) QueryAttemptsPage(ctx context.Context, filter AttemptQuery) ([]SavedAttempt, string, error) {
	if err := validateAttemptQuery(filter); err != nil {
		return nil, "", err
	}
	var cursorAnchor SavedAttempt
	hasCursor := filter.Cursor != ""
	if hasCursor {
		var err error
		cursorAnchor, err = decodeAttemptCursor(filter.Cursor)
		if err != nil {
			return nil, "", err
		}
	}
	var (
		items      []SavedAttempt
		nextCursor string
	)
	err := s.readConfig(ctx, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		items, nextCursor, err = queryAttemptsPageTx(ctx, tx, retention.mainCutoff(time.Now()), filter, hasCursor, cursorAnchor)
		return err
	})
	if items == nil {
		items = make([]SavedAttempt, 0)
	}
	return items, nextCursor, err
}

func (s *Store) QueryAttemptStats(ctx context.Context, filter AttemptQuery) (ObservationStats, *AttemptBreakdown, error) {
	if err := validateAttemptQuery(filter); err != nil {
		return ObservationStats{}, nil, err
	}
	var (
		stats     ObservationStats
		breakdown *AttemptBreakdown
	)
	err := s.readConfig(ctx, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		stats, breakdown, err = queryAttemptStatsTx(ctx, tx, retention.mainCutoff(time.Now()), filter)
		return err
	})
	return stats, breakdown, err
}

func queryAttemptsPageTx(ctx context.Context, tx transaction, mainCutoff time.Time, filter AttemptQuery, hasCursor bool, cursorAnchor SavedAttempt) ([]SavedAttempt, string, error) {
	hasTimeBound := !filter.Since.IsZero() || !filter.Until.IsZero()
	if hasCursor && cursorAnchor.StartedAt.IsZero() && hasTimeBound {
		return make([]SavedAttempt, 0), "", nil
	}
	query := applyAttemptBaseFilters(tx.AttemptObservation.Query(), mainCutoff, filter)
	if hasTimeBound {
		query.Where(attemptobservation.StartedAtNotNil())
		if !filter.Since.IsZero() {
			query.Where(attemptobservation.StartedAtGTE(filter.Since.UTC()))
		}
		if !filter.Until.IsZero() {
			query.Where(attemptobservation.StartedAtLTE(filter.Until.UTC()))
		}
	}
	if hasCursor {
		if cursorAnchor.StartedAt.IsZero() {
			query.Where(
				attemptobservation.StartedAtIsNil(),
				attemptobservation.Or(
					attemptobservation.RequestIDLT(cursorAnchor.RequestID),
					attemptobservation.And(
						attemptobservation.RequestIDEQ(cursorAnchor.RequestID),
						attemptobservation.OrdinalLT(cursorAnchor.Ordinal),
					),
				),
			)
		} else {
			afterAnchor := []predicate.AttemptObservation{
				attemptobservation.StartedAtLT(cursorAnchor.StartedAt),
				attemptobservation.And(
					attemptobservation.StartedAtEQ(cursorAnchor.StartedAt),
					attemptobservation.RequestIDLT(cursorAnchor.RequestID),
				),
				attemptobservation.And(
					attemptobservation.StartedAtEQ(cursorAnchor.StartedAt),
					attemptobservation.RequestIDEQ(cursorAnchor.RequestID),
					attemptobservation.OrdinalLT(cursorAnchor.Ordinal),
				),
			}
			if !hasTimeBound {
				afterAnchor = append(afterAnchor, attemptobservation.StartedAtIsNil())
			}
			query.Where(attemptobservation.Or(afterAnchor...))
		}
	}
	rows, err := query.
		Order(
			attemptobservation.ByStartedAt(entsql.OrderDesc(), entsql.OrderNullsLast()),
			attemptobservation.ByRequestID(entsql.OrderDesc()),
			attemptobservation.ByOrdinal(entsql.OrderDesc()),
		).
		Limit(filter.Limit + 1).
		Select(
			attemptobservation.FieldRequestID,
			attemptobservation.FieldOrdinal,
			attemptobservation.FieldStartedAt,
			attemptobservation.FieldAttemptJSON,
		).
		All(ctx)
	if err != nil {
		return nil, "", dbError("read attempt observations", err)
	}
	var nextCursor string
	if len(rows) > filter.Limit {
		rows = rows[:filter.Limit]
		lastRow := rows[len(rows)-1]
		var lastStarted time.Time
		if lastRow.StartedAt != nil {
			lastStarted = lastRow.StartedAt.UTC()
		}
		nextCursor = encodeAttemptCursor(lastStarted, lastRow.RequestID, lastRow.Ordinal)
	}
	items := make([]SavedAttempt, 0, len(rows))
	for _, row := range rows {
		var attempt observation.Attempt
		if err := json.Unmarshal(row.AttemptJSON, &attempt); err != nil {
			return nil, "", ErrUnverifiedDatabase
		}
		items = append(items, SavedAttempt{
			RequestID: row.RequestID,
			Ordinal:   row.Ordinal,
			Attempt:   attempt,
		})
	}
	return items, nextCursor, nil
}

func queryAttemptStatsTx(ctx context.Context, tx transaction, mainCutoff time.Time, filter AttemptQuery) (ObservationStats, *AttemptBreakdown, error) {
	overall := newAttemptAccumulator()
	var grouped map[string]*attemptAccumulator
	if filter.GroupBy != "" {
		grouped = make(map[string]*attemptAccumulator)
	}
	var stats ObservationStats
	consumeRow := func(row *ent.AttemptObservation) error {
		if err := overall.addRow(row); err != nil {
			return err
		}
		if grouped != nil {
			key := attemptRowGroupKey(filter.GroupBy, row)
			bucket := grouped[key]
			if bucket == nil {
				bucket = newAttemptAccumulator()
				grouped[key] = bucket
			}
			if err := bucket.addRow(row); err != nil {
				return err
			}
		}
		return nil
	}

	statsFields := []string{
		attemptobservation.FieldRequestID,
		attemptobservation.FieldOrdinal,
		attemptobservation.FieldStartedAt,
		attemptobservation.FieldCallerID,
		attemptobservation.FieldUpstreamID,
		attemptobservation.FieldCredentialID,
		attemptobservation.FieldWireModel,
		attemptobservation.FieldReasoningEffort,
		attemptobservation.FieldOutcome,
		attemptobservation.FieldTtfbMs,
		attemptobservation.FieldTtftMs,
		attemptobservation.FieldDurationMs,
		attemptobservation.FieldSemantics,
		attemptobservation.FieldUsageJSON,
	}

	// Pass 1: known-start attempts (started_at IS NOT NULL) using index keyset scan.
	var lastKnown *ent.AttemptObservation
	for {
		query := applyAttemptBaseFilters(tx.AttemptObservation.Query(), mainCutoff, filter).
			Where(attemptobservation.StartedAtNotNil())
		if !filter.Since.IsZero() {
			query.Where(attemptobservation.StartedAtGTE(filter.Since.UTC()))
		}
		if !filter.Until.IsZero() {
			query.Where(attemptobservation.StartedAtLTE(filter.Until.UTC()))
		}
		if lastKnown != nil && lastKnown.StartedAt != nil {
			ts := lastKnown.StartedAt.UTC()
			query.Where(attemptobservation.Or(
				attemptobservation.StartedAtLT(ts),
				attemptobservation.And(
					attemptobservation.StartedAtEQ(ts),
					attemptobservation.RequestIDLT(lastKnown.RequestID),
				),
				attemptobservation.And(
					attemptobservation.StartedAtEQ(ts),
					attemptobservation.RequestIDEQ(lastKnown.RequestID),
					attemptobservation.OrdinalLT(lastKnown.Ordinal),
				),
			))
		}
		rows, err := query.
			Order(
				attemptobservation.ByStartedAt(entsql.OrderDesc()),
				attemptobservation.ByRequestID(entsql.OrderDesc()),
				attemptobservation.ByOrdinal(entsql.OrderDesc()),
			).
			Limit(observationReclaimBatch).
			Select(statsFields...).
			All(ctx)
		if err != nil {
			return ObservationStats{}, nil, dbError("read attempt observation stats", err)
		}
		for _, row := range rows {
			if err := consumeRow(row); err != nil {
				return ObservationStats{}, nil, err
			}
		}
		if len(rows) < observationReclaimBatch {
			break
		}
		lastKnown = rows[len(rows)-1]
	}

	// Pass 2: unknown-start attempts (started_at IS NULL).
	hasTimeBound := !filter.Since.IsZero() || !filter.Until.IsZero()
	if hasTimeBound {
		unknownCount, err := applyAttemptBaseFilters(tx.AttemptObservation.Query(), mainCutoff, filter).
			Where(attemptobservation.StartedAtIsNil()).
			Count(ctx)
		if err != nil {
			return ObservationStats{}, nil, dbError("count unknown-start attempts", err)
		}
		stats.UnknownStart = unknownCount
	} else {
		var lastUnknown *ent.AttemptObservation
		for {
			query := applyAttemptBaseFilters(tx.AttemptObservation.Query(), mainCutoff, filter).
				Where(attemptobservation.StartedAtIsNil())
			if lastUnknown != nil {
				query.Where(attemptobservation.Or(
					attemptobservation.RequestIDLT(lastUnknown.RequestID),
					attemptobservation.And(
						attemptobservation.RequestIDEQ(lastUnknown.RequestID),
						attemptobservation.OrdinalLT(lastUnknown.Ordinal),
					),
				))
			}
			rows, err := query.
				Order(
					attemptobservation.ByRequestID(entsql.OrderDesc()),
					attemptobservation.ByOrdinal(entsql.OrderDesc()),
				).
				Limit(observationReclaimBatch).
				Select(statsFields...).
				All(ctx)
			if err != nil {
				return ObservationStats{}, nil, dbError("read unknown-start attempt stats", err)
			}
			for _, row := range rows {
				stats.UnknownStart++
				if err := consumeRow(row); err != nil {
					return ObservationStats{}, nil, err
				}
			}
			if len(rows) < observationReclaimBatch {
				break
			}
			lastUnknown = rows[len(rows)-1]
		}
	}

	outcomes := overall.outcomes
	latency := observation.SummarizeLatency(overall.ttfb, overall.ttft, overall.duration)
	stats.Count = overall.count
	stats.Groups = overall.totals.summarize()
	stats.Unclassified = overall.unclassified
	stats.Outcomes = &outcomes
	stats.Latency = &latency

	var breakdown *AttemptBreakdown
	if grouped != nil {
		breakdownItems := make([]AttemptBreakdownItem, 0, len(grouped))
		for key, acc := range grouped {
			breakdownItems = append(breakdownItems, AttemptBreakdownItem{
				Key:          key,
				Count:        acc.count,
				Outcomes:     acc.outcomes,
				Latency:      observation.SummarizeLatency(acc.ttfb, acc.ttft, acc.duration),
				Groups:       acc.totals.summarize(),
				Unclassified: acc.unclassified,
			})
		}
		slices.SortFunc(breakdownItems, func(a, b AttemptBreakdownItem) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Key, b.Key))
		})
		breakdown = &AttemptBreakdown{
			GroupBy: filter.GroupBy,
			Items:   breakdownItems,
		}
	}
	return stats, breakdown, nil
}

func (s *Store) RequestObservationStats(ctx context.Context, filter ObservationQuery, view string) (ObservationStats, error) {
	if !validRequestOutcome(filter.Outcome) {
		return ObservationStats{}, ErrInvalidObservationRange
	}
	acc := newAttemptAccumulator()
	var stats ObservationStats
	err := s.readConfig(ctx, func(tx transaction) error {
		return walkObservationRows(ctx, tx, filter, func(row *ent.RequestObservation, _ observationRetention) error {
			var request observation.Request
			if err := json.Unmarshal(row.Facts, &request); err != nil {
				return ErrUnverifiedDatabase
			}
			stats.Count++
			attempts := request.Attempts
			if view == "delivery" {
				if request.Delivery == nil || request.Delivery.Attempt <= 0 || request.Delivery.Attempt > len(attempts) ||
					request.Delivery.State == "unknown" {
					stats.Unclassified++
					return nil
				}
				attempts = attempts[request.Delivery.Attempt-1 : request.Delivery.Attempt]
			}
			for _, attempt := range attempts {
				acc.add(attempt)
			}
			return nil
		})
	})
	outcomes := acc.outcomes
	latency := observation.SummarizeLatency(acc.ttfb, acc.ttft, acc.duration)
	stats.Groups = acc.totals.summarize()
	stats.Unclassified += acc.unclassified
	stats.Outcomes = &outcomes
	stats.Latency = &latency
	return stats, err
}

type groupTotals map[string]*groupTotal

type groupTotal struct {
	members int
	fields  map[string]*counterTotal
}

type counterTotal struct {
	sum         big.Int
	known       int
	incomplete  bool
	unfinalized bool
}

func (g groupTotals) add(input observation.UsageGroup) {
	group := g[input.Semantics]
	if group == nil {
		group = &groupTotal{fields: make(map[string]*counterTotal)}
		g[input.Semantics] = group
	}
	group.members++
	for name, subtotal := range input.Counters {
		counter := group.fields[name]
		if counter == nil {
			counter = &counterTotal{}
			group.fields[name] = counter
		}
		if value, ok := new(big.Int).SetString(subtotal.Value, 10); ok {
			counter.known++
			counter.sum.Add(&counter.sum, value)
		}
		if subtotal.Completeness == "unfinalized" {
			counter.unfinalized = true
		} else if subtotal.Completeness != "complete" {
			counter.incomplete = true
		}
	}
}

func (g groupTotals) summarize() []observation.UsageGroup {
	keys := make([]string, 0, len(g))
	for key := range g {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	result := make([]observation.UsageGroup, 0, len(g))
	for _, key := range keys {
		group := g[key]
		fields := make(map[string]observation.Subtotal, len(group.fields))
		for name, counter := range group.fields {
			value := observation.Subtotal{Completeness: "unknown"}
			if counter.known > 0 {
				value.Value = counter.sum.String()
				switch {
				case counter.known != group.members || counter.incomplete:
					value.Completeness = "partial"
				case counter.unfinalized:
					value.Completeness = "unfinalized"
				default:
					value.Completeness = "complete"
				}
			}
			fields[name] = value
		}
		result = append(result, observation.UsageGroup{Semantics: key, Counters: fields})
	}
	return result
}

func walkObservationRows(ctx context.Context, tx transaction, filter ObservationQuery, consume func(*ent.RequestObservation, observationRetention) error) error {
	if filter.Limit < 1 || filter.Limit > 200 || (!filter.Since.IsZero() && !filter.Until.IsZero() && filter.Since.After(filter.Until)) {
		return ErrInvalidObservationRange
	}
	retention, err := readObservationRetention(ctx, tx)
	if err != nil {
		return err
	}
	cutoff := retention.mainCutoff(time.Now())
	var last *ent.RequestObservation
	for {
		query := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(cutoff))
		if !filter.Since.IsZero() {
			query.Where(requestobservation.StartedAtGTE(filter.Since.UTC()))
		}
		if !filter.Until.IsZero() {
			query.Where(requestobservation.StartedAtLTE(filter.Until.UTC()))
		}
		if filter.CallerID > 0 {
			query.Where(requestobservation.CallerIDEQ(filter.CallerID))
		}
		if filter.RequestProfileID > 0 {
			query.Where(requestobservation.RequestProfileIDEQ(filter.RequestProfileID))
		}
		if filter.Operation != "" {
			query.Where(requestobservation.OperationEQ(filter.Operation))
		}
		if filter.Model != "" {
			query.Where(requestobservation.ModelEQ(filter.Model))
		}
		if filter.ReasoningEffort != "" {
			query.Where(requestobservation.ReasoningEffortEQ(filter.ReasoningEffort))
		}
		if filter.Outcome != "" {
			query.Where(requestobservation.OutcomeEQ(filter.Outcome))
		}
		if last != nil {
			query.Where(requestobservation.Or(
				requestobservation.StartedAtLT(last.StartedAt),
				requestobservation.And(requestobservation.StartedAtEQ(last.StartedAt), requestobservation.IDLT(last.ID))))
		}
		rows, err := query.Order(requestobservation.ByStartedAt(entsql.OrderDesc()), requestobservation.ByID(entsql.OrderDesc())).
			Limit(observationReclaimBatch).Select(requestobservation.FieldID, requestobservation.FieldStartedAt, requestobservation.FieldFacts).All(ctx)
		if err != nil {
			return dbError("read observation groups", err)
		}
		for _, row := range rows {
			if err := consume(row, retention); err != nil {
				return err
			}
		}
		if len(rows) < observationReclaimBatch {
			return nil
		}
		last = rows[len(rows)-1]
	}
}

func (s *Store) ObservationDiagnostics(ctx context.Context, id string, text bool) ([]observation.Diagnostic, error) {
	result := make([]observation.Diagnostic, 0)
	err := s.readConfig(ctx, func(tx transaction) error {
		r, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		row, err := tx.RequestObservation.Query().Where(requestobservation.IDEQ(id), requestobservation.StartedAtGT(r.mainCutoff(time.Now()))).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrObservationNotFound
		}
		if err != nil {
			return dbError("read observation diagnostics", err)
		}
		var request observation.Request
		if err := json.Unmarshal(row.Facts, &request); err != nil {
			return ErrUnverifiedDatabase
		}
		result = append(result, request.Diagnostics...)
		if !text {
			return nil
		}
		for i := range result {
			if result[i].TextState == "recorded" {
				result[i].TextState = "policy_excluded"
			}
		}
		items, err := retainedObservationText(row, r, time.Now())
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.Index < 0 || item.Index >= len(result) {
				return ErrUnverifiedDatabase
			}
			result[item.Index].Text = item.Text
			result[item.Index].TextState = "recorded"
		}
		return nil
	})
	return result, err
}

func retainedObservationText(row *ent.RequestObservation, retention observationRetention, now time.Time) ([]observationText, error) {
	if len(row.DiagnosticText) == 0 || !row.StartedAt.After(retention.textUntil) {
		return nil, nil
	}
	var items []observationText
	if err := json.Unmarshal(row.DiagnosticText, &items); err != nil {
		return nil, ErrUnverifiedDatabase
	}
	items = slices.DeleteFunc(items, func(item observationText) bool {
		return !item.At.After(retention.textFormedUntil) || item.Expires.IsZero() ||
			!item.Expires.After(now) || !item.At.Add(retention.policy.Text).After(now)
	})
	return items, nil
}

func (s *Store) reclaimObservationText(ctx context.Context, now, explicit time.Time) error {
	var after string
	for {
		var batchLen int
		err := s.maintainConfig(ctx, "reclaim observation text", []string{requestobservation.Table}, func(tx transaction) error {
			retention, err := readObservationRetention(ctx, tx)
			if err != nil {
				return err
			}
			query := tx.RequestObservation.Query().Where(requestobservation.DiagnosticTextNotNil(), requestobservation.IDGT(after)).
				Order(requestobservation.ByID()).Limit(observationReclaimBatch)
			if !explicit.IsZero() {
				query.Where(requestobservation.StartedAtLTE(explicit))
			}
			rows, err := query.Select(requestobservation.FieldStartedAt, requestobservation.FieldDiagnosticText).All(ctx)
			if err != nil {
				return dbError("read diagnostic text to reclaim", err)
			}
			batchLen = len(rows)
			for _, row := range rows {
				after = row.ID
				text, err := retainedObservationText(row, retention, now)
				if err != nil {
					return err
				}
				change := tx.RequestObservation.UpdateOneID(row.ID)
				if len(text) == 0 {
					err = change.ClearDiagnosticText().Exec(ctx)
				} else {
					encoded, _ := json.Marshal(text)
					if string(encoded) != string(row.DiagnosticText) {
						err = change.SetDiagnosticText(encoded).Exec(ctx)
					}
				}
				if err != nil {
					return dbError("reclaim diagnostic text", err)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if batchLen < observationReclaimBatch {
			return nil
		}
	}
}
