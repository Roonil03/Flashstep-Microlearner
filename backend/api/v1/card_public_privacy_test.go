package v1

import (
	"backend/internal/db"
	"database/sql"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestCardVisibilityKeepsOwnerStudyStatePrivate(t *testing.T) {
	dsn := os.Getenv("CONTENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("CONTENT_TEST_DATABASE_URL is not set")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "privacy_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	conn, err := sql.Open("postgres", dsn+" search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	old := db.DB
	db.DB = conn
	defer func() { db.DB = old }()
	_, err = conn.Exec(`CREATE TABLE users(id uuid PRIMARY KEY,is_deleted bool DEFAULT false);
 CREATE TABLE decks(id uuid PRIMARY KEY,user_id uuid,is_public bool DEFAULT true,is_deleted bool DEFAULT false);
 CREATE TABLE cards(id uuid PRIMARY KEY,deck_id uuid,front text,back text,state text,due_timestamp timestamptz,updated_at timestamptz,version int,is_deleted bool DEFAULT false,created_at timestamptz DEFAULT now());`)
	if err != nil {
		t.Fatal(err)
	}
	owner, visitor, deck, card := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	conn.Exec("INSERT INTO users(id) VALUES($1),($2)", owner, visitor)
	conn.Exec("INSERT INTO decks(id,user_id) VALUES($1,$2)", deck, owner)
	conn.Exec("INSERT INTO cards(id,deck_id,front,back,state,due_timestamp,updated_at,version) VALUES($1,$2,'front','back','review',now(),now(),19)", card, deck)
	read := func(user uuid.UUID) []map[string]any {
		t.Helper()
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set("user_id", user.String())
		c.Params = gin.Params{{Key: "deck_id", Value: deck.String()}}
		c.Request = httptest.NewRequest("GET", "/cards", nil)
		GetDeckCards(c)
		if w.Code != 200 {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var rows []map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	own := read(owner)
	if len(own) != 1 || own[0]["state"] != "review" || own[0]["version"] != float64(19) || own[0]["due_timestamp"] == nil {
		t.Fatal("owner scheduling compatibility lost", own)
	}
	shared := read(visitor)
	if len(shared) != 1 || len(shared[0]) != 4 || shared[0]["front"] != "front" || shared[0]["back"] != "back" {
		t.Fatal("public projection contains private metadata", shared)
	}
	conn.Exec("UPDATE decks SET is_public=false WHERE id=$1", deck)
	if len(read(visitor)) != 0 {
		t.Fatal("private deck content visible")
	}
	if len(read(owner)) != 1 {
		t.Fatal("private owner access lost")
	}
	conn.Exec("UPDATE decks SET is_public=true WHERE id=$1", deck)
	conn.Exec("UPDATE users SET is_deleted=true WHERE id=$1", owner)
	if len(read(visitor)) != 0 {
		t.Fatal("deleted owner deck visible")
	}
}
