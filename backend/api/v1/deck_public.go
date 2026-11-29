package v1

import (
	"backend/internal/db"
	"backend/internal/httperror"
	"backend/internal/httpinput"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func GetPublicDecks(c *gin.Context) {
	userIDStr := c.GetString("user_id")
	userID, err := uuid.Parse(strings.TrimSpace(userIDStr))
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid user id in auth context"})
		return
	}

	searchQuery := strings.TrimSpace(c.Query("search"))
	if len(searchQuery) > 200 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "search must be at most 200 bytes"})
		return
	}
	if !httpinput.ValidText(searchQuery) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "search must contain valid text"})
		return
	}

	limit := 25
	if raw := c.Query("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 50 {
			c.JSON(400, gin.H{"error": "limit must be between 1 and 50"})
			return
		}
	}
	cursor, err := decodePublicCursor(c.Query("cursor"))
	if err != nil {
		c.JSON(400, gin.H{"error": "invalid cursor"})
		return
	}
	// Select the page before counting child rows; summarize legacy descriptions in SQL.
	query := `WITH page AS (
 SELECT d.id,d.user_id,d.title,left(d.description,1024) AS description,d.updated_at,d.version,u.username
 FROM decks d JOIN users u ON u.id=d.user_id
 WHERE d.is_public AND NOT d.is_deleted AND NOT u.is_deleted AND d.user_id<>$1
 AND ($2='' OR d.title ILIKE '%'||$2||'%')
 AND ($3::timestamptz IS NULL OR (d.updated_at,d.id)<($3::timestamptz,$4::uuid))
 ORDER BY d.updated_at DESC,d.id DESC LIMIT $5)
 SELECT p.*, (SELECT count(*) FROM cards c WHERE c.deck_id=p.id AND NOT c.is_deleted)
 FROM page p ORDER BY p.updated_at DESC,p.id DESC`
	args := []any{userID, searchQuery, cursor.timestamp(), cursor.ID, limit + 1}

	rows, err := db.DB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		httperror.Internal(c, err)
		return
	}
	defer rows.Close()

	publicDecks := make([]gin.H, 0)
	var next any
	var last publicCursor
	for rows.Next() {
		var deckID, ownerID uuid.UUID
		var title string
		var description *string
		var updatedAt time.Time
		var version int
		var ownerUsername string
		var cardCount int

		if err := rows.Scan(
			&deckID,
			&ownerID,
			&title,
			&description,
			&updatedAt,
			&version,
			&ownerUsername,
			&cardCount,
		); err != nil {
			httperror.Internal(c, err)
			return
		}

		if len(publicDecks) == limit {
			next = encodePublicCursor(last)
			break
		}
		last = publicCursor{UpdatedAt: updatedAt, ID: deckID}
		publicDecks = append(publicDecks, gin.H{
			"id":             deckID.String(),
			"user_id":        ownerID.String(),
			"title":          title,
			"description":    description,
			"updated_at":     updatedAt.UTC().Format(time.RFC3339),
			"version":        version,
			"owner_username": ownerUsername,
			"card_count":     cardCount,
		})
	}

	if err := rows.Err(); err != nil {
		httperror.Internal(c, err)
		return
	}

	if c.Query("paged") == "true" {
		c.JSON(http.StatusOK, gin.H{"decks": publicDecks, "next_cursor": next})
		return
	}
	// Keep the legacy array shape with an explicit bound.
	c.JSON(http.StatusOK, publicDecks)
}

