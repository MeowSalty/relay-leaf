package database

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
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
}

type SavedAttempt struct {
	RequestID string `json:"request_id"`
	Ordinal   int    `json:"ordinal"`
	observation.Attempt
}

type ObservationStats struct {
	Count        int                      `json:"count"`
	Groups       []observation.UsageGroup `json:"groups"`
	Unclassified int                      `json:"unclassified"`
	UnknownStart int                      `json:"unknown_start,omitempty"`
}

func (s *Store) QueryAttempts(ctx context.Context, filter AttemptQuery, withList bool) ([]SavedAttempt, ObservationStats, error) {
	if filter.Limit < 1 || filter.Limit > 200 || (!filter.Since.IsZero() && !filter.Until.IsZero() && filter.Since.After(filter.Until)) {
		return nil, ObservationStats{}, ErrInvalidObservationRange
	}
	items := make([]SavedAttempt, 0)
	totals := make(groupTotals)
	var stats ObservationStats
	err := s.readConfig(ctx, func(tx transaction) error {
		groupFilter := filter.ObservationQuery
		groupFilter.Since = time.Time{}
		return walkObservationRows(ctx, tx, groupFilter, func(row *ent.RequestObservation, _ observationRetention) error {
			var request observation.Request
			if err := json.Unmarshal(row.Facts, &request); err != nil {
				return ErrUnverifiedDatabase
			}
			for i, attempt := range request.Attempts {
				if filter.UpstreamID > 0 && attempt.UpstreamID != filter.UpstreamID ||
					filter.CredentialID > 0 && attempt.CredentialID != filter.CredentialID ||
					filter.WireModel != "" && attempt.WireModel != filter.WireModel {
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
				stats.Count++
				if group, ok := attempt.UsageGroup(); ok {
					totals.add(group)
				} else {
					stats.Unclassified++
				}
				if withList {
					items = append(items, SavedAttempt{RequestID: row.ID, Ordinal: i + 1, Attempt: attempt})
				}
			}
			if len(items) > filter.Limit+observationReclaimBatch {
				items = limitAttempts(items, filter.Limit)
			}
			return nil
		})
	})
	stats.Groups = totals.summarize()
	return limitAttempts(items, filter.Limit), stats, err
}

func limitAttempts(items []SavedAttempt, limit int) []SavedAttempt {
	slices.SortFunc(items, func(a, b SavedAttempt) int {
		if order := b.StartedAt.Compare(a.StartedAt); order != 0 {
			return order
		}
		if order := strings.Compare(b.RequestID, a.RequestID); order != 0 {
			return order
		}
		return b.Ordinal - a.Ordinal
	})
	return items[:min(limit, len(items))]
}

func (s *Store) RequestObservationStats(ctx context.Context, filter ObservationQuery, view string) (ObservationStats, error) {
	totals := make(groupTotals)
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
				if group, ok := attempt.UsageGroup(); ok {
					totals.add(group)
				} else {
					stats.Unclassified++
				}
			}
			return nil
		})
	})
	stats.Groups = totals.summarize()
	return stats, err
}

type groupTotals map[string]*groupTotal

type groupTotal struct {
	members int
	fields  map[string]*counterTotal
}

type counterTotal struct {
	sum        big.Int
	known      int
	incomplete bool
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
		counter.incomplete = counter.incomplete || subtotal.Completeness != "complete"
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
				value.Completeness = "complete"
				if counter.known != group.members || counter.incomplete {
					value.Completeness = "partial"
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
	return s.maintainConfig(ctx, "reclaim observation text", []string{requestobservation.Table}, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		var after string
		for {
			query := tx.RequestObservation.Query().Where(requestobservation.DiagnosticTextNotNil(), requestobservation.IDGT(after)).
				Order(requestobservation.ByID()).Limit(observationReclaimBatch)
			if !explicit.IsZero() {
				query.Where(requestobservation.StartedAtLTE(explicit))
			}
			rows, err := query.Select(requestobservation.FieldStartedAt, requestobservation.FieldDiagnosticText).All(ctx)
			if err != nil {
				return dbError("read diagnostic text to reclaim", err)
			}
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
			if len(rows) < observationReclaimBatch {
				return nil
			}
		}
	})
}
