package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func originRequest(host, origin string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/api/auth/password", nil)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return req
}

func TestOriginPolicyWithoutConfiguredOrigins(t *testing.T) {
	t.Setenv("AGENTFLOW_PUBLIC_URL", "")
	t.Setenv("AGENTFLOW_ALLOWED_ORIGINS", "")
	for _, tc := range []struct {
		host, origin string
		want         bool
	}{
		{"lf.example.com", "https://lf.example.com", true},
		{"lf.example.com:8090", "http://lf.example.com:8090", true},
		{"LF.example.com", "https://lf.EXAMPLE.com", true},
		{"lf.example.com", "https://evil.example.net", false},
		{"lf.example.com:8090", "http://lf.example.com:9090", false},
		{"lf.example.com", "null", false},
		{"lf.example.com", "ftp://lf.example.com", false},
		{"lf.example.com", "", false},
	} {
		if got := trustedBrowserOrigin(originRequest(tc.host, tc.origin)); got != tc.want {
			t.Errorf("Host %q Origin %q = %v, want %v", tc.host, tc.origin, got, tc.want)
		}
	}
}

func TestOriginPolicyTrustsConfiguredOrigins(t *testing.T) {
	t.Setenv("AGENTFLOW_PUBLIC_URL", "https://LF.example.com/")
	t.Setenv("AGENTFLOW_ALLOWED_ORIGINS", " http://10.0.0.5:8090 , not a url,")
	for _, tc := range []struct {
		name, host, origin string
		want               bool
	}{
		{"public URL", "lf.example.com", "https://lf.example.com", true},
		{"public URL with default port", "lf.example.com", "https://lf.example.com:443", true},
		// A reverse proxy may forward a different Host; the configured origin decides.
		{"public URL behind a proxy", "loopforge:8080", "https://lf.example.com", true},
		{"extra allowed origin", "10.0.0.5:8090", "http://10.0.0.5:8090", true},
		{"wrong scheme", "lf.example.com", "http://lf.example.com", false},
		// DNS rebinding: Host and Origin agree but name the attacker's host.
		{"rebinding host", "evil.example.net:8090", "http://evil.example.net:8090", false},
		{"unlisted LAN address", "10.0.0.6:8090", "http://10.0.0.6:8090", false},
		{"localhost on the server", "localhost:8090", "http://localhost:8090", true},
		{"loopback IP on the server", "127.0.0.1:8090", "http://127.0.0.1:8090", true},
		{"IPv6 loopback on the server", "[::1]:8090", "http://[::1]:8090", true},
		{"loopback origin for another host", "lf.example.com", "http://localhost:8090", false},
	} {
		if got := trustedBrowserOrigin(originRequest(tc.host, tc.origin)); got != tc.want {
			t.Errorf("%s: Host %q Origin %q = %v, want %v", tc.name, tc.host, tc.origin, got, tc.want)
		}
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://LF.example.com/":     "https://lf.example.com",
		"https://lf.example.com:443":  "https://lf.example.com",
		"http://lf.example.com:80":    "http://lf.example.com",
		"http://lf.example.com:8090":  "http://lf.example.com:8090",
		"http://[::1]:8090":           "http://[::1]:8090",
		"https://user@lf.example.com": "",
		"lf.example.com":              "",
		"":                            "",
	} {
		got, ok := normalizeOrigin(raw)
		if got != want || ok != (want != "") {
			t.Errorf("normalizeOrigin(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
}

func TestCORSUsesOriginPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("AGENTFLOW_PUBLIC_URL", "https://lf.example.com")
	t.Setenv("AGENTFLOW_ALLOWED_ORIGINS", "")
	r := gin.New()
	r.Use(cors())
	r.POST("/api/x", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, originRequestTo("/api/x", "evil.example.net", "http://evil.example.net"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("rebinding origin = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, originRequestTo("/api/x", "loopforge:8080", "https://lf.example.com"))
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "https://lf.example.com" {
		t.Fatalf("public origin = %d, ACAO %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, originRequestTo("/api/x", "anything", ""))
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("no Origin = %d, ACAO %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

func originRequestTo(path, host, origin string) *http.Request {
	req := originRequest(host, origin)
	req.URL.Path = path
	return req
}
