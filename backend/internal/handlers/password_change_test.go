package handlers_test

import (
	"backend/internal/handlers"
	"backend/internal/middleware"
	"backend/internal/repositories"
	"backend/internal/services"
	"backend/pkg/utils"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func passwordTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL for isolated PostgreSQL tests")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "password_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	pool, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE")
		admin.Close()
	})
	migration, err := os.ReadFile("../../migrations/01_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(string(migration)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func passwordRequest(router http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, r)
	return w
}

func TestPasswordChangeRotatesSessions(t *testing.T) {
	pool := passwordTestDB(t)
	const secret = "isolated-password-test-secret-at-least-32-bytes"
	repo := repositories.NewUserRepository(pool)
	auth := services.NewAuthService(repo, secret, time.Hour)
	session, err := auth.Register(context.Background(), services.RegisterInput{Username: "tester", Email: "tester@example.invalid", Password: "original-password"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := auth.Login(context.Background(), services.LoginInput{Email: "tester@example.invalid", Password: "original-password"})
	if err != nil {
		t.Fatal(err)
	}
	handler := handlers.NewUserHandler(services.NewUserService(repo), secret, time.Hour)
	router := gin.New()
	router.Use(middleware.Auth(secret), middleware.RequireActiveUser(pool, secret))
	router.GET("/probe", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.PUT("/password", handler.ChangePassword)
	if response := passwordRequest(router, "GET", "/probe", session.Token, ""); response.Code != http.StatusNoContent {
		t.Fatal(response.Body)
	}
	// Failed changes leave every existing session valid.
	if response := passwordRequest(router, "PUT", "/password", session.Token, `{"old_password":"incorrect-password","new_password":"changed-password"}`); response.Code != http.StatusBadRequest {
		t.Fatal(response.Body)
	}
	if response := passwordRequest(router, "GET", "/probe", second.Token, ""); response.Code != http.StatusNoContent {
		t.Fatal(response.Body)
	}
	response := passwordRequest(router, "PUT", "/password", session.Token, `{"old_password":"original-password","new_password":"changed-password"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("password change: %d %s", response.Code, response.Body)
	}
	var changed struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &changed); err != nil || changed.Token == "" {
		t.Fatalf("replacement token missing: %v", err)
	}
	for _, token := range []string{session.Token, second.Token} {
		response := passwordRequest(router, "GET", "/probe", token, "")
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"code":"session_revoked"`) {
			t.Fatalf("old session remained active: %d %s", response.Code, response.Body)
		}
	}
	if response := passwordRequest(router, "GET", "/probe", changed.Token, ""); response.Code != http.StatusNoContent {
		t.Fatalf("replacement token rejected: %d %s", response.Code, response.Body)
	}
	if _, err := auth.Login(context.Background(), services.LoginInput{Email: "tester@example.invalid", Password: "original-password"}); !errors.Is(err, services.ErrInvalidCredentials) {
		t.Fatalf("old password accepted: %v", err)
	}
	fresh, err := auth.Login(context.Background(), services.LoginInput{Email: "tester@example.invalid", Password: "changed-password"})
	if err != nil {
		t.Fatal(err)
	}
	if response := passwordRequest(router, "GET", "/probe", fresh.Token, ""); response.Code != http.StatusNoContent {
		t.Fatal(response.Body)
	}
	// Profile-only version changes do not revoke a credential session.
	claims, err := utils.ParseJWT(secret, fresh.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateUsername(context.Background(), claims.UserID, "renamed"); err != nil {
		t.Fatal(err)
	}
	if response := passwordRequest(router, "GET", "/probe", fresh.Token, ""); response.Code != http.StatusNoContent {
		t.Fatal(response.Body)
	}
	// Existing signed tokens without stamps request re-authentication after rollout.
	legacy := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": claims.UserID, "exp": time.Now().Add(time.Hour).Unix()})
	legacyToken, err := legacy.SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if response := passwordRequest(router, "GET", "/probe", legacyToken, ""); response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "session_revoked") {
		t.Fatal(response.Body)
	}
	// A stale password writer cannot replace a later committed password.
	if err := repo.UpdatePassword(claims.UserID, "obsolete-hash", "replacement"); !errors.Is(err, repositories.ErrCredentialsChanged) {
		t.Fatalf("stale update accepted: %v", err)
	}
	if err := repo.SoftDeleteUser(claims.UserID); err != nil {
		t.Fatal(err)
	}
	if response := passwordRequest(router, "GET", "/probe", fresh.Token, ""); response.Code != http.StatusUnauthorized {
		t.Fatal(response.Body)
	}
}
