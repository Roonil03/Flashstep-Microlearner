package v1

import (
	"backend/internal/db"
	"backend/internal/repositories"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func TestSyncUploadAdmission(t *testing.T) {
	a := syncUploadAdmission{active: make(map[uuid.UUID]struct{})}
	u1, u2, u3 := uuid.New(), uuid.New(), uuid.New()
	if !a.acquire(u1) || a.acquire(u1) || !a.acquire(u2) || a.acquire(u3) {
		t.Fatal("admission must bound both account and total concurrency")
	}
	a.release(u1)
	if !a.acquire(u3) || len(a.active) != maxSyncUploads {
		t.Fatal("released account must free admission capacity")
	}
	a.release(u2)
	a.release(u3)
	if len(a.active) != 0 {
		t.Fatal("idle accounts must not be retained")
	}
}

type unreadSyncBody struct{ t *testing.T }

func (b unreadSyncBody) Read([]byte) (int, error) {
	b.t.Error("rejected upload read its body")
	return 0, io.EOF
}
func (unreadSyncBody) Close() error { return nil }

func TestSyncUploadRejectsBeforeBodyAndDatabase(t *testing.T) {
	u := uuid.New()
	if !syncUploads.acquire(u) {
		t.Fatal("unexpected admission failure")
	}
	defer syncUploads.release(u)
	r := httptest.NewRequest(http.MethodPost, "/sync/upload", nil)
	r.Body = unreadSyncBody{t}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = r
	c.Set("user_id", u.String())
	SyncUpload(c)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("unexpected response: %d %s", w.Code, w.Body)
	}
}

func TestSyncUploadValidationReleasesAdmission(t *testing.T) {
	u := uuid.New()
	for i := 0; i < 2; i++ {
		if response := syncRequest(t, u, `{`); response.Code != http.StatusBadRequest {
			t.Fatalf("invalid payload did not release admission: %d", response.Code)
		}
	}
}

func TestSyncUploadRetryErrors(t *testing.T) {
	for _, err := range []error{errSyncBusy, repositories.ErrContentBusy, context.DeadlineExceeded,
		&pq.Error{Code: "55P03"}, &pq.Error{Code: "57014"}, &pq.Error{Code: "40P01"}} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		respondSyncUploadError(c, context.Background(), fmt.Errorf("wrapped: %w", err))
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
			t.Fatalf("%T: expected retry response, got %d", err, w.Code)
		}
	}
	// Context cancellation can race the transaction's automatic rollback.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	respondSyncUploadError(c, ctx, sql.ErrTxDone)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expired transaction must remain retryable: %d", w.Code)
	}
}

// TEST_DATABASE_URL must point at an isolated disposable PostgreSQL instance.
// Each test also uses a fresh schema, and removes it before closing the pool.
func syncTestDB(t *testing.T) *sql.DB {
	t.Helper()
	return syncTestDBMigrations(t, true)
}

func syncTestDBMigrations(t *testing.T, summaries bool) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "sync_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema)); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	pool, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(10)
	t.Cleanup(func() {
		pool.Close()
		admin.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE")
		admin.Close()
	})
	files := []string{"01_init.sql"}
	if summaries {
		files = append(files, "02_review_summaries.sql", "03_review_cache_revisions.sql")
	}
	for _, file := range files {
		migration, err := os.ReadFile("../../migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	return pool
}

func syncTestTx(t *testing.T, pool *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := pool.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	return tx
}

func assertSyncFast(t *testing.T, start time.Time, err error, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("expected %v, got %v", want, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("lock acquisition waited %s", elapsed)
	}
}

func TestSyncDatabaseAccountAndSlots(t *testing.T) {
	pool := syncTestDB(t)
	u := uuid.New()
	owner := syncTestTx(t, pool)
	if _, err := owner.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, u.String()); err != nil {
		t.Fatal(err)
	}
	tx := syncTestTx(t, pool)
	start := time.Now()
	assertSyncFast(t, start, lockSyncUpload(context.Background(), tx, u), errSyncBusy)
	tx.Rollback()
	owner.Rollback()

	first, second, third := syncTestTx(t, pool), syncTestTx(t, pool), syncTestTx(t, pool)
	for _, slot := range []*sql.Tx{first, second} {
		if err := lockSyncUpload(context.Background(), slot, uuid.New()); err != nil {
			t.Fatal(err)
		}
	}
	start = time.Now()
	assertSyncFast(t, start, lockSyncUpload(context.Background(), third, uuid.New()), errSyncBusy)
	third.Rollback()
	first.Rollback()
	retry := syncTestTx(t, pool)
	if err := lockSyncUpload(context.Background(), retry, uuid.New()); err != nil {
		t.Fatalf("slot not recovered: %v", err)
	}
	var one int
	if err := pool.QueryRow("SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("pool headroom unavailable: %v", err)
	}
}

