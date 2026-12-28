package access

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// AcceptObservation keeps one watermark per reader or verified allowance,
// separate from configuration, balances, and billing. An empty receipt marks
// two reports at the same instant that disagree. Only a newer observation can
// resolve it. Duplicates take the read path, including repeated dashboard GETs.
func AcceptObservation(ctx context.Context, repo ConfigRepository, key [32]byte, observed time.Time, digest [32]byte) (bool, error) {
	accepted, _, err := AcceptSeriesObservation(ctx, repo, key, observed, digest)
	return accepted, err
}

// AcceptSeriesObservation returns the hash of the last uncontested reading
// immediately before this one. This also fences a pace calculated on a
// different replica from an observation later found to be disputed.
func AcceptSeriesObservation(ctx context.Context, repo ConfigRepository, key [32]byte, observed time.Time, digest [32]byte) (bool, string, error) {
	s, ok := repo.(*SQLiteStore)
	if !ok || s == nil || s.closed.Load() || observed.IsZero() {
		return false, "", errors.New("observation store unavailable")
	}
	id, receipt := hex.EncodeToString(key[:]), hex.EncodeToString(digest[:])
	stamp := observationStamp(observed)
	read := s.rebind("SELECT observed_at, receipt_hash, previous_hash FROM subscription_observations WHERE source_hash=?")
	var at, hash, prior string
	err := s.readDB().QueryRowContext(ctx, read, id).Scan(&at, &hash, &prior)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}
	if at > stamp || at == stamp && (hash == "" || hash == receipt) {
		return at == stamp && hash == receipt, prior, nil
	}
	accepted := false
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		// Recheck after obtaining the writer lock, also across replicas.
		err := tx.QueryRowContext(ctx, read, id).Scan(&at, &hash, &prior)
		if errors.Is(err, sql.ErrNoRows) {
			accepted = true
			_, err = tx.ExecContext(ctx, s.rebind("INSERT INTO subscription_observations (source_hash,observed_at,receipt_hash,previous_hash) VALUES (?,?,?,'')"), id, stamp, receipt)
			return err
		}
		if err != nil || at > stamp {
			return err
		}
		if at == stamp {
			if hash == receipt {
				accepted = true
				return nil
			}
			if hash == "" {
				return nil
			}
			receipt = ""
		}
		prior = hash
		if receipt == "" {
			prior = ""
		}
		accepted = receipt != ""
		_, err = tx.ExecContext(ctx, s.rebind("UPDATE subscription_observations SET observed_at=?,receipt_hash=?,previous_hash=? WHERE source_hash=?"), stamp, receipt, prior, id)
		return err
	})
	return accepted && err == nil, prior, err
}

func observationStamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000000000Z") }

type Observation struct {
	Key    [32]byte
	At     time.Time
	Digest [32]byte
}

// CurrentObservations checks all candidates in a single statement snapshot
// on both databases. Sequential checks could combine balances that never
// existed together while a different replica updates the same allowances.
func CurrentObservations(ctx context.Context, repo ConfigRepository, checks []Observation) (map[[32]byte]bool, error) {
	current := map[[32]byte]bool{}
	if len(checks) == 0 {
		return current, nil
	}
	s, ok := repo.(*SQLiteStore)
	if !ok || s == nil || s.closed.Load() {
		return nil, errors.New("observation store unavailable")
	}
	args := make([]any, 0, len(checks))
	expected := map[string]Observation{}
	for _, o := range checks {
		id := hex.EncodeToString(o.Key[:])
		expected[id] = o
		args = append(args, id)
	}
	q := "SELECT source_hash,observed_at,receipt_hash FROM subscription_observations WHERE source_hash IN (?" + strings.Repeat(",?", len(args)-1) + ")"
	rows, err := s.readDB().QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, at, digest string
		if err := rows.Scan(&id, &at, &digest); err != nil {
			return nil, err
		}
		if o, ok := expected[id]; ok && at == observationStamp(o.At) && digest == hex.EncodeToString(o.Digest[:]) {
			current[o.Key] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return current, nil
}
