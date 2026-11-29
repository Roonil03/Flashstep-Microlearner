package v1

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func textSyncCall(t *testing.T, user uuid.UUID, version int, decks, cards, logs []any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"reconciliation_version": version, "decks": decks, "cards": cards, "review_logs": logs})
	if err != nil {
		t.Fatal(err)
	}
	return contentCall(user, "POST", "/sync/upload", string(body), SyncUpload)
}

func TestSyncLegacyTextScheduling(t *testing.T) {
	conn := contentTestDB(t)
	for _, version := range []int{0, 1} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			user := contentSeedUser(t, conn)
			deck := contentSeedDeck(t, conn, user)
			card := uuid.New()
			longDescription := strings.Repeat("界", 1400)
			longFront, longBack := strings.Repeat("界", 5500), strings.Repeat("😀", 4200)
			if _, err := conn.Exec(`UPDATE decks SET description=$1 WHERE id=$2`, longDescription, deck); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(`INSERT INTO cards(id,deck_id,front,back) VALUES($1,$2,$3,$4)`, card, deck, longFront, longBack); err != nil {
				t.Fatal(err)
			}
			stamp := time.Now().UTC()
			due := stamp.Add(24 * time.Hour)
			d := map[string]any{"id": deck, "title": "renamed", "description": longDescription, "version": 2, "updated_at": stamp}
			c := map[string]any{"id": card, "deck_id": deck, "front": longFront, "back": longBack, "state": "review", "interval": 1, "repetition_count": 1, "due_timestamp": due, "version": 2, "updated_at": stamp}
			log := map[string]any{"id": uuid.New(), "card_id": card, "rating": "good", "previous_interval": 0, "new_interval": 1, "reviewed_at": stamp, "created_at": stamp}
			for retry := 0; retry < 2; retry++ {
				w := textSyncCall(t, user, version, []any{d}, []any{c}, []any{log})
				if w.Code != 200 {
					t.Fatalf("schedule/retry %d: %d %s", retry, w.Code, w.Body)
				}
			}
			var front, back, description, state string
			var actualDue time.Time
			var revision, logs int
			if err := conn.QueryRow(`SELECT c.front,c.back,c.state,c.due_timestamp,c.version,d.description,(SELECT count(*) FROM review_logs WHERE card_id=c.id) FROM cards c JOIN decks d ON d.id=c.deck_id WHERE c.id=$1`, card).Scan(&front, &back, &state, &actualDue, &revision, &description, &logs); err != nil {
				t.Fatal(err)
			}
			if front != longFront || back != longBack || description != longDescription || state != "review" || actualDue.Sub(due).Abs() > time.Microsecond || revision != 2 || logs != 1 {
				t.Fatal("legacy scheduling or retry changed text, revision, schedule or log count")
			}
			ledgerScalar(t, conn, `SELECT total_reviews FROM user_card_progress WHERE user_id=$1 AND card_id=$2`, 1, user, card)
			ledgerScalar(t, conn, `SELECT current_interval FROM user_card_progress WHERE user_id=$1 AND card_id=$2`, 1, user, card)
			// Reduce each field while it remains above the limit.
			d["description"], d["version"], d["updated_at"] = longDescription[:len(longDescription)-3], 3, stamp.Add(time.Second)
			c["front"], c["back"], c["version"], c["updated_at"] = longFront[:len(longFront)-3], longBack[:len(longBack)-4], 3, stamp.Add(time.Second)
			if w := textSyncCall(t, user, version, []any{d}, []any{c}, nil); w.Code != 200 {
				t.Fatalf("reduction: %d %s", w.Code, w.Body)
			}
			// A stale oversized payload remains an idempotent no-op after reduction.
			c["front"], c["version"], c["updated_at"] = longFront, 2, stamp
			if w := textSyncCall(t, user, version, nil, []any{c}, nil); w.Code != 200 {
				t.Fatalf("stale retry: %d %s", w.Code, w.Body)
			}
			// A newer increase must fail atomically, including another valid edit.
			d["title"], d["version"], d["updated_at"] = "must roll back", 4, stamp.Add(2*time.Second)
			c["version"], c["updated_at"] = 4, stamp.Add(2*time.Second)
			if w := textSyncCall(t, user, version, []any{d}, []any{c}, nil); w.Code != 400 {
				t.Fatalf("increase: %d %s", w.Code, w.Body)
			}
			var title string
			conn.QueryRow(`SELECT title FROM decks WHERE id=$1`, deck).Scan(&title)
			conn.QueryRow(`SELECT front FROM cards WHERE id=$1`, card).Scan(&front)
			if title != "renamed" || front != longFront[:len(longFront)-3] {
				t.Fatal("rejected growth partially applied or stale retry regrew text")
			}
			other := contentSeedUser(t, conn)
			if w := textSyncCall(t, other, version, nil, []any{c}, nil); w.Code != 400 {
				t.Fatalf("foreign legacy allowance: %d %s", w.Code, w.Body)
			}
			// Deletion discards incoming oversized text and remains retryable.
			c["is_deleted"], c["front"], c["version"] = true, longFront+longFront, 5
			for retry := 0; retry < 2; retry++ {
				if w := textSyncCall(t, user, version, nil, []any{c}, nil); w.Code != 200 {
					t.Fatalf("delete/retry: %d %s", w.Code, w.Body)
				}
			}
			var deleted bool
			conn.QueryRow(`SELECT is_deleted,front,back FROM cards WHERE id=$1`, card).Scan(&deleted, &front, &back)
			if !deleted || front != "" || back != "" {
				t.Fatal("legacy deletion did not clear text")
			}
		})
	}
}

