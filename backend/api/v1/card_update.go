package v1

import (
	"backend/internal/db"
	"backend/internal/httperror"
	"backend/internal/httpinput"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

type UpdateCardRequest struct {
	Front   string `json:"front"`
	Back    string `json:"back"`
	Version int    `json:"version" binding:"required,min=1,max=2147483647"`
}

func UpdateCard(c *gin.Context) {
	userID := c.GetString("user_id")
	id, ok := contentParam(c, "id", "card id")
	if !ok {
		return
	}

	var req UpdateCardRequest
	if err := httpinput.BindJSON(c, &req); err != nil {
		httperror.InvalidJSON(c, err)
		return
	}

	req.Front = strings.TrimSpace(req.Front)
	req.Back = strings.TrimSpace(req.Back)
	if !httpinput.ValidText(req.Front, req.Back) {
		httperror.InvalidJSON(c, nil)
		return
	}
	if req.Front == "" || req.Back == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "front and back are required"})
		return
	}
	ctx := c.Request.Context()
	tx, err := db.DB.BeginTx(ctx, nil)
	if err != nil {
		httperror.Internal(c, err)
		return
	}
	defer tx.Rollback()
	// Match sync's account lock before reading or changing a card revision.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, userID); err != nil {
		httperror.Internal(c, err)
		return
	}
	before, err := readContentUsage(ctx, tx, userID)
	if err != nil {
		contentFailure(c, err)
		return
	}

	var previousFrontBytes, previousBackBytes int
	// The account lock serializes owned mutations through the guarded UPDATE.
	// Avoid joined row locks here: public copies lock the deck before its cards.
	if err = tx.QueryRowContext(ctx, `SELECT octet_length(c.front),octet_length(c.back) FROM cards c JOIN decks d ON d.id=c.deck_id WHERE c.id=$1 AND d.user_id=$2 AND c.version=$3 AND NOT c.is_deleted AND NOT d.is_deleted`, id, userID, req.Version).Scan(&previousFrontBytes, &previousBackBytes); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusConflict, gin.H{"error": "version conflict or card not found"})
		} else {
			httperror.Internal(c, err)
		}
		return
	}
	if !fieldBytesAllow(previousFrontBytes, len(req.Front), maxCardTextBytes) || !fieldBytesAllow(previousBackBytes, len(req.Back), maxCardTextBytes) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "content text exceeds the field limit"})
		return
	}

	query := `
		UPDATE cards
		SET front=$1,
		    back=$2,
		    updated_at=NOW(),
		    version=version+1
		WHERE id=$3
		  AND version=$4
		  AND is_deleted=false
		  AND deck_id IN (
			SELECT id
			FROM decks
			WHERE user_id=$5
			  AND is_deleted=false
		  )
	`
	res, err := tx.ExecContext(ctx, query, req.Front, req.Back, id, req.Version, userID)
	if err != nil {
		httperror.Internal(c, err)
		return
	}

	rows, _ := res.RowsAffected()
	if rows == 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "version conflict or card not found"})
		return
	}
	if err = checkContentUsage(ctx, tx, userID, before); err != nil {
		contentFailure(c, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httperror.Internal(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "updated"})
}
