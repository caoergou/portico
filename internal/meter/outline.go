package meter

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/caoergou/tollarch/internal/db"
)

// RowRef finds a row again after EachOutline.
type RowRef struct {
	id  string
	row *Row // set when no store is attached
}

// EachOutline visits the matching rows, oldest first, with only the fields that
// a list is filtered by: time, request ID, user, capability, requested model,
// client, origin, status, error and what the attempts say about their providers.
// With filter.Evidence it also has what the verdict on its cost needs. Use Rows
// for the complete rows.
//
// With filter.CostPending and filter.Evidence the rows are only for counting:
// they come in no order, Origin is empty except for provider tests, and the
// attempts have no account, only what the verdict needs (see verdictAttempts).
//
// With a store, the filter runs in SQL. Without one every row is visited, so
// the caller must still check each row.
func (l *Ledger) EachOutline(ctx context.Context, filter UsageFilter, fn func(RowRef, Row)) error {
	return l.eachOutline(ctx, filter, "", fn)
}

// EachModelRecord streams one exact recorded model without decoding other
// models in the same period. As for EachOutline, check the filter in memory.
func (l *Ledger) EachModelRecord(ctx context.Context, name string, filter UsageFilter, visit func(Row)) error {
	filter.Evidence = true
	return l.eachOutline(ctx, filter, name, func(_ RowRef, r Row) { visit(r) })
}

func (l *Ledger) eachOutline(ctx context.Context, filter UsageFilter, model string, fn func(RowRef, Row)) error {
	st := l.attachedStore()
	if st == nil {
		return l.Each(func(r Row) { fn(RowRef{row: &r}, r) })
	}
	conds, args := buildUsageFilterWhere(filter)
	if model != "" {
		conds = append(conds, "capability IN (?, ?)")
		args = append(args, "model:managed/"+model, "model:"+model)
	}
	evidence := ""
	if filter.Evidence {
		evidence = ", cost_pending, cost_estimated, microdollars, currency, price_source, dims_json, skipped_json, COALESCE(key_id, ''), COALESCE(key_name, ''), latency_ms, COALESCE(slot_revision, 0), principal_kind, quota_exempt"
	}
	origin, origins := "COALESCE(origin, '')", ` LEFT JOIN (SELECT request_id AS origin_request, origin FROM request_origins) AS origins ON origin_request = request_id`
	if filter.CostPending {
		origin, origins = "''", ""
	}
	q := `SELECT id, request_id, user_id, capability, requested_model, COALESCE(client, ''), ` + origin + `, status, error_code, attempts_json, created_at` + evidence + ` FROM ledger_events` + origins
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	if !filter.CostPending {
		q += " ORDER BY created_at ASC, id ASC"
	}
	q = db.Rebind(storeDialect(st), q)
	return readStore(ctx, st, q, args, func(rows *sql.Rows) error {
		var attempts, created, dims, skipped sql.RawBytes
		var ref RowRef
		var r Row
		into := []any{&ref.id, &r.RequestID, &r.User, &r.Capability, &r.RequestedModel, &r.Client, &r.Origin, &r.Status, &r.Error, &attempts, &created}
		var pending, exempt int
		if filter.Evidence {
			into = append(into, &pending, &r.CostEstimated, &r.Microdollars, &r.Currency, &r.PriceSource, &dims, &skipped, &r.KeyID, &r.Key, &r.LatencyMS, &r.SlotRevision, &r.PrincipalKind, &exempt)
		}
		for rows.Next() {
			// Scan into the same struct but give every row its own pointers and slices.
			r = Row{}
			if err := rows.Scan(into...); err != nil {
				return err
			}
			at, err := parseTimeFlexible(string(created))
			if err != nil {
				return err
			}
			r.Time, r.Origin = at.UTC(), originOf(r.Capability, r.Origin)
			if !filter.Evidence {
				r.Attempts = outlineAttempts(attempts)
			} else {
				r.QuotaExempt = exempt != 0
				r.Currency, r.CostPending, r.CostEstimated = recordedCost(r.Currency, r.Microdollars, r.PriceSource, r.Status, pending != 0, r.CostEstimated)
				// A damaged list reads as empty, as in eventToRow.
				if filter.CostPending {
					r.Attempts = verdictAttempts(attempts)
				} else if len(attempts) > 0 && string(attempts) != "[]" {
					r.Attempts, r.AttemptsUnknown = readAttempts(attempts)
				}
				if len(dims) > 0 && string(dims) != "[]" {
					_ = json.Unmarshal(dims, &r.Dims)
				}
				if len(skipped) > 0 && string(skipped) != "[]" {
					_ = json.Unmarshal(skipped, &r.Skipped)
				}
			}
			fn(ref, r)
		}
		return rows.Err()
	})
}

