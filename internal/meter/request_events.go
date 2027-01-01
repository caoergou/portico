package meter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

type requestEventReader interface {
	RequestEventRows(context.Context, time.Time, time.Time) (*sql.Rows, error)
}

// VisitRequestEvents visits request event candidates in [from, through], newest first.
// Only the fields for event classification, display and CostSummary are
// guaranteed. The visitor must discard its results on error.
func (l *Ledger) VisitRequestEvents(ctx context.Context, from, through time.Time, visit func(Row)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st := l.attachedStore()
	if st == nil {
		var rows []Row
		err := l.EachSince(ctx, from, func(row Row) {
			if !row.Time.After(through) {
				rows = append(rows, row)
			}
		})
		if err != nil {
			return err
		}
		slices.SortStableFunc(rows, func(a, b Row) int { return b.Time.Compare(a.Time) })
		for _, row := range rows {
			if ctx.Err() != nil {
				break
			}
			visit(row)
		}
		return ctx.Err()
	}
	reader, ok := st.(requestEventReader)
	if !ok {
		return errors.New("ledger store cannot stream request events")
	}
	rows, err := reader.RequestEventRows(ctx, from, through)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var row Row
		var created string
		var dims, attempts, skipped sql.RawBytes
		if err := rows.Scan(&created, &row.RequestID, &row.User, &row.PrincipalKind, &row.Client, &row.Capability, &row.RequestedModel, &row.Status, &row.Error,
			&row.Microdollars, &row.Currency, &row.PriceSource, &row.CostPending, &row.CostEstimated, &row.DeploymentID, &row.Plugin, &dims, &attempts, &skipped); err != nil {
			return err
		}
		at, err := parseTimeFlexible(created)
		if err != nil {
			return err
		}
		row.Time = at.UTC()
		row.Currency, row.CostPending, row.CostEstimated = recordedCost(row.Currency, row.Microdollars, row.PriceSource, row.Status, row.CostPending, row.CostEstimated)
		if row.Time.Before(from) || row.Time.After(through) {
			return errors.New("request timestamp outside snapshot range")
		}
		// Empty text means none, as in every other reader. Damaged text stays an error.
		if len(dims) > 0 {
			if err := json.Unmarshal(dims, &row.Dims); err != nil {
				return err
			}
		}
		if len(attempts) > 0 {
			if err := json.Unmarshal(attempts, &row.Attempts); err != nil {
				return err
			}
		}
		if len(skipped) > 0 && string(skipped) != "[]" {
			if err := json.Unmarshal(skipped, &row.Skipped); err != nil {
				return err
			}
		}
		visit(row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

type failureReader interface {
	FailedSince(context.Context, time.Time, ...string) (bool, error)
}

// FailedSince reports whether any process on this store recorded a request with
// one of these errors at or after since. Without a store there is no other process.
func (l *Ledger) FailedSince(ctx context.Context, since time.Time, codes ...string) (bool, error) {
	if reader, ok := l.attachedStore().(failureReader); ok {
		return reader.FailedSince(ctx, since, codes...)
	}
	return false, nil
}
