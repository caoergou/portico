package access

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
)

const receiptKind = "subscription_operation"

// A receipt identifies a committed decision, even when a later operation
// changed the account. It is not an authority to use the subscription.
type SubscriptionReceipt struct {
	Status   string `json:"status"`
	Revision int64  `json:"revision"`
}

func ValidOperationID(id string) bool {
	if len(id) != 32 {
		return false
	}
	raw, err := hex.DecodeString(id)
	return err == nil && hex.EncodeToString(raw) == id
}

func ReadSubscriptionReceipt(ctx context.Context, repo ConfigRepository, id, operation string) (SubscriptionReceipt, error) {
	result := SubscriptionReceipt{Status: "unconfirmed"}
	if repo == nil || !ValidOperationID(operation) {
		return result, ErrStoreUnreadable
	}
	rev, err := repo.ReadSetting(ctx, receiptKind, id+"/"+operation, &result)
	if err != nil || rev != 0 && (rev != 1 || result.Revision <= 0 || result.Status != SubscriptionApproved && result.Status != SubscriptionRevoked) {
		return SubscriptionReceipt{}, ErrStoreUnreadable
	}
	return result, nil
}

// Use the decision transaction and the existing connection audit event.
// A stale decision rolls back its receipt, and duplicate IDs roll back
// everything, including any tentative spending boundaries.
func (s *SQLiteStore) insertSubscriptionReceipt(ctx context.Context, tx *sql.Tx, id string, next SubscriptionConsent) error {
	if next.OperationID == "" {
		return nil
	}
	if !ValidOperationID(next.OperationID) {
		return ErrQuotaSettingsConflict
	}
	data, err := json.Marshal(SubscriptionReceipt{Status: next.State, Revision: next.Revision + 1})
	if err != nil {
		return err
	}
	r, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO quota_settings(kind,target,revision,value) VALUES(?,?,1,?) ON CONFLICT(kind,target) DO NOTHING`), receiptKind, id+"/"+next.OperationID, string(data))
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return ErrQuotaSettingsConflict
	}
	return nil
}
