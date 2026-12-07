package httpapi

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Browser origin policy.
//
// Every cookie-authenticated write and the CORS middleware ask the same
// question: may a page served from this Origin call the API? The operator
// answers it with AGENTFLOW_PUBLIC_URL, the address users open, plus any
// extra addresses in AGENTFLOW_ALLOWED_ORIGINS (comma-separated). Once either
// is set, only those origins pass, and the request's own Host only counts when
// it is a loopback name, so an administrator on the server can still sign in
// at http://localhost. A hostname an attacker points at this server (DNS
// rebinding) carries a matching Host and Origin, which is why Host alone is
// not trusted.
//
// With neither variable set the policy falls back to comparing Origin with
// the request's Host, as LoopForge did before; setting AGENTFLOW_PUBLIC_URL
// is the documented way to close that gap.

// configuredOrigins returns the normalized origins the operator configured.
func configuredOrigins() []string {
	var out []string
	add := func(raw string) {
		if origin, ok := normalizeOrigin(raw); ok {
			out = append(out, origin)
		}
	}
	add(os.Getenv("AGENTFLOW_PUBLIC_URL"))
	for _, raw := range strings.Split(os.Getenv("AGENTFLOW_ALLOWED_ORIGINS"), ",") {
		add(raw)
	}
	return out
}

// normalizeOrigin reduces an http(s) URL to scheme://host[:port] in lower
// case, dropping the scheme's default port. A path is ignored so that
// AGENTFLOW_PUBLIC_URL may carry a trailing slash.
func normalizeOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, true
}

// isLoopbackHost reports whether a hostname names this machine.
func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// originAllowed reports whether origin (an Origin header value) may call the
// API in request r.
func originAllowed(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	normalized, ok := normalizeOrigin(origin)
	if !ok {
		return false
	}
	sameHost := strings.EqualFold(u.Host, r.Host)
	configured := configuredOrigins()
	if len(configured) == 0 {
		return sameHost
	}
	for _, allowed := range configured {
		if normalized == allowed {
			return true
		}
	}
	return sameHost && isLoopbackHost(u.Hostname())
}

// trustedBrowserOrigin reports whether r carries an Origin header that
// originAllowed accepts. State-changing browser endpoints use it; a missing
// Origin fails.
func trustedBrowserOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin != "" && originAllowed(r, origin)
}
