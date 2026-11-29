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

type UpdateDeckRequest struct {
	Title       string `json:"title" binding:"max=255"`
	Description string `json:"description"`
	IsPublic    bool   `json:"is_public"`
	Version     int    `json:"version" binding:"required,min=1,max=2147483647"`
}

func UpdateDeck(c *gin.Context) {
	userID := c.GetString("user_id")
	id, ok := contentParam(c, "id", "deck id")
	if !ok {
		return
	}

	var req UpdateDeckRequest
	if err := httpinput.BindJSON(c, &req); err != nil {
		httperror.InvalidJSON(c, err)
		return
	}

	req.Title = strings.TrimSpace(req.Title)
	req.Description = strings.TrimSpace(req.Description)
	if !httpinput.ValidText(req.Title, req.Description) {
		httperror.InvalidJSON(c, nil)
		return
	}
	if req.Title == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "title is required"})
		return
	}
	ctx := c.Request.Context()
	tx, err := db.DB.BeginTx(ctx, nil)
	if err != nil {
		httperror.Internal(c, err)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, userID); err != nil {
		httperror.Internal(c, err)
		return
	}
	before, err := readContentUsage(ctx, tx, userID)
	if err != nil {
		contentFailure(c, err)
		return
	}

	var previousDescriptionBytes int
	if err = tx.QueryRowContext(ctx, `SELECT octet_length(COALESCE(description,'')) FROM decks WHERE id=$1 AND user_id=$2 AND version=$3 AND NOT is_deleted FOR UPDATE`, id, userID, req.Version).Scan(&previousDescriptionBytes); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusConflict, gin.H{"error": "version conflict or deck not found"})
		} else {
			httperror.Internal(c, err)
		}
		return
	}
	if !fieldBytesAllow(previousDescriptionBytes, len(req.Description), maxDescriptionBytes) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "content text exceeds the field limit"})
		return
	}

	query := `
		UPDATE decks
		SET title=$1,
		    description=$2,
		    is_public=$3,
		    updated_at=NOW(),
		    version=version+1
		WHERE id=$4
		  AND version=$5
		  AND user_id=$6
		  AND is_deleted=false
	`
	res, err := tx.ExecContext(ctx, query, req.Title, nullIfEmpty(req.Description), req.IsPublic, id, req.Version, userID)
	if err != nil {
		httperror.Internal(c, err)
		return
	}

	rows, _ := res.RowsAffected()
	if rows == 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "version conflict or deck not found"})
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
