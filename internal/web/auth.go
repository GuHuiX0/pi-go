package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// buildHostPolicy derives the allowed Host headers (exact bound host:port plus localhost:<port>)
// and a per-port cookie name so multiple concurrent `pi` instances on 127.0.0.1 never overwrite
// each other's session cookies (RFC 6265 cookies are scoped by host, not port).
func buildHostPolicy(allowedHost string) (map[string]struct{}, string) {
	allowedHost = strings.TrimSpace(allowedHost)
	if allowedHost == "" {
		return nil, tokenCookiePrefix
	}
	hosts := map[string]struct{}{
		strings.ToLower(allowedHost): {},
	}
	cookie := tokenCookiePrefix
	if _, port, err := net.SplitHostPort(allowedHost); err == nil && port != "" {
		hosts["localhost:"+port] = struct{}{}
		cookie = tokenCookiePrefix + "_" + port
	}
	return hosts, cookie
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid --addr %q (expected host:port, e.g. 127.0.0.1:0): %w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("refusing --addr %q: must bind to a loopback address (127.0.0.1, ::1, or localhost)", addr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing non-loopback --addr %q: pi-go grants shell/file access and must bind locally (127.0.0.1 or ::1)", addr)
	}
	return nil
}

func generateToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Server) validToken(candidate string) bool {
	if s.token == "" || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		if s.validToken(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))) {
			return true
		}
	}
	if c, err := r.Cookie(s.cookieName); err == nil && s.validToken(c.Value) {
		return true
	}
	return false
}

func (s *Server) validateHost(r *http.Request) bool {
	if len(s.allowedHosts) == 0 {
		return true
	}
	_, ok := s.allowedHosts[strings.ToLower(strings.TrimSpace(r.Host))]
	return ok
}

func (s *Server) validateSameOrigin(r *http.Request) bool {
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if len(s.allowedHosts) == 0 {
			return false
		}
		lower := strings.ToLower(origin)
		if !strings.HasPrefix(lower, "http://") {
			return false
		}
		originHost := strings.TrimPrefix(lower, "http://")
		if _, ok := s.allowedHosts[originHost]; !ok {
			return false
		}
	}
	return true
}

func (s *Server) withAPIAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if !s.validateHost(r) {
			writeJSONError(w, http.StatusForbidden, "invalid Host header")
			return
		}
		if !s.validateSameOrigin(r) {
			writeJSONError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		if !s.isAuthenticated(r) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized: open the tokenized URL printed by pi")
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPatch {
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			allowMultipart := r.URL.Path == "/api/input" && strings.HasPrefix(ct, "multipart/form-data")
			if ct != "" && !strings.HasPrefix(ct, "application/json") && !allowMultipart {
				writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
				return
			}
		}
		next(w, r)
	}
}
