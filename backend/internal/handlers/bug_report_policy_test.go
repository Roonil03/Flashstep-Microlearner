package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type forbiddenDispatchTransport struct{}

func (forbiddenDispatchTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("disabled automation attempted an outbound request")
}

func TestBugReportAutomationRequiresExplicitOptIn(t *testing.T) {
	for _, setting := range []string{"", "false", "TRUE", "1"} {
		t.Run("disabled_"+setting, func(t *testing.T) {
			t.Setenv("BUG_REPORT_AUTOMATION_ENABLED", setting)
			t.Setenv("BUG_REPORT_GITHUB_TOKEN", "test-token-present-but-disabled")
			handler := NewBugReportHandler(nil, "test-only-report-identity-secret")
			handler.client = &http.Client{Transport: forbiddenDispatchTransport{}}
			if handler.token != "" {
				t.Fatal("disabled automation retained a dispatch token")
			}
			response := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(response)
			ctx.Set("user_id", "00000000-0000-4000-8000-000000000001")
			ctx.Request = httptest.NewRequest(http.MethodPost, "/bug-reports", strings.NewReader(`{"title":"Example report","description":"A reproducible example report for validation.","reproduction":"Open the app.","expected":"The page opens.","actual":"The page stays closed.","public_confirmed":true}`))
			handler.Create(ctx)
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"bot_unavailable"`) {
				t.Fatalf("expected manual-fallback response, got %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestBugReportAutomationOptInStillRequiresToken(t *testing.T) {
	t.Setenv("BUG_REPORT_AUTOMATION_ENABLED", "true")
	t.Setenv("BUG_REPORT_GITHUB_TOKEN", "")
	if NewBugReportHandler(nil, "test-secret").token != "" {
		t.Fatal("automation was enabled without a token")
	}
	t.Setenv("BUG_REPORT_GITHUB_TOKEN", " test-only-token ")
	if NewBugReportHandler(nil, "test-secret").token != "test-only-token" {
		t.Fatal("explicit opt-in did not configure the supplied test token")
	}
}
