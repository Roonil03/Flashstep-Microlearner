package v1

import (
	"backend/internal/db"
	"backend/internal/repositories"
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

func ledgerExec(t *testing.T, pool *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func ledgerUpgrade(t *testing.T, pool *sql.DB) {
	t.Helper()
	script, err := os.ReadFile("../../migrations/02_review_summaries.sql")
	if err != nil {
		t.Fatal(err)
	}
	ledgerExec(t, pool, string(script))
}

func ledgerFixture(t *testing.T, pool *sql.DB) (uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	user, deck, card := uuid.New(), uuid.New(), uuid.New()
	ledgerExec(t, pool, `INSERT INTO users(id,username,email,password_hash) VALUES($1::uuid,$1::uuid::text,$1::uuid::text,'unused')`, user)
	ledgerExec(t, pool, `INSERT INTO decks(id,user_id,title) VALUES($1,$2,'test')`, deck, user)
	ledgerExec(t, pool, `INSERT INTO cards(id,deck_id,front,back) VALUES($1,$2,'front','back')`, card, deck)
	return user, deck, card
}

func ledgerScalar(t *testing.T, pool *sql.DB, query string, want int, args ...any) {
	t.Helper()
	var got int
	if err := pool.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("expected %d, got %d: %s", want, got, query)
	}
}

// Compare all persisted incremental values to an independent raw-history
// calculation, including NULL averages, ordering ties, and distinct cards.
func ledgerCheckSummaries(t *testing.T, pool *sql.DB) {
	t.Helper()
	ledgerScalar(t, pool, `WITH expected AS (
 SELECT user_id,card_id,count(*) AS total_reviews,count(*) FILTER(WHERE rating<>'again') AS correct_reviews,
 count(*) FILTER(WHERE rating='again') AS again_count,count(*) FILTER(WHERE rating='hard') AS hard_count,
 count(*) FILTER(WHERE rating='good') AS good_count,count(*) FILTER(WHERE rating='easy') AS easy_count
 FROM review_logs GROUP BY user_id,card_id)
 SELECT count(*) FROM expected e FULL JOIN review_card_totals t USING(user_id,card_id)
 WHERE e IS NULL OR t IS NULL OR (e.total_reviews,e.correct_reviews,e.again_count,e.hard_count,e.good_count,e.easy_count)
 IS DISTINCT FROM (t.total_reviews,t.correct_reviews,t.again_count,t.hard_count,t.good_count,t.easy_count)`, 0)
	ledgerScalar(t, pool, `WITH expected AS (
 SELECT DISTINCT ON(user_id,card_id) user_id,card_id,id,rating,reviewed_at,created_at FROM review_logs
 ORDER BY user_id,card_id,reviewed_at DESC,created_at DESC,id DESC)
 SELECT count(*) FROM expected e JOIN review_card_totals t USING(user_id,card_id)
 WHERE (e.id,e.rating,e.reviewed_at,e.created_at) IS DISTINCT FROM (t.last_id,t.last_rating,t.last_reviewed_at,t.last_created_at)`, 0)
	ledgerScalar(t, pool, `WITH expected AS (
 SELECT user_id,card_id,(reviewed_at AT TIME ZONE 'UTC')::date AS day,count(*) AS reviews_count
 FROM review_logs GROUP BY user_id,card_id,(reviewed_at AT TIME ZONE 'UTC')::date)
 SELECT count(*) FROM expected e FULL JOIN review_card_days t USING(user_id,card_id,day)
 WHERE e IS NULL OR t IS NULL OR e.reviews_count IS DISTINCT FROM t.reviews_count`, 0)
	ledgerScalar(t, pool, `WITH expected AS (
 SELECT user_id,(reviewed_at AT TIME ZONE 'UTC')::date AS day,count(*) AS reviews_count,
 count(*) FILTER(WHERE rating<>'again') AS correct_count,count(*) FILTER(WHERE rating='again') AS again_count,
 count(*) FILTER(WHERE rating='hard') AS hard_count,count(*) FILTER(WHERE rating='good') AS good_count,
 count(*) FILTER(WHERE rating='easy') AS easy_count,count(DISTINCT card_id) AS distinct_cards_reviewed,
 coalesce(sum(previous_interval),0) AS previous_sum,count(previous_interval) AS previous_count,
 coalesce(sum(new_interval),0) AS new_sum,count(new_interval) AS new_count FROM review_logs
 GROUP BY user_id,(reviewed_at AT TIME ZONE 'UTC')::date)
 SELECT count(*) FROM expected e FULL JOIN review_day_totals t USING(user_id,day)
 WHERE e IS NULL OR t IS NULL OR
 (e.reviews_count,e.correct_count,e.again_count,e.hard_count,e.good_count,e.easy_count,e.distinct_cards_reviewed,e.previous_count,e.new_count)
 IS DISTINCT FROM
 (t.reviews_count,t.correct_count,t.again_count,t.hard_count,t.good_count,t.easy_count,t.distinct_cards_reviewed,t.previous_count,t.new_count)
 OR abs(e.previous_sum-t.previous_sum)>0.00001 OR abs(e.new_sum-t.new_sum)>0.00001`, 0)
}

func TestLedgerLegacyUpgradeAndBoundedDerivedReads(t *testing.T) {
	pool := syncTestDBMigrations(t, false)
	user, deck, card := ledgerFixture(t, pool)
	if err := db.CheckSchema(context.Background(), pool); err == nil {
		t.Fatal("old schema was accepted without summaries")
	}
	ledgerExec(t, pool, `INSERT INTO review_logs(id,user_id,card_id,rating,previous_interval,new_interval,reviewed_at,created_at)
 SELECT md5(n::text)::uuid,$1,$2,(ARRAY['again','hard','good','easy'])[n%4+1],
 CASE WHEN n%5=0 THEN NULL ELSE n%7 END,n%9,
 CURRENT_TIMESTAMP-(n%3)*INTERVAL '1 day'-n*INTERVAL '1 microsecond',CURRENT_TIMESTAMP
 FROM generate_series(1,100000) n`, user, card)
	ledgerUpgrade(t, pool)
	if err := db.CheckSchema(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	ledgerCheckSummaries(t, pool)
	ledgerScalar(t, pool, `SELECT total_reviews FROM user_card_progress WHERE user_id=$1 AND card_id=$2`, 100000, user, card)
	ledgerScalar(t, pool, `SELECT total_reviews FROM user_progress WHERE user_id=$1 AND deck_id=$2`, 100000, user, deck)
	ledgerScalar(t, pool, `SELECT current_streak FROM user_progress WHERE user_id=$1 AND deck_id=$2`, 3, user, deck)
	ledgerScalar(t, pool, `SELECT sum(reviews_count) FROM analytics_daily_stats WHERE user_id=$1`, 100000, user)
	// Reapplying the explicit migration reconciles rather than double-counting.
	ledgerUpgrade(t, pool)
	ledgerCheckSummaries(t, pool)
	role := "ledger_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ledgerExec(t, pool, "CREATE ROLE "+pq.QuoteIdentifier(role))
	t.Cleanup(func() {
		pool.Exec("DROP OWNED BY " + pq.QuoteIdentifier(role))
		pool.Exec("DROP ROLE " + pq.QuoteIdentifier(role))
	})
	var schema string
	if err := pool.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	ledgerExec(t, pool, "GRANT USAGE ON SCHEMA "+pq.QuoteIdentifier(schema)+" TO "+pq.QuoteIdentifier(role))
	ledgerExec(t, pool, "GRANT ALL ON ALL TABLES IN SCHEMA "+pq.QuoteIdentifier(schema)+" TO "+pq.QuoteIdentifier(role))
	ledgerExec(t, pool, "REVOKE ALL ON review_logs FROM "+pq.QuoteIdentifier(role))
	tx := syncTestTx(t, pool)
	if _, err := tx.Exec("SET LOCAL ROLE " + pq.QuoteIdentifier(role)); err != nil {
		t.Fatal(err)
	}
	progress := repositories.NewProgressRepository()
	if err := progress.RecomputeUserCardProgress(context.Background(), tx, user.String(), card.String()); err != nil {
		t.Fatalf("card progress touched raw history: %v", err)
	}
	if err := progress.RecomputeDeckProgress(context.Background(), tx, user.String(), deck.String()); err != nil {
		t.Fatalf("deck progress touched raw history: %v", err)
	}
	if err := repositories.NewAnalyticsRepository(nil).RefreshUserAnalyticsTx(context.Background(), tx, user.String(), time.Now()); err != nil {
		t.Fatalf("analytics touched raw history: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ledgerScalar(t, pool, `SELECT reviews_count FROM analytics_rollups WHERE user_id=$1 AND window_days=90`, 100000, user)
	ledgerExec(t, pool, `ALTER TABLE review_logs DISABLE TRIGGER trg_review_summaries`)
	if err := db.CheckSchema(context.Background(), pool); err == nil {
		t.Fatal("disabled maintenance trigger was accepted")
	}
	ledgerExec(t, pool, `ALTER TABLE review_logs ENABLE TRIGGER trg_review_summaries`)
}

func TestLedgerUploadNewDuplicateAndMovedHistory(t *testing.T) {
	pool := syncTestDB(t)
	previous := db.DB
	db.DB = pool
	t.Cleanup(func() { db.DB = previous })
	user, deck, card := ledgerFixture(t, pool)
	// Legacy writers continue contributing through the database trigger.
	ledgerExec(t, pool, `INSERT INTO review_logs(id,user_id,card_id,rating,reviewed_at)
 SELECT md5(n::text)::uuid,$1,$2,'good',CURRENT_TIMESTAMP-(n%3)*INTERVAL '1 day'
 FROM generate_series(1,3000) n`, user, card)
	logs := fmt.Sprintf(`{"review_logs":[{"id":%q,"card_id":%q,"rating":"easy","reviewed_at":%q},{"id":%q,"card_id":%q,"rating":"hard","reviewed_at":%q}]}`,
		uuid.NewString(), card, time.Now().UTC().AddDate(0, 0, -4).Format(time.RFC3339Nano), uuid.NewString(), card, time.Now().UTC().AddDate(0, 0, -3).Format(time.RFC3339Nano))
	for i := 0; i < 2; i++ {
		if response := syncRequest(t, user, logs); response.Code != 200 {
			t.Fatalf("upload failed: %d %s", response.Code, response.Body)
		}
		ledgerCheckSummaries(t, pool)
		ledgerScalar(t, pool, `SELECT total_reviews FROM user_card_progress WHERE user_id=$1 AND card_id=$2`, 3002, user, card)
		ledgerScalar(t, pool, `SELECT current_streak FROM user_progress WHERE user_id=$1 AND deck_id=$2`, 5, user, deck)
	}
	otherDeck := uuid.New()
	ledgerExec(t, pool, `INSERT INTO decks(id,user_id,title) VALUES($1,$2,'moved')`, otherDeck, user)
	payload := fmt.Sprintf(`{"cards":[{"id":%q,"deck_id":%q,"front":"edited","back":"back","interval":5,"version":2,"updated_at":%q}]}`, card, otherDeck, time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano))
	if response := syncRequest(t, user, payload); response.Code != 200 {
		t.Fatalf("move failed: %d %s", response.Code, response.Body)
	}
	ledgerScalar(t, pool, `SELECT count(*) FROM user_progress WHERE user_id=$1 AND deck_id=$2`, 0, user, deck)
	ledgerScalar(t, pool, `SELECT total_reviews FROM user_progress WHERE user_id=$1 AND deck_id=$2`, 3002, user, otherDeck)
	ledgerScalar(t, pool, `SELECT current_streak FROM user_progress WHERE user_id=$1 AND deck_id=$2`, 5, user, otherDeck)
	ledgerScalar(t, pool, `SELECT current_interval FROM user_card_progress WHERE user_id=$1 AND card_id=$2`, 5, user, card)
	ledgerCheckSummaries(t, pool)
	// Updates, latest-row deletion, and card purges keep compact history exact.
	ledgerExec(t, pool, `UPDATE review_logs SET rating='again',previous_interval=NULL,new_interval=NULL,reviewed_at=CURRENT_TIMESTAMP WHERE id=md5('3')::uuid`)
	ledgerCheckSummaries(t, pool)
	ledgerExec(t, pool, `DELETE FROM review_logs WHERE id=(SELECT last_id FROM review_card_totals WHERE user_id=$1 AND card_id=$2)`, user, card)
	ledgerCheckSummaries(t, pool)
	ledgerExec(t, pool, `DELETE FROM cards WHERE id=$1`, card)
	ledgerCheckSummaries(t, pool)
	ledgerScalar(t, pool, `SELECT count(*) FROM review_day_totals WHERE user_id=$1`, 0, user)
}

func TestLedgerConcurrentLegacyWriters(t *testing.T) {
	pool := syncTestDB(t)
	user, _, card := ledgerFixture(t, pool)
	var writers sync.WaitGroup
	for i := 0; i < 20; i++ {
		writers.Add(1)
		go func(n int) {
			defer writers.Done()
			_, err := pool.Exec(`INSERT INTO review_logs(id,user_id,card_id,rating,reviewed_at) VALUES(md5($1)::uuid,$2,$3,'good',CURRENT_TIMESTAMP) ON CONFLICT(id) DO NOTHING`, fmt.Sprint(n), user, card)
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	writers.Wait()
	ledgerCheckSummaries(t, pool)
	ledgerScalar(t, pool, `SELECT total_reviews FROM review_card_totals WHERE user_id=$1 AND card_id=$2`, 20, user, card)
	ledgerScalar(t, pool, `SELECT distinct_cards_reviewed FROM review_day_totals WHERE user_id=$1`, 1, user)
}
