package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"router-matter/internal/config"
)

func newSetupServer(t *testing.T, mode, hash string) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := config.Default()
	cfg.Path = path
	cfg.Web.Auth.Mode = mode
	cfg.Web.Auth.PasswordHash = hash
	return New(Options{ConfigPath: path, Config: cfg}), path
}

func postSetup(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/setup", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "router-matter")
	rec := httptest.NewRecorder()
	s.handleSetup(rec, req)
	return rec
}

func TestSetupSetsPasswordOnce(t *testing.T) {
	s, path := newSetupServer(t, "password", "")

	if rec := postSetup(t, s, `{"password":"short"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("short password: got status %d, want %d", rec.Code, http.StatusBadRequest)
	}

	rec := postSetup(t, s, `{"password":"correct-horse"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: got status %d, body %s", rec.Code, rec.Body.String())
	}
	if cookie := rec.Header().Get("Set-Cookie"); !strings.Contains(cookie, "rm_session=") {
		t.Fatalf("setup did not create a session cookie: %q", cookie)
	}

	saved, err := config.Load(path)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if !VerifyPassword("correct-horse", saved.Web.Auth.PasswordHash) {
		t.Fatal("saved password hash does not verify")
	}
	if saved.Web.Auth.Username != "admin" {
		t.Fatalf("default username = %q, want admin", saved.Web.Auth.Username)
	}
	if s.cfg().Web.Auth.PasswordHash == "" {
		t.Fatal("in-memory config was not updated")
	}

	if rec := postSetup(t, s, `{"password":"another-password"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("second setup: got status %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestSetupUnavailable(t *testing.T) {
	withPassword, _ := newSetupServer(t, "password", HashPassword("existing-pass"))
	if rec := postSetup(t, withPassword, `{"password":"whatever-1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("existing password: got status %d, want %d", rec.Code, http.StatusForbidden)
	}

	tokenMode, _ := newSetupServer(t, "token", "")
	if rec := postSetup(t, tokenMode, `{"password":"whatever-1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("token mode: got status %d, want %d", rec.Code, http.StatusForbidden)
	}

	noneMode, _ := newSetupServer(t, "none", "")
	if rec := postSetup(t, noneMode, `{"password":"whatever-1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("none mode: got status %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestSetupCustomUsername(t *testing.T) {
	s, path := newSetupServer(t, "password", "")
	if rec := postSetup(t, s, `{"username":"home.admin","password":"correct-horse"}`); rec.Code != http.StatusOK {
		t.Fatalf("setup: got status %d, body %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if saved.Web.Auth.Username != "home.admin" {
		t.Fatalf("username = %q, want home.admin", saved.Web.Auth.Username)
	}
	if !VerifyPassword("correct-horse", saved.Web.Auth.PasswordHash) {
		t.Fatal("saved password hash does not verify")
	}
}

func TestSetupRejectsInvalidUsername(t *testing.T) {
	s, _ := newSetupServer(t, "password", "")
	if rec := postSetup(t, s, `{"username":"bad name!","password":"correct-horse"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad username: got status %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestSessionReportsSetupRequired(t *testing.T) {
	s, _ := newSetupServer(t, "password", "")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	s.handleSession(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if out["setupRequired"] != true {
		t.Fatalf("setupRequired = %v, want true", out["setupRequired"])
	}
	if out["authenticated"] != false {
		t.Fatalf("authenticated = %v, want false", out["authenticated"])
	}
}
