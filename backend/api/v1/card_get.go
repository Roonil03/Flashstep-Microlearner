package v1

import (
	"backend/internal/db"
	"backend/internal/httperror"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

func GetDeckCards(c *gin.Context) {
	userID := c.GetString("user_id")
	deckID, ok := contentParam(c, "deck_id", "deck id")
	if !ok {
		return
	}
	rows, err := db.DB.QueryContext(c.Request.Context(), `
		SELECT c.id, c.deck_id, CASE WHEN octet_length(c.front)<=16384 THEN c.front ELSE '' END, CASE WHEN octet_length(c.back)<=16384 THEN c.back ELSE '' END, c.state,
		       c.due_timestamp, c.updated_at, c.version, c.is_deleted, octet_length(c.front)<=16384 AND octet_length(c.back)<=16384, d.user_id=$2 AS is_owner
		FROM cards c
		JOIN decks d ON c.deck_id = d.id
 JOIN users u ON u.id=d.user_id AND NOT u.is_deleted
		WHERE c.deck_id=$1
		  AND c.is_deleted=false
		  AND d.is_deleted=false
		  AND (d.user_id=$2 OR d.is_public=true)
		ORDER BY c.created_at DESC LIMIT 51
	`, deckID, userID)
	if err != nil {
		httperror.Internal(c, err)
		return
	}
	defer rows.Close()
	var cards []map[string]interface{}
	for rows.Next() {
		var id, resolvedDeckID, front, back, state string
		var due *time.Time
		var updatedAt time.Time
		var version int
		var isDeleted, withinLimit, isOwner bool
		if err := rows.Scan(
			&id,
			&resolvedDeckID,
			&front,
			&back,
			&state,
			&due,
			&updatedAt,
			&version,
			&isDeleted,
			&withinLimit,
			&isOwner,
		); err != nil {
			httperror.Internal(c, err)
			return
		}
		if !withinLimit || len(cards) == maxCardsPerDeck {
			contentFailure(c, errReadBudget)
			return
		}
		card := gin.H{
			"id":      id,
			"deck_id": resolvedDeckID,
			"front":   front,
			"back":    back,
		}
		// Study state and revision timestamps are private to the deck owner.
		if isOwner {
			card["state"] = state
			card["due_timestamp"] = due
			card["updated_at"] = updatedAt
			card["version"] = version
			card["is_deleted"] = isDeleted
		}
		cards = append(cards, card)
	}
	if err := rows.Err(); err != nil {
		httperror.Internal(c, err)
		return
	}
	c.JSON(http.StatusOK, cards)
}