func TestSyncNewTextUTF8Limits(t *testing.T) {
	conn := contentTestDB(t)
	user := contentSeedUser(t, conn)
	deck := contentSeedDeck(t, conn, user)
	for _, version := range []int{0, 1} {
		for _, field := range []string{"description", "front", "back"} {
			limit := maxCardTextBytes
			if field == "description" {
				limit = maxDescriptionBytes
			}
			boundary := strings.Repeat("界", limit/3) + strings.Repeat("a", limit%3)
			for _, extra := range []string{"", "界"} {
				raw := map[string]any{"id": uuid.New(), "allow_create": true, "title": "new", "deck_id": deck, "front": "front", "back": "back", field: boundary + extra}
				var decks, cards []any
				if field == "description" {
					decks = []any{raw}
				} else {
					cards = []any{raw}
				}
				w := textSyncCall(t, user, version, decks, cards, nil)
				want := 200
				if extra != "" {
					want = 400
				}
				if w.Code != want {
					t.Fatalf("v%d %s extra %q: %d %s", version, field, extra, w.Code, w.Body)
				}
			}
		}
	}
}

func TestLegacyTextDirectUpdates(t *testing.T) {
	conn := contentTestDB(t)
	user := contentSeedUser(t, conn)
	deck := contentSeedDeck(t, conn, user)
	card := uuid.New()
	description, front, back := strings.Repeat("界", 1400), strings.Repeat("界", 5500), strings.Repeat("😀", 4200)
	conn.Exec(`UPDATE decks SET description=$1 WHERE id=$2`, description, deck)
	if _, err := conn.Exec(`INSERT INTO cards(id,deck_id,front,back) VALUES($1,$2,$3,$4)`, card, deck, front, back); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      uuid.UUID
		handler gin.HandlerFunc
		body    map[string]any
		field   string
	}{{deck, UpdateDeck, map[string]any{"title": "renamed", "description": description}, "description"}, {card, UpdateCard, map[string]any{"front": front, "back": back}, "front"}} {
		for version := 1; version <= 2; version++ {
			tc.body["version"] = version
			b, _ := json.Marshal(tc.body)
			if w := contentCall(user, "PUT", "/content", string(b), tc.handler, gin.Param{Key: "id", Value: tc.id.String()}); w.Code != 200 {
				t.Fatalf("legacy direct update: %d %s", w.Code, w.Body)
			}
			tc.body[tc.field] = strings.TrimSuffix(tc.body[tc.field].(string), "界")
		}
		tc.body["version"], tc.body[tc.field] = 3, tc.body[tc.field].(string)+"界界界"
		b, _ := json.Marshal(tc.body)
		if w := contentCall(user, "PUT", "/content", string(b), tc.handler, gin.Param{Key: "id", Value: tc.id.String()}); w.Code != 400 {
			t.Fatalf("legacy growth: %d %s", w.Code, w.Body)
		}
		other := contentSeedUser(t, conn)
		if w := contentCall(other, "PUT", "/content", string(b), tc.handler, gin.Param{Key: "id", Value: tc.id.String()}); w.Code != 409 {
			t.Fatalf("unauthorized update: %d %s", w.Code, w.Body)
		}
	}
}

func TestCardTextValidationKeepsPublicCopyLockOrder(t *testing.T) {
	conn := contentTestDB(t)
	user := contentSeedUser(t, conn)
	deck := contentSeedDeck(t, conn, user)
	card := uuid.New()
	if _, err := conn.Exec(`INSERT INTO cards(id,deck_id,front,back) VALUES($1,$2,'front','back')`, card, deck); err != nil {
		t.Fatal(err)
	}
	// DownloadPublicDeck holds the source deck's share lock before locking
	// source cards. Byte validation must not take card-then-deck row locks.
	copyTx := syncTestTx(t, conn)
	if _, err := copyTx.Exec(`SELECT id FROM decks WHERE id=$1 FOR SHARE`, deck); err != nil {
		t.Fatal(err)
	}
	w := contentCall(user, "PUT", "/cards", `{"front":"edited","back":"back","version":1}`, func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Second)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		UpdateCard(c)
	}, gin.Param{Key: "id", Value: card.String()})
	if w.Code != 200 {
		t.Fatalf("card update blocked on source deck share lock: %d %s", w.Code, w.Body)
	}
	var copiedFront string
	if err := copyTx.QueryRow(`SELECT front FROM cards WHERE id=$1 FOR SHARE`, card).Scan(&copiedFront); err != nil {
		t.Fatal(err)
	}
	if copiedFront != "edited" {
		t.Fatal("source copy did not read the committed card edit")
	}
	if err := copyTx.Commit(); err != nil {
		t.Fatalf("source copy could not finish: %v", err)
	}
}