func DownloadPublicDeck(c *gin.Context) {
	userIDStr := c.GetString("user_id")
	userID, err := uuid.Parse(strings.TrimSpace(userIDStr))
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid user id in auth context"})
		return
	}

	sourceDeckID, err := uuid.Parse(strings.TrimSpace(c.Param("id")))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "deck id must be a valid UUID"})
		return
	}

	tx, err := db.DB.BeginTx(c.Request.Context(), nil)
	if err != nil {
		httperror.Internal(c, err)
		return
	}
	defer func() {
		_ = tx.Rollback()
	}()

	ctx := c.Request.Context()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, userID.String()); err != nil {
		httperror.Internal(c, err)
		return
	}
	before, err := readContentUsage(ctx, tx, userID)
	if err != nil {
		contentFailure(c, err)
		return
	}
	var sourceOwnerID uuid.UUID
	var sourceTitle string
	var sourceDescription *string
	var sourceOwnerUsername string
	var sourceWithinLimit bool
	err = tx.QueryRowContext(c.Request.Context(), `
		SELECT d.user_id, d.title, CASE WHEN octet_length(COALESCE(d.description,''))<=$2 THEN d.description END, u.username, octet_length(COALESCE(d.description,''))<=$2
		FROM decks d
		JOIN users u ON u.id = d.user_id
		WHERE d.id=$1
		  AND d.is_public=true
		  AND d.is_deleted=false
		  AND u.is_deleted=false
		FOR SHARE OF d, u
	`, sourceDeckID, maxDescriptionBytes).Scan(
		&sourceOwnerID,
		&sourceTitle,
		&sourceDescription,
		&sourceOwnerUsername,
		&sourceWithinLimit,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"error": "public deck not found"})
		} else {
			httperror.Internal(c, err)
		}
		return
	}

	if !sourceWithinLimit {
		contentFailure(c, errContentBudget)
		return
	}
	if sourceOwnerID == userID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "you already own this public deck"})
		return
	}

	newDeckID := uuid.New()
	now := time.Now().UTC()

	_, err = tx.ExecContext(c.Request.Context(), `
	INSERT INTO decks (
		id, user_id, title, description, is_public,
		created_at, updated_at, version, is_deleted
	)
	VALUES ($1,$2,$3,$4,false,$5,$5,1,false)
`, newDeckID, userID, sourceTitle, nullableStringValue(sourceDescription), now)
	if err != nil {
		httperror.Internal(c, err)
		return
	}

	type copiedCard struct {
		ID              uuid.UUID
		DeckID          uuid.UUID
		Front           string
		Back            string
		State           string
		Interval        float64
		EaseFactor      float64
		RepetitionCount int
		DueTimestamp    time.Time
		LastReviewedAt  *time.Time
		CreatedAt       time.Time
		UpdatedAt       time.Time
		Version         int
		IsDeleted       bool
	}

	type sourceCard struct {
		Front       string
		Back        string
		WithinLimit bool
	}

	cardRows, err := tx.QueryContext(c.Request.Context(), `
	SELECT CASE WHEN octet_length(front)<=$2 THEN front ELSE '' END, CASE WHEN octet_length(back)<=$2 THEN back ELSE '' END, octet_length(front)<=$2 AND octet_length(back)<=$2
	FROM cards
	WHERE deck_id=$1
	  AND is_deleted=false
	ORDER BY created_at ASC, id ASC LIMIT 51 FOR SHARE
`, sourceDeckID, maxCardTextBytes)
	if err != nil {
		httperror.Internal(c, err)
		return
	}

	sourceCards := make([]sourceCard, 0)
	for cardRows.Next() {
		var row sourceCard
		if err := cardRows.Scan(&row.Front, &row.Back, &row.WithinLimit); err != nil {
			_ = cardRows.Close()
			httperror.Internal(c, err)
			return
		}
		if !row.WithinLimit || len(sourceCards) == maxCardsPerDeck {
			cardRows.Close()
			contentFailure(c, errContentBudget)
			return
		}
		sourceCards = append(sourceCards, row)
	}
	if err := cardRows.Err(); err != nil {
		_ = cardRows.Close()
		httperror.Internal(c, err)
		return
	}
	if err := cardRows.Close(); err != nil {
		httperror.Internal(c, err)
		return
	}

	cards := make([]copiedCard, 0, len(sourceCards))
	for _, src := range sourceCards {
		newCardID := uuid.New()
		dueAt := now

		_, err = tx.ExecContext(c.Request.Context(), `
		INSERT INTO cards (
			id, deck_id, front, back, state,
			interval, ease_factor, repetition_count,
			due_timestamp, last_reviewed_at,
			created_at, updated_at, version, is_deleted
		)
		VALUES ($1,$2,$3,$4,'new',0,2.5,0,$5,NULL,$6,$6,1,false)
	`, newCardID, newDeckID, src.Front, src.Back, dueAt, now)
		if err != nil {
			httperror.Internal(c, err)
			return
		}

		cards = append(cards, copiedCard{
			ID:              newCardID,
			DeckID:          newDeckID,
			Front:           src.Front,
			Back:            src.Back,
			State:           "new",
			Interval:        0,
			EaseFactor:      2.5,
			RepetitionCount: 0,
			DueTimestamp:    dueAt,
			LastReviewedAt:  nil,
			CreatedAt:       now,
			UpdatedAt:       now,
			Version:         1,
			IsDeleted:       false,
		})
	}

	if err := checkContentUsage(ctx, tx, userID, before); err != nil {
		contentFailure(c, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httperror.Internal(c, err)
		return
	}

	cardPayload := make([]gin.H, 0, len(cards))
	for _, card := range cards {
		cardPayload = append(cardPayload, gin.H{
			"id":               card.ID.String(),
			"deck_id":          card.DeckID.String(),
			"front":            card.Front,
			"back":             card.Back,
			"state":            card.State,
			"interval":         card.Interval,
			"ease_factor":      card.EaseFactor,
			"repetition_count": card.RepetitionCount,
			"due_timestamp":    card.DueTimestamp.UTC().Format(time.RFC3339),
			"last_reviewed_at": nil,
			"created_at":       card.CreatedAt.UTC().Format(time.RFC3339),
			"updated_at":       card.UpdatedAt.UTC().Format(time.RFC3339),
			"version":          card.Version,
			"is_deleted":       card.IsDeleted,
		})
	}

	c.JSON(http.StatusCreated, gin.H{
		"deck": gin.H{
			"id":          newDeckID.String(),
			"user_id":     userID.String(),
			"title":       sourceTitle,
			"description": sourceDescription,
			"is_public":   false,
			"created_at":  now.UTC().Format(time.RFC3339),
			"updated_at":  now.UTC().Format(time.RFC3339),
			"version":     1,
			"is_deleted":  false,
		},
		"cards":                 cardPayload,
		"downloaded_from":       sourceDeckID.String(),
		"source_owner_id":       sourceOwnerID.String(),
		"source_owner_username": sourceOwnerUsername,
	})
}

// Preserve database precision when paging equal-time rows.
type publicCursor struct {
	UpdatedAt time.Time `json:"at"`
	ID        uuid.UUID `json:"id"`
}

func (p publicCursor) timestamp() any {
	if p.UpdatedAt.IsZero() {
		return nil
	}
	return p.UpdatedAt
}
func encodePublicCursor(p publicCursor) string {
	b, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(b)
}
func decodePublicCursor(raw string) (publicCursor, error) {
	var p publicCursor
	if raw == "" {
		return p, nil
	}
	if len(raw) > 256 {
		return p, errors.New("invalid cursor")
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal(b, &p); err != nil {
		return p, err
	}
	if p.UpdatedAt.IsZero() || p.UpdatedAt.Year() < 1 || p.UpdatedAt.Year() > 9998 || p.ID == uuid.Nil {
		return p, errors.New("invalid cursor")
	}
	return p, nil
}
