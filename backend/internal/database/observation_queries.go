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
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent"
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

func matchesAttemptOutcome(attempt observation.Attempt, filter string) bool {
	if filter == "" {
		return true
	}
	classified := observation.ClassifyAttemptOutcome(attempt)
	switch filter {
	case "ok":
		return classified == "success_2xx"
	case "rate_limited":
		return classified == "rate_limited_429"
	case "client_error":
		return classified == "client_4xx"
	case "server_or_transport_error":
		return classified == "server_or_transport"
	case "canceled":
		return classified == "canceled"
	case "failed":
		return classified == "rate_limited_429" || classified == "client_4xx" || classified == "server_or_transport"
	default:
		return false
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

func attemptGroupKey(groupBy string, req observation.Request, attempt observation.Attempt) string {
	switch groupBy {
	case "upstream":
		if attempt.UpstreamID > 0 {
			return strconv.FormatInt(attempt.UpstreamID, 10)
		}
		return ""
	case "credential":
		if attempt.CredentialID > 0 {
			return strconv.FormatInt(attempt.CredentialID, 10)
		}
		return ""
	case "wire_model":
		return attempt.WireModel
	case "caller":
		if req.CallerID > 0 {
			return strconv.FormatInt(req.CallerID, 10)
		}
		return ""
	case "reasoning_effort":
		return attempt.ReasoningEffort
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

func (s *Store) QueryAttempts(ctx context.Context, filter AttemptQuery, withList bool) ([]SavedAttempt, ObservationStats, error) {
	items, _, stats, _, err := s.queryAttempts(ctx, filter, withList)
	return items, stats, err
}

func (s *Store) QueryAttemptsPage(ctx context.Context, filter AttemptQuery) ([]SavedAttempt, string, error) {
	items, nextCursor, _, _, err := s.queryAttempts(ctx, filter, true)
	return items, nextCursor, err
}

func (s *Store) QueryAttemptStats(ctx context.Context, filter AttemptQuery) (ObservationStats, *AttemptBreakdown, error) {
	_, _, stats, breakdown, err := s.queryAttempts(ctx, filter, false)
	return stats, breakdown, err
}

func (s *Store) queryAttempts(ctx context.Context, filter AttemptQuery, withList bool) ([]SavedAttempt, string, ObservationStats, *AttemptBreakdown, error) {
	if filter.Limit < 1 || filter.Limit > 200 || (!filter.Since.IsZero() && !filter.Until.IsZero() && filter.Since.After(filter.Until)) || !validAttemptGroupBy(filter.GroupBy) || !validAttemptOutcome(filter.Outcome) {
		return nil, "", ObservationStats{}, nil, ErrInvalidObservationRange
	}
	var cursorAnchor SavedAttempt
	hasCursor := withList && filter.Cursor != ""
	if hasCursor {
		var err error
		cursorAnchor, err = decodeAttemptCursor(filter.Cursor)
		if err != nil {
			return nil, "", ObservationStats{}, nil, err
		}
	}
	items := make([]SavedAttempt, 0)
	overall := newAttemptAccumulator()
	var grouped map[string]*attemptAccumulator
	if filter.GroupBy != "" {
		grouped = make(map[string]*attemptAccumulator)
	}
	var stats ObservationStats
	err := s.readConfig(ctx, func(tx transaction) error {
		groupFilter := filter.ObservationQuery
		groupFilter.Since = time.Time{}
		groupFilter.Cursor = ""
		return walkObservationRows(ctx, tx, groupFilter, func(row *ent.RequestObservation, _ observationRetention) error {
			var request observation.Request
			if err := json.Unmarshal(row.Facts, &request); err != nil {
				return ErrUnverifiedDatabase
			}
			for i, attempt := range request.Attempts {
				if filter.UpstreamID > 0 && attempt.UpstreamID != filter.UpstreamID ||
					filter.CredentialID > 0 && attempt.CredentialID != filter.CredentialID ||
					filter.WireModel != "" && attempt.WireModel != filter.WireModel ||
					filter.ReasoningEffort != "" && attempt.ReasoningEffort != filter.ReasoningEffort ||
					!matchesAttemptOutcome(attempt, filter.Outcome) {
					continue
				}
				if attempt.StartedAt.IsZero() {
					stats.UnknownStart++
					if !filter.Since.IsZero() || !filter.Until.IsZero() {
						continue
					}
				}
				if !filter.Since.IsZero() && attempt.StartedAt.Before(filter.Since) ||
					!filter.Until.IsZero() && attempt.StartedAt.After(filter.Until) {
					continue
				}
				overall.add(attempt)
				if grouped != nil {
					key := attemptGroupKey(filter.GroupBy, request, attempt)
					bucket := grouped[key]
					if bucket == nil {
						bucket = newAttemptAccumulator()
						grouped[key] = bucket
					}
					bucket.add(attempt)
				}
				if withList {
					candidate := SavedAttempt{RequestID: row.ID, Ordinal: i + 1, Attempt: attempt}
					if !hasCursor || compareSavedAttemptsDesc(cursorAnchor, candidate) < 0 {
						items = append(items, candidate)
					}
				}
			}
			if len(items) > filter.Limit+1+observationReclaimBatch {
				items = limitAttempts(items, filter.Limit+1)
			}
			return nil
		})
	})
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
	items = limitAttempts(items, filter.Limit+1)
	var nextCursor string
	if len(items) > filter.Limit {
		items = items[:filter.Limit]
		last := items[len(items)-1]
		nextCursor = encodeAttemptCursor(last.StartedAt, last.RequestID, last.Ordinal)
	}
	return items, nextCursor, stats, breakdown, err
}

func compareSavedAttemptsDesc(a, b SavedAttempt) int {
	if order := b.StartedAt.Compare(a.StartedAt); order != 0 {
		return order
	}
	if order := strings.Compare(b.RequestID, a.RequestID); order != 0 {
		return order
	}
	return b.Ordinal - a.Ordinal
}

func limitAttempts(items []SavedAttempt, limit int) []SavedAttempt {
	slices.SortFunc(items, compareSavedAttemptsDesc)
	return items[:min(limit, len(items))]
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
			if filter.Model != "" && request.Model != filter.Model {
				return nil
			}
			if filter.ReasoningEffort != "" && request.ReasoningEffort != filter.ReasoningEffort {
				return nil
			}
			if filter.Outcome != "" && classifyRequestOutcome(request) != filter.Outcome {
				return nil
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
	var last *ent.RequestObservation
	for {
		query := tx.RequestObservation.Query().Where(requestobservation.StartedAtGT(retention.mainCutoff(time.Now())))
		if !filter.Since.IsZero() {
			query.Where(requestobservation.StartedAtGTE(filter.Since.UTC()))
		}
		if !filter.Until.IsZero() {
			query.Where(requestobservation.StartedAtLTE(filter.Until.UTC()))
		}
		if filter.CallerID > 0 {
			query.Where(requestobservation.CallerIDEQ(filter.CallerID))
		}
		if last != nil {
			query.Where(requestobservation.Or(
				requestobservation.StartedAtLT(last.StartedAt),
				requestobservation.And(requestobservation.StartedAtEQ(last.StartedAt), requestobservation.IDLT(last.ID))))
		}
		rows, err := query.Order(requestobservation.ByStartedAt(entsql.OrderDesc()), requestobservation.ByID(entsql.OrderDesc())).
			Limit(observationReclaimBatch).Select(requestobservation.FieldStartedAt, requestobservation.FieldFacts).All(ctx)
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
