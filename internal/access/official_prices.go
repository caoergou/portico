package access

import (
	"context"
	"database/sql"
)

// SettledPrice is the decision for one route that an earlier version saved. The
// names are those that the decision was made for; List is empty without a link.
type SettledPrice struct {
	DeploymentID             string
	List, Model              string
	UpstreamModel, BaseModel string
}

// SettleOfficialPrices records decisions for routes that have none. A route that
// another replica settled first, or whose names changed since, is left alone, so
// replicas that start together write each decision once. audit returns the
// records for the routes that got a link here. The count is of the rows written.
func (s *SQLiteStore) SettleOfficialPrices(ctx context.Context, prices []SettledPrice, audit func(linked map[string]bool) []AuditEvent) (written int, err error) {
	if len(prices) == 0 {
		return 0, nil
	}
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		written = 0
		linked := map[string]bool{}
		for _, p := range prices {
			res, err := tx.ExecContext(ctx, s.rebind(`
				INSERT INTO deployment_official_prices (deployment_id, list, model, upstream_model, base_model)
				SELECT d.id, CAST(? AS TEXT), CAST(? AS TEXT), d.upstream_model, COALESCE(bm.base_model, '')
				FROM deployments d LEFT JOIN deployment_base_models bm ON bm.deployment_id = d.id
				WHERE d.id = ? AND d.upstream_model = ? AND COALESCE(bm.base_model, '') = ?
				ON CONFLICT(deployment_id) DO UPDATE SET list = excluded.list, model = excluded.model,
					upstream_model = excluded.upstream_model, base_model = excluded.base_model
				WHERE deployment_official_prices.upstream_model <> excluded.upstream_model
					OR deployment_official_prices.base_model <> excluded.base_model
			`), p.List, p.Model, p.DeploymentID, p.UpstreamModel, p.BaseModel)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			written++
			if p.List != "" {
				linked[p.DeploymentID] = true
			}
		}
		if written == 0 {
			return nil
		}
		if len(linked) > 0 {
			for _, ev := range audit(linked) {
				if _, err := s.InsertAuditEventTx(ctx, tx, ev); err != nil {
					return err
				}
			}
		}
		return bumpConfigWatermarkTx(ctx, tx)
	})
	return written, err
}
