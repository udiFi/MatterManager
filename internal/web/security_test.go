package web

import (
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"router-matter/internal/config"
)

func legacyPBKDF2Hash(password string, iter int) string {
	salt := []byte("0123456789abcdef")
	dk := pbkdf2SHA256([]byte(password), salt, iter, pbkdf2KeyLen)
	return "pbkdf2-sha256$" + strconv.Itoa(iter) + "$" + hex.EncodeToString(salt) + "$" + hex.EncodeToString(dk)
}

func TestHashPasswordPBKDF2(t *testing.T) {
	hash := HashPassword("correct-horse")
	wantPrefix := "pbkdf2-sha256$" + strconv.Itoa(pbkdf2Iterations) + "$"
	if !strings.HasPrefix(hash, wantPrefix) {
		t.Fatalf("hash = %q, want prefix %q", hash, wantPrefix)
	}
	if !VerifyPassword("correct-horse", hash) {
		t.Fatal("correct password was rejected")
	}
	if VerifyPassword("wrong-password", hash) {
		t.Fatal("wrong password was accepted")
	}
	if again := HashPassword("correct-horse"); again == hash {
		t.Fatal("two hashes of the same password must use different salts")
	}
	if ok, rehash := verifyPassword("correct-horse", hash); !ok || rehash {
		t.Fatalf("verifyPassword(current) = %v, %v; want true, false", ok, rehash)
	}
}

func TestVerifyPasswordLegacyIterations(t *testing.T) {
	legacy := legacyPBKDF2Hash("correct-horse", 120000)
	if !VerifyPassword("correct-horse", legacy) {
		t.Fatal("older PBKDF2 hash was rejected")
	}
	if VerifyPassword("wrong-password", legacy) {
		t.Fatal("older PBKDF2 accepted a wrong password")
	}
	if ok, rehash := verifyPassword("correct-horse", legacy); !ok || !rehash {
		t.Fatalf("verifyPassword(older) = %v, %v; want true, true", ok, rehash)
	}
	// Hashes with more iterations than the current policy must verify and must
	// not be downgraded.
	strong := legacyPBKDF2Hash("correct-horse", pbkdf2Iterations+1000)
	if ok, rehash := verifyPassword("correct-horse", strong); !ok || rehash {
		t.Fatalf("verifyPassword(stronger) = %v, %v; want true, false", ok, rehash)
	}
	if VerifyPassword("correct-horse", legacyPBKDF2Hash("correct-horse", 500)) {
		t.Fatal("PBKDF2 iteration floor was not enforced")
	}
}

func TestVerifyPasswordRejectsMalformedHashes(t *testing.T) {
	valid := HashPassword("correct-horse")
	parts := strings.Split(valid, "$")
	cases := map[string]string{
		"empty":            "",
		"unknown scheme":   "argon2id$v=19$m=19456,t=2,p=1$salt$hash",
		"truncated":        "pbkdf2-sha256$" + parts[1] + "$" + parts[2],
		"extra field":      valid + "$extra",
		"bad iterations":   "pbkdf2-sha256$abc$" + parts[2] + "$" + parts[3],
		"low iterations":   "pbkdf2-sha256$999$" + parts[2] + "$" + parts[3],
		"huge iterations":  "pbkdf2-sha256$99999999$" + parts[2] + "$" + parts[3],
		"invalid salt":     "pbkdf2-sha256$" + parts[1] + "$zzzz$" + parts[3],
		"empty salt":       "pbkdf2-sha256$" + parts[1] + "$$" + parts[3],
		"invalid hash":     "pbkdf2-sha256$" + parts[1] + "$" + parts[2] + "$zzzz",
		"empty hash":       "pbkdf2-sha256$" + parts[1] + "$" + parts[2] + "$",
		"oversized output": "pbkdf2-sha256$" + parts[1] + "$" + parts[2] + "$" + strings.Repeat("00", 129),
	}
	for name, hash := range cases {
		if VerifyPassword("correct-horse", hash) {
			t.Errorf("%s: malformed hash %q was accepted", name, hash)
		}
	}
}

