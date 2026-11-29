package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

type pendingBody struct {
	started chan struct{}
	resume  chan struct{}
}

func (b *pendingBody) Read(p []byte) (int, error) {
	close(b.started)
	<-b.resume
	return copy(p, "data"), io.EOF
}

func TestBodyReadDoesNotReserveHandlerCapacity(t *testing.T) {
	router := gin.New()
	router.GET("/health", func(c *gin.Context) { c.Status(http.StatusOK) })
	api := router.Group("/api", ReceiveRequestBody(), ConcurrencyLimit(1))
	api.GET("", func(c *gin.Context) { c.Status(http.StatusOK) })
	api.POST("", func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil || string(body) != "data" {
			c.Status(http.StatusBadRequest)
			return
		}
		c.Status(http.StatusCreated)
	})
	body := &pendingBody{make(chan struct{}), make(chan struct{})}
	done := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("POST", "/api", body))
		done <- response.Code
	}()
	select {
	case <-body.started:
	case <-time.After(2 * time.Second):
		t.Fatal("body read did not start")
	}
	for _, route := range []string{"/api", "/health"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", route, nil))
		if response.Code != http.StatusOK {
			t.Errorf("%s returned %d", route, response.Code)
		}
	}
	close(body.resume)
	if code := <-done; code != http.StatusCreated {
		t.Errorf("body replay returned %d", code)
	}
}

func TestBodyLimitAppliesWithUnknownLength(t *testing.T) {
	router := gin.New()
	router.POST("/", ReceiveRequestBody(), func(c *gin.Context) { t.Error("oversized body reached handler") })
	req := httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("a", int(MaxRequestBytes)+1)))
	req.ContentLength = -1
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d", response.Code)
	}
}