func TestSyncContentClaimsAreExactAndFailFast(t *testing.T) {
	pool := syncTestDB(t)
	owner := syncTestTx(t, pool)
	claim := "deck:" + uuid.NewString()
	// Deliberately select an unrelated ID that formerly shared the same stripe.
	var unrelated string
	if err := pool.QueryRow(`SELECT 'deck:'||n FROM generate_series(1,10000) n
	 WHERE (hashtextextended('deck:'||n,1)%64+64)%64=(hashtextextended($1,1)%64+64)%64 LIMIT 1`, claim).Scan(&unrelated); err != nil {
		t.Fatal(err)
	}
	if err := repositories.LockContentIDs(context.Background(), owner, []string{claim}); err != nil {
		t.Fatal(err)
	}
	other := syncTestTx(t, pool)
	if err := repositories.TryLockContentIDs(context.Background(), other, []string{unrelated}); err != nil {
		t.Fatalf("unrelated claim blocked: %v", err)
	}
	contender := syncTestTx(t, pool)
	start := time.Now()
	assertSyncFast(t, start, repositories.TryLockContentIDs(context.Background(), contender, []string{claim}), repositories.ErrContentBusy)
	contender.Rollback()
	owner.Rollback()
	retry := syncTestTx(t, pool)
	if err := repositories.TryLockContentIDs(context.Background(), retry, []string{claim}); err != nil {
		t.Fatal(err)
	}
}

func syncRequest(t *testing.T, user uuid.UUID, payload string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/sync/upload", strings.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user_id", user.String())
	SyncUpload(c)
	return w
}

func TestSyncUploadContentionAndRetry(t *testing.T) {
	pool := syncTestDB(t)
	previous := db.DB
	db.DB = pool
	t.Cleanup(func() { db.DB = previous })
	u, deck := uuid.New(), uuid.New()
	if _, err := pool.Exec(`INSERT INTO users(id,username,email,password_hash) VALUES($1,'test','test@example.invalid','unused');
	`, u); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"decks":[{"id":%q,"title":"test"}]}`, deck)
	owner := syncTestTx(t, pool)
	if _, err := owner.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, u.String()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	w := syncRequest(t, u, payload)
	if w.Code != http.StatusServiceUnavailable || time.Since(start) > time.Second {
		t.Fatalf("account lock response: %d %s", w.Code, w.Body)
	}
	// Concurrent requests to a busy account cannot queue connection waiters.
	waitCount := pool.Stats().WaitCount
	var requests sync.WaitGroup
	for i := 0; i < 32; i++ {
		requests.Add(1)
		go func() {
			defer requests.Done()
			if response := syncRequest(t, u, payload); response.Code != http.StatusServiceUnavailable {
				t.Errorf("concurrent busy response: %d", response.Code)
			}
		}()
	}
	requests.Wait()
	if pool.Stats().WaitCount != waitCount {
		t.Fatal("busy uploads queued for pool connections")
	}
	owner.Rollback()
	if w = syncRequest(t, u, payload); w.Code != http.StatusOK {
		t.Fatalf("retry failed: %d %s", w.Code, w.Body)
	}

	rowOwner := syncTestTx(t, pool)
	if _, err := rowOwner.Exec(`SELECT id FROM decks WHERE id=$1 FOR UPDATE`, deck); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	w = syncRequest(t, u, payload)
	if w.Code != http.StatusServiceUnavailable || time.Since(start) > 2*time.Second {
		t.Fatalf("row lock response: %d %s", w.Code, w.Body)
	}
	rowOwner.Rollback()
	if w = syncRequest(t, u, payload); w.Code != http.StatusOK {
		t.Fatalf("row retry failed: %d %s", w.Code, w.Body)
	}

	// Pool saturation is bounded separately from the lifetime of an admitted tx.
	pool.SetMaxOpenConns(1)
	busy := syncTestTx(t, pool)
	start = time.Now()
	w = syncRequest(t, u, `{}`)
	if w.Code != http.StatusServiceUnavailable || time.Since(start) > 2*time.Second {
		t.Fatalf("pool admission response: %d %s", w.Code, w.Body)
	}
	busy.Rollback()
	if w = syncRequest(t, u, `{}`); w.Code != http.StatusOK {
		t.Fatalf("pool retry failed: %d %s", w.Code, w.Body)
	}
}
