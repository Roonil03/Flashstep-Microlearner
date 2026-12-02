package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestConfiguredClientIP(t *testing.T) {
	for _, test := range []struct {
		name, peer, want string
		trusted          []string
		xff              []string
		realIP           string
	}{
		{name: "direct by default", peer: "198.51.100.10:1234", xff: []string{"203.0.113.10"}, realIP: "203.0.113.11", want: "198.51.100.10"},
		{name: "untrusted peer", trusted: []string{"192.0.2.10/32"}, peer: "198.51.100.10:1234", xff: []string{"203.0.113.10"}, want: "198.51.100.10"},
		{name: "trusted ingress", trusted: []string{"192.0.2.10/32"}, peer: "192.0.2.10:1234", xff: []string{"198.51.100.10"}, want: "198.51.100.10"},
		{name: "trusted chain", trusted: []string{"192.0.2.10/32", "192.0.2.11/32"}, peer: "192.0.2.10:1234", xff: []string{"198.51.100.10, 192.0.2.11"}, want: "198.51.100.10"},
		{name: "first untrusted hop", trusted: []string{"192.0.2.10/32"}, peer: "192.0.2.10:1234", xff: []string{"203.0.113.10, 198.51.100.10"}, want: "198.51.100.10"},
		{name: "repeated fields preserve order", trusted: []string{"192.0.2.10/32"}, peer: "192.0.2.10:1234", xff: []string{"203.0.113.10", "198.51.100.10"}, want: "198.51.100.10"},
		{name: "missing XFF", trusted: []string{"192.0.2.10/32"}, peer: "192.0.2.10:1234", realIP: "198.51.100.10", want: "192.0.2.10"},
		{name: "malformed XFF", trusted: []string{"192.0.2.10/32"}, peer: "192.0.2.10:1234", xff: []string{"invalid"}, realIP: "198.51.100.10", want: "192.0.2.10"},
		{name: "IPv6 ingress", trusted: []string{"2001:db8:1::/64"}, peer: "[2001:db8:1::10]:1234", xff: []string{"2001:db8:2::20"}, want: "2001:db8:2::20"},
	} {
		t.Run(test.name, func(t *testing.T) {
			router := gin.New()
			router.TrustedPlatform = gin.PlatformGoogleAppEngine
			router.AppEngine = true
			if err := ConfigureClientIP(router, test.trusted); err != nil {
				t.Fatal(err)
			}
			router.GET("/", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = test.peer
			for _, value := range test.xff {
				req.Header.Add("X-Forwarded-For", value)
			}
			req.Header.Set("X-Real-IP", test.realIP)
			req.Header.Set("X-Appengine-Remote-Addr", "203.0.113.99")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Body.String() != test.want {
				t.Fatalf("client IP = %q; want %q", response.Body.String(), test.want)
			}
		})
	}
}

func TestClientIPRejectsUnsafeConfiguration(t *testing.T) {
	for _, value := range []string{"", "invalid", "192.0.2.10/33", "0.0.0.0/0", "::/0", "::ffff:0.0.0.0/96", "0.0.0.0", "::", "fe80::1%eth0"} {
		t.Run(value, func(t *testing.T) {
			router := gin.New()
			if err := ConfigureClientIP(router, []string{"192.0.2.10", value}); err == nil {
				t.Fatal("unsafe configuration accepted")
			}
			if router.ForwardedByClientIP {
				t.Fatal("invalid configuration enabled forwarding")
			}
		})
	}
}

func TestAuthenticationLimiterUsesConfiguredClientIdentity(t *testing.T) {
	for _, test := range []struct {
		name    string
		trusted []string
		peers   [3]string
		xff     [3]string
		want    [3]int
	}{
		{name: "distinct clients through same ingress", trusted: []string{"192.0.2.10/32"}, peers: [3]string{"192.0.2.10:1", "192.0.2.10:2", "192.0.2.10:3"}, xff: [3]string{"198.51.100.10", "198.51.100.11", "198.51.100.10"}, want: [3]int{200, 200, 429}},
		{name: "unconfigured ingress shares peer bucket", peers: [3]string{"192.0.2.10:1", "192.0.2.10:2", "192.0.2.10:3"}, xff: [3]string{"198.51.100.10", "198.51.100.11", "198.51.100.12"}, want: [3]int{200, 429, 429}},
		{name: "untrusted peer headers ignored", trusted: []string{"192.0.2.10/32"}, peers: [3]string{"198.51.100.10:1", "198.51.100.10:2", "198.51.100.10:3"}, xff: [3]string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}, want: [3]int{200, 429, 429}},
		{name: "distinct direct clients", peers: [3]string{"198.51.100.10:1", "198.51.100.11:2", "198.51.100.10:3"}, want: [3]int{200, 200, 429}},
		{name: "equivalent IPv6 clients", trusted: []string{"192.0.2.10/32"}, peers: [3]string{"192.0.2.10:1", "192.0.2.10:2", "192.0.2.10:3"}, xff: [3]string{"2001:db8::10", "2001:0db8:0:0:0:0:0:10", "2001:db8::11"}, want: [3]int{200, 429, 200}},
	} {
		t.Run(test.name, func(t *testing.T) {
			router := gin.New()
			if err := ConfigureClientIP(router, test.trusted); err != nil {
				t.Fatal(err)
			}
			// Production shares this limiter between login and registration.
			auth := router.Group("/auth", RateLimitWithBurst(1, time.Hour, 1))
			auth.POST("/login", func(c *gin.Context) { c.Status(http.StatusOK) })
			auth.POST("/register", func(c *gin.Context) { c.Status(http.StatusOK) })
			for i := range test.peers {
				path := "/auth/login"
				if i == 2 {
					path = "/auth/register"
				}
				req := httptest.NewRequest(http.MethodPost, path, nil)
				req.RemoteAddr = test.peers[i]
				req.Header.Set("X-Forwarded-For", test.xff[i])
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				if response.Code != test.want[i] {
					t.Fatalf("request %d status = %d; want %d", i, response.Code, test.want[i])
				}
			}
		})
	}
}
