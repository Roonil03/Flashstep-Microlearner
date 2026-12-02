package v1

import (
	"backend/internal/httperror"
	"context"
	"database/sql"
	"errors"
	"github.com/gin-gonic/gin"
	"net/http"
)

const (
	maxRetainedDecks    = 200
	maxRetainedCards    = 10000
	maxContentBytes     = 32 << 20
	maxDescriptionBytes = 4096
	maxCardTextBytes    = 16384
	maxReadBytes        = 4 << 20
	maxLegacyRecords    = 1000
)

var errContentBudget = errors.New("account content limit reached; remove retained content or reduce text size")
var errReadBudget = errors.New("response exceeds the content limit; use paginated sync manifest and fetch")

type contentUsage struct{ decks, cards, bytes int64 }

// Existing fields may predate the limits. Allow metadata/review changes and
// reductions, but never grow an oversized field or transfer its allowance to
// another field. Callers read the owned row under their transaction lock.
func fieldBytesAllow(previous, next, limit int) bool {
	return next <= limit || next <= previous
}

// Include tombstones so delete/recreate cannot evade retained storage limits.
// Callers hold the shared account advisory transaction lock across both reads.
func readContentUsage(ctx context.Context, tx *sql.Tx, user any) (contentUsage, error) {
	var u contentUsage
	err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM decks WHERE user_id=$1),
 (SELECT count(*) FROM cards c JOIN decks d ON d.id=c.deck_id WHERE d.user_id=$1),
 (SELECT COALESCE(sum(octet_length(title)+octet_length(COALESCE(description,''))),0) FROM decks WHERE user_id=$1)+
 (SELECT COALESCE(sum(octet_length(front)+octet_length(back)),0) FROM cards c JOIN decks d ON d.id=c.deck_id WHERE d.user_id=$1)`, user).Scan(&u.decks, &u.cards, &u.bytes)
	return u, err
}
func budgetAllows(before, after contentUsage) bool {
	return (after.decks <= maxRetainedDecks || after.decks <= before.decks) &&
		(after.cards <= maxRetainedCards || after.cards <= before.cards) &&
		(after.bytes <= maxContentBytes || after.bytes <= before.bytes)
}
func checkContentUsage(ctx context.Context, tx *sql.Tx, user any, before contentUsage) error {
	after, err := readContentUsage(ctx, tx, user)
	if err != nil {
		return err
	}
	if !budgetAllows(before, after) {
		return errContentBudget
	}
	return nil
}
func contentFailure(c *gin.Context, err error) {
	if errors.Is(err, errContentBudget) {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "content_limit"})
		return
	}
	if errors.Is(err, errReadBudget) {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": err.Error(), "code": "paginated_sync_required"})
		return
	}
	httperror.Internal(c, err)
}