func TestLoginUpgradesLegacyPBKDF2Hash(t *testing.T) {
	s, path := newSetupServer(t, "password", legacyPBKDF2Hash("correct-horse", 2000))
	if err := config.Save(s.cfg(), path); err != nil {
		t.Fatalf("save config: %v", err)
	}
	rec := webLogin(t, s, `{"username":"admin","password":"correct-horse"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: status %d, body %s", rec.Code, rec.Body.String())
	}
	wantPrefix := "pbkdf2-sha256$" + strconv.Itoa(pbkdf2Iterations) + "$"
	hash := s.cfg().Web.Auth.PasswordHash
	if !strings.HasPrefix(hash, wantPrefix) {
		t.Fatalf("in-memory hash was not upgraded: %q", hash)
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !strings.HasPrefix(saved.Web.Auth.PasswordHash, wantPrefix) || !VerifyPassword("correct-horse", saved.Web.Auth.PasswordHash) {
		t.Fatalf("saved hash was not upgraded: %q", saved.Web.Auth.PasswordHash)
	}
	// The next login uses the upgraded hash.
	if rec := webLogin(t, s, `{"username":"admin","password":"correct-horse"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("login after upgrade: status %d, body %s", rec.Code, rec.Body.String())
	}
}

func webLogin(t *testing.T, s *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "router-matter")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handleLogin(rec, req)
	return rec
}

func findSessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == "rm_session" {
			return c
		}
	}
	return nil
}