func outlineAttempts(raw []byte) []Attempt {
	if len(raw) == 0 || string(raw) == "[]" {
		return nil
	}
	var accounts []struct {
		Funding      *FundingSource `json:"funding"`
		ConnectionID string         `json:"connection_id"`
		DeploymentID string         `json:"deployment_id"`
		SupplierName string         `json:"supplier_name"`
		AccountName  string         `json:"account_name"`
		Plugin       string         `json:"plugin"`
		// How the call ended, for the gateway's verdict on the provider.
		Status       string `json:"status"`
		HTTPStatus   int    `json:"http_status"`
		FailureClass string `json:"failure_class"`
		FailureStage string `json:"failure_stage"`
		EndedBy      string `json:"ended_by"`
	}
	// A damaged list reads as no attempts, as in eventToRow.
	if json.Unmarshal(raw, &accounts) != nil {
		return nil
	}
	out := make([]Attempt, len(accounts))
	for i, a := range accounts {
		out[i] = Attempt{Funding: a.Funding, ConnectionID: a.ConnectionID, DeploymentID: a.DeploymentID, SupplierName: a.SupplierName, AccountName: a.AccountName, Plugin: a.Plugin,
			Status: a.Status, HTTPStatus: a.HTTPStatus, FailureClass: a.FailureClass, FailureStage: a.FailureStage, EndedBy: a.EndedBy}
	}
	return out
}

// verdictAttempts reads what a cost verdict needs of the attempts. Reading
// complete ones takes several times as long. A field that the verdict starts to
// use must be added here; the gateway's TestLimitCountsMatchTheirLists compares
// both ways of reading.
func verdictAttempts(raw []byte) []Attempt {
	if len(raw) == 0 || string(raw) == "[]" {
		return nil
	}
	var attempts []struct {
		Status       string `json:"status"`
		HTTPStatus   int    `json:"http_status"`
		FailureClass string `json:"failure_class"`
		FailureStage string `json:"failure_stage"`
		EndedBy      string `json:"ended_by"`
		FirstByteMS  *int64 `json:"first_byte_ms"`
		Dims         []Dim  `json:"dims"`
	}
	// A damaged list reads as no attempts, as in eventToRow.
	_ = json.Unmarshal(raw, &attempts)
	out := make([]Attempt, len(attempts))
	for i, a := range attempts {
		out[i] = Attempt{Status: a.Status, HTTPStatus: a.HTTPStatus, FailureClass: a.FailureClass, FailureStage: a.FailureStage, EndedBy: a.EndedBy, FirstByteMS: a.FirstByteMS, Dims: a.Dims}
	}
	return out
}

// Rows returns the complete rows in the order of refs. A row that was removed
// since EachOutline is left out.
func (l *Ledger) Rows(ctx context.Context, refs []RowRef) ([]Row, error) {
	out := make([]Row, 0, len(refs))
	const batch = 500 // SQL parameters in one statement
	for len(refs) > 0 {
		part := refs[:min(batch, len(refs))]
		refs = refs[len(part):]
		found := map[string]Row{}
		if st := l.attachedStore(); st != nil {
			ids := make([]string, 0, len(part))
			for _, ref := range part {
				if ref.row == nil {
					ids = append(ids, ref.id)
				}
			}
			if len(ids) > 0 {
				events, err := queryEventsFromStore(ctx, st, UsageFilter{EventIDs: ids}, true)
				if err != nil {
					return nil, err
				}
				for _, ev := range events {
					found[ev.ID] = eventToRow(ev)
				}
			}
		}
		for _, ref := range part {
			if ref.row != nil {
				out = append(out, *ref.row)
			} else if r, ok := found[ref.id]; ok {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// readStore runs a query on the read connection, or in a transaction when the
// store has none.
func readStore(ctx context.Context, st LedgerStore, query string, args []any, scan func(*sql.Rows) error) error {
	run := func(q interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	}) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		return scan(rows)
	}
	if rs, ok := st.(interface{ ReadDB() *sql.DB }); ok && rs.ReadDB() != nil {
		return run(rs.ReadDB())
	}
	return st.WithTx(ctx, func(tx *sql.Tx) error { return run(tx) })
}
