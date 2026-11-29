package v1

import (
	"backend/internal/db"
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

func TestBudgetAllowsLegacyReduction(t *testing.T) {
	for _, tc := range []struct {
		before, after contentUsage
		want          bool
	}{
		{contentUsage{}, contentUsage{200, 10000, 32 << 20}, true},
		{contentUsage{}, contentUsage{201, 0, 0}, false},
		{contentUsage{201, 10001, 33 << 20}, contentUsage{201, 10000, 32 << 20}, true},
		{contentUsage{201, 10001, 33 << 20}, contentUsage{202, 10000, 32 << 20}, false},
		{contentUsage{1, 10000, 0}, contentUsage{1, 10001, 0}, false},
		{contentUsage{1, 1, 32 << 20}, contentUsage{1, 1, (32 << 20) + 1}, false},
	} {
		if got := budgetAllows(tc.before, tc.after); got != tc.want {
			t.Fatalf("budgetAllows(%v,%v)=%v", tc.before, tc.after, got)
		}
	}
}
func TestPublicCursorPrecision(t *testing.T) {
	p := publicCursor{time.Date(2026, 1, 1, 1, 1, 1, 123456000, time.UTC), uuid.New()}
	got, err := decodePublicCursor(encodePublicCursor(p))
	if err != nil || got != p {
		t.Fatalf("cursor round trip: %v %v", got, err)
	}
	for _, raw := range []string{"bad", strings.Repeat("a", 257), "e30"} {
		if _, err := decodePublicCursor(raw); err == nil {
			t.Fatal("accepted invalid cursor")
		}
	}
}
func TestSyncFieldBudgets(t *testing.T) {
	for _, tc := range []struct {
		entity, field string
		size          int
	}{{"deck", "description", maxDescriptionBytes}, {"card", "front", maxCardTextBytes}, {"card", "back", maxCardTextBytes}} {
		raw := map[string]any{tc.field: strings.Repeat("a", tc.size)}
		if err := validateSyncRecord(raw, tc.entity); err != nil {
			t.Fatal(err)
		}
		raw[tc.field] = strings.Repeat("a", tc.size+1)
		if err := validateSyncRecord(raw, tc.entity); err == nil {
			t.Fatal("accepted oversized field")
		}
		raw["is_deleted"] = true
		if err := validateSyncRecord(raw, tc.entity); err != nil {
			t.Fatal("legacy deletion rejected", err)
		}
	}
}

func contentTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("CONTENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("CONTENT_TEST_DATABASE_URL is not set")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "content_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("postgres", dsn+" search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); admin.Exec("DROP SCHEMA " + schema + " CASCADE"); admin.Close() })
	_, err = conn.Exec(`CREATE TABLE users(id uuid PRIMARY KEY,username varchar(50),is_deleted bool NOT NULL DEFAULT false);
 CREATE TABLE decks(id uuid PRIMARY KEY,user_id uuid NOT NULL,title varchar(255) NOT NULL,description text,is_public bool NOT NULL DEFAULT false,created_at timestamptz NOT NULL DEFAULT now(),updated_at timestamptz NOT NULL DEFAULT now(),version int NOT NULL DEFAULT 1,is_deleted bool NOT NULL DEFAULT false);
 CREATE TABLE cards(id uuid PRIMARY KEY,deck_id uuid NOT NULL,front text NOT NULL,back text NOT NULL,state text NOT NULL DEFAULT 'new',interval float8 NOT NULL DEFAULT 0,ease_factor float8 NOT NULL DEFAULT 2.5,repetition_count int NOT NULL DEFAULT 0,due_timestamp timestamptz,last_reviewed_at timestamptz,created_at timestamptz NOT NULL DEFAULT now(),updated_at timestamptz NOT NULL DEFAULT now(),version int NOT NULL DEFAULT 1,is_deleted bool NOT NULL DEFAULT false);
 CREATE TABLE review_logs(id uuid PRIMARY KEY,user_id uuid,card_id uuid,rating text,previous_interval float8,new_interval float8,reviewed_at timestamptz,device_id uuid,created_at timestamptz);`)
	if err != nil {
		t.Fatal(err)
	}
	old := db.DB
	db.DB = conn
	t.Cleanup(func() { db.DB = old })
	return conn
}
func contentCall(user uuid.UUID, method, path, body string, handler gin.HandlerFunc, params ...gin.Param) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("user_id", user.String())
	c.Params = params
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	handler(c)
	return w
}
func contentSeedDecks(t *testing.T, conn *sql.DB, user uuid.UUID, n int) {
	t.Helper()
	_, err := conn.Exec(`INSERT INTO decks(id,user_id,title,is_deleted) SELECT md5($1::text||g::text)::uuid,$1::uuid,'retained',true FROM generate_series(1,$2) g`, user, n)
	if err != nil {
		t.Fatal(err)
	}
}
func contentSeedUser(t *testing.T, conn *sql.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := conn.Exec("INSERT INTO users VALUES($1,$2,false)", id, id.String()); err != nil {
		t.Fatal(err)
	}
	return id
}
func contentSeedDeck(t *testing.T, conn *sql.DB, user uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := conn.Exec("INSERT INTO decks(id,user_id,title,is_public) VALUES($1,$2,'topic',true)", id, user); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestContentQuotaAtomicAcrossCreateAndCopy(t *testing.T) {
	conn := contentTestDB(t)
	user := contentSeedUser(t, conn)
	owner := contentSeedUser(t, conn)
	source := contentSeedDeck(t, conn, owner)
	contentSeedDecks(t, conn, user, 199)
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		statuses <- contentCall(user, "POST", "/decks", `{"title":"new"}`, CreateDeck).Code
	}()
	go func() {
		defer wg.Done()
		statuses <- contentCall(user, "POST", "/download", "", DownloadPublicDeck, gin.Param{Key: "id", Value: source.String()}).Code
	}()
	wg.Wait()
	close(statuses)
	success, rejected := 0, 0
	for code := range statuses {
		switch code {
		case 201:
			success++
		case 409:
			rejected++
		default:
			t.Errorf("unexpected status %d", code)
		}
	}
	if success != 1 || rejected != 1 {
		t.Fatalf("success=%d rejected=%d", success, rejected)
	}
	var n int
	if err := conn.QueryRow("SELECT count(*) FROM decks WHERE user_id=$1", user).Scan(&n); err != nil || n != 200 {
		t.Fatalf("retained decks %d: %v", n, err)
	}
}
func TestSyncQuotaRollsBackWholeBatch(t *testing.T) {
	conn := contentTestDB(t)
	for _, version := range []int{0, 1} {
		user := contentSeedUser(t, conn)
		contentSeedDecks(t, conn, user, 199)
		payload := map[string]any{"reconciliation_version": version, "decks": []any{map[string]any{"id": uuid.NewString(), "title": "one", "allow_create": true}, map[string]any{"id": uuid.NewString(), "title": "two", "allow_create": true}}}
		b, _ := json.Marshal(payload)
		w := contentCall(user, "POST", "/sync/upload", string(b), SyncUpload)
		if w.Code != 409 {
			t.Fatalf("version %d: %d %s", version, w.Code, w.Body.String())
		}
		var n int
		conn.QueryRow("SELECT count(*) FROM decks WHERE user_id=$1", user).Scan(&n)
		if n != 199 {
			t.Fatalf("partial batch persisted: %d", n)
		}
	}
}
func TestRetainedCardsAndBytes(t *testing.T) {
	conn := contentTestDB(t)
	user := contentSeedUser(t, conn)
	deck := contentSeedDeck(t, conn, user)
	_, err := conn.Exec(`INSERT INTO cards(id,deck_id,front,back,is_deleted) SELECT md5(g::text)::uuid,$1,'a','b',true FROM generate_series(1,10000) g`, deck)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"deck_id": deck, "front": "a", "back": "b"})
	w := contentCall(user, "POST", "/cards", string(b), CreateCard)
	if w.Code != 409 {
		t.Fatalf("card quota %d %s", w.Code, w.Body.String())
	}
	for _, version := range []int{0, 1} {
		payload, _ := json.Marshal(map[string]any{"reconciliation_version": version, "cards": []any{map[string]any{"id": uuid.NewString(), "deck_id": deck.String(), "front": "a", "back": "b", "allow_create": true}}})
		response := contentCall(user, "POST", "/sync/upload", string(payload), SyncUpload)
		if response.Code != 409 {
			t.Fatalf("sync retained card quota %d: %d %s", version, response.Code, response.Body.String())
		}
	}
	other := contentSeedUser(t, conn)
	oldDeck := contentSeedDeck(t, conn, other)
	conn.Exec("UPDATE decks SET description=repeat('a',$1) WHERE id=$2", maxContentBytes, oldDeck)
	w = contentCall(other, "POST", "/decks", `{"title":"new"}`, CreateDeck)
	if w.Code != 409 {
		t.Fatalf("byte quota %d %s", w.Code, w.Body.String())
	}
	w = contentCall(other, "PUT", "/decks", `{"title":"smaller","description":"reduced","version":1}`, UpdateDeck, gin.Param{Key: "id", Value: oldDeck.String()})
	if w.Code != 200 {
		t.Fatalf("legacy reduction %d %s", w.Code, w.Body.String())
	}
}
func TestPublicPagesAndLegacyReadBounds(t *testing.T) {
	conn := contentTestDB(t)
	user := contentSeedUser(t, conn)
	owner := contentSeedUser(t, conn)
	for i := 0; i < 27; i++ {
		contentSeedDeck(t, conn, owner)
	}
	contentSeedDeck(t, conn, user)
	if _, err := conn.Exec("UPDATE decks SET updated_at=$1 WHERE user_id=$2", time.Date(2026, 1, 1, 0, 0, 0, 123456000, time.UTC), owner); err != nil {
		t.Fatal(err)
	}
	var seen = map[string]bool{}
	cursor := ""
	for page := 0; page < 2; page++ {
		path := "/decks/public?paged=true"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		w := contentCall(user, "GET", path, "", GetPublicDecks)
		if w.Code != 200 {
			t.Fatalf("browse: %d %s", w.Code, w.Body.String())
		}
		var out struct {
			Decks []struct{ ID string }
			Next  *string `json:"next_cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, d := range out.Decks {
			if seen[d.ID] {
				t.Fatal("duplicate page row")
			}
			seen[d.ID] = true
		}
		if out.Next != nil {
			cursor = *out.Next
		} else {
			cursor = ""
		}
	}
	if len(seen) != 27 || cursor != "" {
		t.Fatalf("pages returned %d rows", len(seen))
	}
	w := contentCall(user, "GET", "/decks/public?limit=51", "", GetPublicDecks)
	if w.Code != 400 {
		t.Fatal("invalid limit accepted")
	}
	w = contentCall(user, "GET", "/decks/public", "", GetPublicDecks)
	var legacy []any
	json.Unmarshal(w.Body.Bytes(), &legacy)
	if len(legacy) != 25 {
		t.Fatalf("legacy page size %d", len(legacy))
	}
	deck := contentSeedDeck(t, conn, user)
	_, err := conn.Exec(`INSERT INTO cards(id,deck_id,front,back,is_deleted) SELECT md5(g::text)::uuid,$1,'a','b',true FROM generate_series(1,1001) g`, deck)
	if err != nil {
		t.Fatal(err)
	}
	w = contentCall(user, "GET", "/sync/download", "", SyncDownload)
	if w.Code != 413 {
		t.Fatalf("legacy bound: %d %s", w.Code, w.Body.String())
	}
	b, _ := json.Marshal(map[string]any{"deck_ids": []string{deck.String()}, "limit": 500})
	w = contentCall(user, "POST", "/sync/fetch", string(b), SyncFetch)
	if w.Code != 200 {
		t.Fatalf("fetch %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Cards []any
		Next  *string `json:"next_cursor"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Cards) != 100 || out.Next == nil {
		t.Fatalf("fetch bound %d %v", len(out.Cards), out.Next)
	}
	conn.Exec("UPDATE decks SET description=repeat('a',100000) WHERE id=$1", deck)
	w = contentCall(owner, "POST", "/download", "", DownloadPublicDeck, gin.Param{Key: "id", Value: deck.String()})
	if w.Code != 409 {
		t.Fatalf("copy field bound %d %s", w.Code, w.Body.String())
	}
	tx, _ := conn.BeginTx(context.Background(), nil)
	defer tx.Rollback()
	decks, err := readSyncDecks(context.Background(), tx, "WHERE d.id=$1", deck)
	if err != nil || len(decks) != 1 || *decks[0]["description"].(*string) != strings.Repeat("a", 100000) {
		t.Fatalf("legacy description was not preserved: %v", err)
	}
}

func TestPagedSyncPreservesLegacyFieldsWithinReadBudget(t *testing.T) {
	conn := contentTestDB(t)
	user := contentSeedUser(t, conn)
	deck := contentSeedDeck(t, conn, user)
	description := strings.Repeat("legacy description\n", 1000)
	front := strings.Repeat("f界", 1<<18)
	back := strings.Repeat("b\n", 1<<19)
	if _, err := conn.Exec("UPDATE decks SET description=$1 WHERE id=$2", description, deck); err != nil {
		t.Fatal(err)
	}
	ids := []string{
		"00000000-0000-0000-0000-000000000001",
		"00000000-0000-0000-0000-000000000002",
		"00000000-0000-0000-0000-000000000003",
	}
	for i, id := range ids {
		if _, err := conn.Exec("INSERT INTO cards(id,deck_id,front,back,is_deleted,version) VALUES($1,$2,$3,$4,$5,7)", id, deck, front, back, i == 1); err != nil {
			t.Fatal(err)
		}
	}
	w := contentCall(user, "GET", "/sync/manifest?limit=1", "", SyncManifest)
	if w.Code != 200 {
		t.Fatalf("manifest: %d %s", w.Code, w.Body.String())
	}
	var manifest struct{ Decks []struct{ ID string } }
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil || len(manifest.Decks) != 1 || manifest.Decks[0].ID != deck.String() {
		t.Fatalf("legacy deck missing from manifest: %v", err)
	}
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 2; page++ {
		payload, err := json.Marshal(map[string]any{"deck_ids": []string{deck.String()}, "limit": 500, "cursor": cursor})
		if err != nil {
			t.Fatal(err)
		}
		w = contentCall(user, "POST", "/sync/fetch", string(payload), SyncFetch)
		if w.Code != 200 {
			t.Fatalf("legacy fetch page %d: %d %s", page, w.Code, w.Body.String())
		}
		var out struct {
			Decks []struct{ Description string }
			Cards []struct {
				ID, Front, Back string
				Version         int
				Deleted         bool `json:"is_deleted"`
			}
			Next *string `json:"next_cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Decks) != 1 || out.Decks[0].Description != description {
			t.Fatal("legacy description did not round-trip")
		}
		wantCount := 2 - page
		if len(out.Cards) != wantCount {
			t.Fatalf("byte-bounded page %d returned %d cards, want %d", page, len(out.Cards), wantCount)
		}
		contentBytes := 0
		for _, card := range out.Cards {
			if seen[card.ID] || card.Front != front || card.Back != back || card.Version != 7 || card.Deleted != (card.ID == ids[1]) {
				t.Fatalf("legacy card did not round-trip: %s", card.ID)
			}
			seen[card.ID] = true
			contentBytes += len(card.Front) + len(card.Back)
		}
		if contentBytes > maxReadBytes {
			t.Fatal("content page exceeded read budget")
		}
		if page == 0 {
			if out.Next == nil || *out.Next != ids[1] {
				t.Fatal("byte-bound cursor did not retain the next card")
			}
			cursor = *out.Next
		} else if out.Next != nil {
			t.Fatal("final legacy page retained a cursor")
		}
	}
	if len(seen) != len(ids) {
		t.Fatal("legacy cards were skipped")
	}
	w = contentCall(user, "GET", "/sync/download", "", SyncDownload)
	if w.Code != 413 {
		t.Fatalf("unpaged legacy download escaped read budget: %d", w.Code)
	}
	// Reading legacy text does not grant permission to write it as new content.
	payload, err := json.Marshal(map[string]any{"decks": []any{map[string]any{"id": uuid.NewString(), "title": "new", "description": description, "allow_create": true}}})
	if err != nil {
		t.Fatal(err)
	}
	w = contentCall(user, "POST", "/sync/upload", string(payload), SyncUpload)
	if w.Code != 400 {
		t.Fatalf("oversized new description accepted: %d", w.Code)
	}
	if _, err := conn.Exec("UPDATE cards SET front=repeat('x',$1) WHERE id=$2", maxReadBytes+1, ids[2]); err != nil {
		t.Fatal(err)
	}
	payload, err = json.Marshal(map[string]any{"deck_ids": []string{deck.String()}, "cursor": ids[1]})
	if err != nil {
		t.Fatal(err)
	}
	w = contentCall(user, "POST", "/sync/fetch", string(payload), SyncFetch)
	if w.Code != 413 {
		t.Fatalf("single row escaped read budget: %d", w.Code)
	}
}