func sessionAuthenticated(t *testing.T, s *Server, cookie *http.Cookie) bool {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.handleSession(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	auth, _ := out["authenticated"].(bool)
	return auth
}

func TestPasswordChangeRotatesAndRevokesSessions(t *testing.T) {
	s, path := newSetupServer(t, "password", HashPassword("old-password"))
	if err := config.Save(s.cfg(), path); err != nil {
		t.Fatalf("save config: %v", err)
	}
	recA := webLogin(t, s, `{"username":"admin","password":"old-password"}`, nil)
	recB := webLogin(t, s, `{"username":"admin","password":"old-password"}`, nil)
	if recA.Code != http.StatusOK || recB.Code != http.StatusOK {
		t.Fatalf("logins failed: %d %s, %d %s", recA.Code, recA.Body.String(), recB.Code, recB.Body.String())
	}
	cookieA, cookieB := findSessionCookie(recA), findSessionCookie(recB)
	if cookieA == nil || cookieB == nil {
		t.Fatal("login did not set rm_session cookie")
	}
	if !sessionAuthenticated(t, s, cookieA) || !sessionAuthenticated(t, s, cookieB) {
		t.Fatal("fresh sessions are not authenticated")
	}

	// Cross-origin and wrong current password attempts are rejected without
	// revoking anything.
	xorigin := httptest.NewRequest(http.MethodPost, "/api/password",
		strings.NewReader(`{"currentPassword":"old-password","newPassword":"new-password"}`))
	xorigin.Header.Set("Origin", "http://evil.example")
	xorigin.AddCookie(cookieA)
	xrec := httptest.NewRecorder()
	s.handlePassword(xrec, xorigin)
	if xrec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin password change: status %d, want 403", xrec.Code)
	}
	wrong := httptest.NewRequest(http.MethodPost, "/api/password",
		strings.NewReader(`{"currentPassword":"not-the-password","newPassword":"new-password"}`))
	wrong.Header.Set("X-Requested-With", "router-matter")
	wrong.AddCookie(cookieA)
	wrec := httptest.NewRecorder()
	s.handlePassword(wrec, wrong)
	if wrec.Code != http.StatusForbidden {
		t.Fatalf("wrong current password: status %d, want 403", wrec.Code)
	}
	if !sessionAuthenticated(t, s, cookieA) {
		t.Fatal("failed password change revoked the session")
	}

	change := httptest.NewRequest(http.MethodPost, "/api/password",
		strings.NewReader(`{"currentPassword":"old-password","newPassword":"new-password"}`))
	change.Header.Set("X-Requested-With", "router-matter")
	change.AddCookie(cookieA)
	crec := httptest.NewRecorder()
	s.handlePassword(crec, change)
	if crec.Code != http.StatusOK {
		t.Fatalf("password change: status %d, body %s", crec.Code, crec.Body.String())
	}
	fresh := findSessionCookie(crec)
	if fresh == nil || fresh.Value == "" || fresh.Value == cookieA.Value {
		t.Fatalf("password change did not rotate the session cookie: %+v", fresh)
	}
	if sessionAuthenticated(t, s, cookieA) || sessionAuthenticated(t, s, cookieB) {
		t.Fatal("old sessions survived a password change")
	}
	if !sessionAuthenticated(t, s, fresh) {
		t.Fatal("replacement session is not authenticated")
	}
	if rec := webLogin(t, s, `{"username":"admin","password":"old-password"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password login: status %d, want 401", rec.Code)
	}
	if rec := webLogin(t, s, `{"username":"admin","password":"new-password"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("new password login: status %d, body %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	wantPrefix := "pbkdf2-sha256$" + strconv.Itoa(pbkdf2Iterations) + "$"
	if !strings.HasPrefix(saved.Web.Auth.PasswordHash, wantPrefix) || !VerifyPassword("new-password", saved.Web.Auth.PasswordHash) {
		t.Fatal("saved password hash was not updated")
	}
}

func TestLoginCookieSecurityAttributes(t *testing.T) {
	s, _ := newSetupServer(t, "password", HashPassword("correct-horse"))

	plain := webLogin(t, s, `{"username":"admin","password":"correct-horse"}`, nil)
	cookie := findSessionCookie(plain)
	if cookie == nil {
		t.Fatal("login did not set cookie")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie flags: %+v", cookie)
	}
	if cookie.Secure {
		t.Fatal("plain HTTP login must not set Secure (the LAN panel has no TLS)")
	}

	secure := webLogin(t, s, `{"username":"admin","password":"correct-horse"}`,
		map[string]string{"X-Forwarded-Proto": "https"})
	if c := findSessionCookie(secure); c == nil || !c.Secure {
		t.Fatalf("HTTPS-proxied login cookie is not Secure: %+v", secCookie(secure))
	}

	// Behind a TLS-terminating proxy the Origin scheme is checked against the
	// forwarded proto.
	if !s.sameOrigin(originRequest("https", "https://router.local", "router.local")) {
		t.Fatal("https same-origin request behind TLS proxy was rejected")
	}
	if s.sameOrigin(originRequest("https", "http://router.local", "router.local")) {
		t.Fatal("http Origin over an https-forwarded request was accepted")
	}
}

func secCookie(rec *httptest.ResponseRecorder) *http.Cookie { return findSessionCookie(rec) }

func originRequest(forwardedProto, origin, host string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/api/x", nil)
	req.Host = host
	req.Header.Set("Origin", origin)
	if forwardedProto != "" {
		req.Header.Set("X-Forwarded-Proto", forwardedProto)
	}
	return req
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		host   string
		proto  string
		tls    bool
		marker bool
		want   bool
	}{
		{name: "no origin (curl/token)", origin: "", host: "router.local", want: true},
		{name: "exact match", origin: "http://router.local", host: "router.local", want: true},
		{name: "https match", origin: "https://router.local", host: "router.local", tls: true, want: true},
		{name: "default http port", origin: "http://router.local:80", host: "router.local", want: true},
		{name: "host with default port", origin: "http://router.local", host: "router.local:80", want: true},
		{name: "https origin and host port", origin: "https://router.local", host: "router.local:443", tls: true, want: true},
		{name: "non-default port", origin: "http://router.local:8080", host: "router.local:8080", want: true},
		{name: "port mismatch", origin: "http://router.local:8080", host: "router.local:9090", want: false},
		{name: "default vs explicit", origin: "http://router.local", host: "router.local:8080", want: false},
		{name: "other host", origin: "http://evil.example", host: "router.local", want: false},
		{name: "suffix trick", origin: "http://evil.example/http://router.local", host: "router.local", want: false},
		{name: "subdomain suffix", origin: "http://router.local.evil.example", host: "router.local", want: false},
		{name: "userinfo", origin: "http://router.local@evil.example", host: "router.local", want: false},
		{name: "null origin", origin: "null", host: "router.local", want: false},
		{name: "wrong scheme", origin: "ftp://router.local", host: "router.local", want: false},
		{name: "js scheme", origin: "javascript:alert(1)", host: "router.local", want: false},
		{name: "path suffix", origin: "http://router.local/path", host: "router.local", want: false},
		{name: "query", origin: "http://router.local?x=1", host: "router.local", want: false},
		{name: "scheme mismatch", origin: "https://router.local", host: "router.local", tls: false, proto: "http", want: false},
		{name: "forwarded proto match", origin: "https://router.local", host: "router.local", proto: "https", want: true},
		{name: "case-insensitive host", origin: "http://Router.Local", host: "router.local", want: true},
		{name: "x-requested-with marker", origin: "null", host: "router.local", marker: true, want: true},
		{name: "marker overrides hostile origin", origin: "http://evil.example", host: "router.local", marker: true, want: true},
		{name: "ipv6", origin: "http://[fd00::1]:8080", host: "[fd00::1]:8080", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/api/x", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			if tc.marker {
				req.Header.Set("X-Requested-With", "router-matter")
			}
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			s := &Server{}
			if got := s.sameOrigin(req); got != tc.want {
				t.Errorf("sameOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSessionStoreBoundsAndRevokes(t *testing.T) {
	store := newSessionStore()
	first := store.Create("admin")
	for i := 1; i < maxSessions+5; i++ {
		store.Create("admin")
	}
	store.mu.Lock()
	count := len(store.sessions)
	store.mu.Unlock()
	if count > maxSessions {
		t.Fatalf("session count = %d, want <= %d", count, maxSessions)
	}
	if _, ok := store.Get(first); ok {
		t.Fatal("oldest session was not evicted when the cap was reached")
	}
	last := store.Create("admin")
	if _, ok := store.Get(last); !ok {
		t.Fatal("new session is not valid")
	}
	store.DeleteAll()
	if _, ok := store.Get(last); ok {
		t.Fatal("DeleteAll did not revoke the session")
	}
	if _, ok := store.Get("not-a-token"); ok {
		t.Fatal("unknown token was accepted")
	}
	// Expired sessions are rejected and removed.
	expiredStore := newSessionStore()
	expiredStore.mu.Lock()
	expiredStore.sessions["expired"] = session{User: "admin", Expires: time.Now().Add(-time.Minute)}
	expiredStore.mu.Unlock()
	if _, ok := expiredStore.Get("expired"); ok {
		t.Fatal("expired session was accepted")
	}
	expiredStore.mu.Lock()
	_, stillThere := expiredStore.sessions["expired"]
	expiredStore.mu.Unlock()
	if stillThere {
		t.Fatal("expired session was not cleaned up")
	}
}

func TestLoginLimiterLocksAndPrunes(t *testing.T) {
	l := newLoginLimiter()
	for i := 0; i < maxLoginTries; i++ {
		if !l.Allowed("192.0.2.10") {
			t.Fatalf("attempt %d was locked out early", i+1)
		}
		l.Fail("192.0.2.10")
	}
	if l.Allowed("192.0.2.10") {
		t.Fatal("limiter did not lock out after too many failures")
	}
	if !l.Allowed("192.0.2.11") {
		t.Fatal("limiter locked out an unrelated address")
	}
	l.Reset("192.0.2.10")
	if !l.Allowed("192.0.2.10") {
		t.Fatal("Reset did not clear the lockout")
	}

	// Stale entries are pruned instead of growing the map without bound.
	stale := newLoginLimiter()
	stale.mu.Lock()
	for i := 0; i < 400; i++ {
		key := "198.51." + strconv.Itoa(i/250) + "." + strconv.Itoa(i%250)
		stale.attempts[key] = &attempt{Count: 1, Since: time.Now().Add(-2 * loginWindow)}
	}
	stale.mu.Unlock()
	stale.Fail("203.0.113.5")
	stale.mu.Lock()
	remaining := len(stale.attempts)
	stale.mu.Unlock()
	if remaining > 2 {
		t.Fatalf("stale limiter entries were not pruned: %d remain", remaining)
	}
}

func TestLoginRateLimitAndSecurityJournal(t *testing.T) {
	env := newPlatformEnv(t, func(cfg *config.Config) {
		cfg.Web.Auth = config.AuthConfig{
			Mode:         "password",
			Username:     "admin",
			PasswordHash: HashPassword("correct-horse"),
			Token:        testMasterToken,
		}
	})
	// The platform test server only mounts /api/platform/*; call the login
	// handler directly against the same Server so the platform journal is shared.
	doLogin := func(remote, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(body))
		req.RemoteAddr = remote
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "router-matter")
		rec := httptest.NewRecorder()
		env.srv.handleLogin(rec, req)
		return rec
	}
	for i := 0; i < maxLoginTries; i++ {
		rec := doLogin("192.0.2.10:4000", `{"username":"admin","password":"wrong-password"}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("failed login %d: status %d, body %s", i+1, rec.Code, rec.Body.String())
		}
	}
	locked := doLogin("192.0.2.10:4000", `{"username":"admin","password":"correct-horse"}`)
	if locked.Code != http.StatusTooManyRequests {
		t.Fatalf("locked login: status %d, want 429", locked.Code)
	}

	ok := doLogin("192.0.2.11:4000", `{"username":"admin","password":"correct-horse"}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("successful login: status %d, body %s", ok.Code, ok.Body.String())
	}
	cookie := findSessionCookie(ok)
	if cookie == nil {
		t.Fatal("successful login did not set rm_session cookie")
	}

	// Security events include the failures, lockout and success.
	eventsReq := env.request(http.MethodGet, "/api/platform/security/events?limit=100", "", map[string]string{
		"Authorization": "Bearer " + testMasterToken,
	})
	expectStatus(t, eventsReq, http.StatusOK)
	body := string(eventsReq.body)
	for _, kind := range []string{"login_failed", "login_rate_limited", "login_success"} {
		if !strings.Contains(body, `"`+kind+`"`) {
			t.Errorf("security journal lacks %q", kind)
		}
	}

	// The session cookie authenticates platform routes as an admin.
	stateReq := env.request(http.MethodGet, "/api/platform/overview", "", map[string]string{
		"Cookie": cookie.Name + "=" + cookie.Value,
	})
	expectStatus(t, stateReq, http.StatusOK)
}

func TestSecurityHeaders(t *testing.T) {
	handler := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, path := range []string{"/", "/api/session"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		h := rec.Header()
		if h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", path, h.Get("X-Content-Type-Options"))
		}
		if h.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", path, h.Get("X-Frame-Options"))
		}
		if h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: Referrer-Policy = %q", path, h.Get("Referrer-Policy"))
		}
		wantCache := ""
		if strings.HasPrefix(path, "/api/") {
			wantCache = "no-store"
		}
		if got := h.Get("Cache-Control"); got != wantCache {
			t.Errorf("%s: Cache-Control = %q, want %q", path, got, wantCache)
		}
	}
}

func TestLogoutRejectsCrossOriginAndClearsCookie(t *testing.T) {
	s, _ := newSetupServer(t, "password", HashPassword("correct-horse"))
	rec := webLogin(t, s, `{"username":"admin","password":"correct-horse"}`, nil)
	cookie := findSessionCookie(rec)

	evil := httptest.NewRequest(http.MethodPost, "/api/logout", nil)
	evil.Header.Set("Origin", "http://evil.example")
	evil.AddCookie(cookie)
	erec := httptest.NewRecorder()
	s.handleLogout(erec, evil)
	if erec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin logout: status %d, want 403", erec.Code)
	}
	if !sessionAuthenticated(t, s, cookie) {
		t.Fatal("rejected cross-origin logout ended the session")
	}

	good := httptest.NewRequest(http.MethodPost, "/api/logout", nil)
	good.Header.Set("X-Requested-With", "router-matter")
	good.Header.Set("X-Forwarded-Proto", "https")
	good.AddCookie(cookie)
	grec := httptest.NewRecorder()
	s.handleLogout(grec, good)
	if grec.Code != http.StatusOK {
		t.Fatalf("logout: status %d", grec.Code)
	}
	if sessionAuthenticated(t, s, cookie) {
		t.Fatal("logout did not revoke the session")
	}
	cleared := findSessionCookie(grec)
	if cleared == nil || cleared.MaxAge >= 0 || !cleared.HttpOnly || !cleared.Secure {
		t.Fatalf("logout cookie attributes: %+v", cleared)
	}
}
