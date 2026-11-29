package middleware

import (
	"backend/internal/httperror"
	"backend/internal/maintenance"
	"crypto/hmac"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"backend/pkg/utils"
	"github.com/google/uuid"
)

// RequireActiveUser checks account availability and the current credential stamp.
func RequireActiveUser(conn *sql.DB, jwtSecret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var passwordHash string
		err := conn.QueryRowContext(c.Request.Context(), `SELECT password_hash FROM users WHERE id=$1 AND is_deleted=false`, c.GetString("user_id")).Scan(&passwordHash)
		if errors.Is(err, sql.ErrNoRows) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Your account is unavailable. Please sign in again."})
			return
		}
		if err != nil {
			httperror.Internal(c, err)
			c.Abort()
			return
		}
		stamp := c.GetString("credential_stamp")
		if stamp == "" || !hmac.Equal([]byte(stamp), []byte(utils.CredentialStamp(jwtSecret, passwordHash))) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Please sign in again to reconnect your account.", "code": "session_revoked"})
			return
		}
		c.Next()
	}
}

// TrackMaintenanceActivity only records activity in memory. Cleanup runs outside requests.
func TrackMaintenanceActivity(cleanup *maintenance.DeletedAccountCleanup) gin.HandlerFunc {
	return func(c *gin.Context) {
		cleanup.NotifyActivity()
		c.Next()
	}
}

func Auth(jwtSecret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if header == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "authorization header missing",
			})
			return
		}
		parts := strings.Fields(header)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "invalid authorization format",
			})
			return
		}
		tokenStr := parts[1]
		if tokenStr == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "empty token",
			})
			return
		}
		claims, err := utils.ParseJWT(jwtSecret, tokenStr)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "invalid token",
			})
			return
		}
		userID, err := uuid.Parse(claims.UserID)
		if err != nil || userID == uuid.Nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
			return
		}
		for _, key := range []string{"id", "deck_id"} {
			if value := c.Param(key); value != "" {
				if _, err := uuid.Parse(value); err != nil {
					c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": key + " must be a valid UUID"})
					return
				}
			}
		}
		c.Set("user_id", userID.String())
		c.Set("email", claims.Email)
		c.Set("credential_stamp", claims.CredentialStamp)
		c.Next()
	}
}
