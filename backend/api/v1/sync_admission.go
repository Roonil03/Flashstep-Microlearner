package v1

import (
	"backend/internal/httperror"
	"backend/internal/repositories"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	maxSyncUploads        = 2
	syncConnectionTimeout = 250 * time.Millisecond
	syncUploadTimeout     = 15 * time.Second
)

var errSyncBusy = errors.New("sync upload is busy")

// Only active accounts are retained. Admission happens before reading the body
// or checking out a connection, and applies wherever SyncUpload is registered.
type syncUploadAdmission struct {
	mu     sync.Mutex
	active map[uuid.UUID]struct{}
}

var syncUploads = syncUploadAdmission{active: make(map[uuid.UUID]struct{})}

func (a *syncUploadAdmission) acquire(user uuid.UUID) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.active[user]; exists || len(a.active) >= maxSyncUploads {
		return false
	}
	a.active[user] = struct{}{}
	return true
}

func (a *syncUploadAdmission) release(user uuid.UUID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.active, user)
}

func lockSyncUpload(ctx context.Context, tx *sql.Tx, user uuid.UUID) error {
	// Cover row, unique-index, and foreign-key locks as well as advisory claims.
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '250ms'; SET LOCAL statement_timeout = '10s'`); err != nil {
		return err
	}
	var locked bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))`, user.String()).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return errSyncBusy
	}
	// Shared across server processes. At most two uploads hold claims at once;
	// the 1,000-record limit bounds each upload to at most 2,000 exact claims.
	for slot := 0; slot < maxSyncUploads; slot++ {
		if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(130003,$1)`, slot).Scan(&locked); err != nil {
			return err
		}
		if locked {
			return nil
		}
	}
	return errSyncBusy
}

func syncUploadUnavailable(c *gin.Context) {
	c.Header("Retry-After", "1")
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Sync is busy. Please retry shortly."})
}

func respondSyncUploadError(c *gin.Context, ctx context.Context, err error) {
	var postgres *pq.Error
	if errors.Is(err, errSyncBusy) || errors.Is(err, repositories.ErrContentBusy) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		(errors.As(err, &postgres) && (postgres.Code == "55P03" || postgres.Code == "57014" || postgres.Code == "40P01")) {
		syncUploadUnavailable(c)
		return
	}
	if errors.Is(err, errContentBudget) {
		contentFailure(c, err)
		return
	}
	if syncErrorStatus(err) == http.StatusBadRequest {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	httperror.Internal(c, err)
}
