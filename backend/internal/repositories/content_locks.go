package repositories

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"
)

// LockContentIDs serializes competing content UUID claims.
// Take the account lock first, sorted content claims second, deck row locks last.
// Claim-specific keys keep unrelated content from sharing a lock.
func LockContentIDs(ctx context.Context, tx *sql.Tx, ids []string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(claim)
        FROM (SELECT DISTINCT hashtextextended(id,130001) AS claim
              FROM unnest($1::text[]) ids(id) ORDER BY claim) claims`, pq.Array(ids))
	return err
}

var ErrContentBusy = errors.New("content is busy")

// TryLockContentIDs never waits for another transaction's content claims.
// On failure the caller must roll back to release any claims already acquired.
func TryLockContentIDs(ctx context.Context, tx *sql.Tx, ids []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT pg_try_advisory_xact_lock(claim)
        FROM (SELECT DISTINCT hashtextextended(id,130001) AS claim
              FROM unnest($1::text[]) ids(id) ORDER BY claim) claims`, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var locked bool
		if err := rows.Scan(&locked); err != nil {
			return err
		}
		if !locked {
			return ErrContentBusy
		}
	}
	return rows.Err()
}
