package config

import (
	"encoding/json"
	"testing"
)

func TestPublicMasksSecretsWithoutMutatingConfig(t *testing.T) {
	cfg := Default()
	cfg.Web.Auth.Mode = "password"
	cfg.Web.Auth.PasswordHash = "pbkdf2-sha256$210000$c2FsdA$aGFzaA"
	cfg.Web.Auth.Token = "super-secret-token"
	cfg.Router.Keenetic.Password = "keenetic-secret"

	out := Public(cfg)
	web, _ := out["web"].(map[string]any)
	auth, _ := web["auth"].(map[string]any)
	if auth["passwordHash"] != "***" {
		t.Errorf("passwordHash = %v, want ***", auth["passwordHash"])
	}
	if auth["token"] != "***" {
		t.Errorf("token = %v, want ***", auth["token"])
	}
	if auth["passwordSet"] != true {
		t.Errorf("passwordSet = %v, want true", auth["passwordSet"])
	}
	router, _ := out["router"].(map[string]any)
	keenetic, _ := router["keenetic"].(map[string]any)
	if keenetic["password"] != "***" {
		t.Errorf("keenetic.password = %v, want ***", keenetic["password"])
	}

	// The source config keeps the real values.
	if cfg.Web.Auth.PasswordHash == "***" || cfg.Web.Auth.Token != "super-secret-token" || cfg.Router.Keenetic.Password != "keenetic-secret" {
		t.Fatal("Public mutated the source configuration")
	}
	// The public copy must be JSON-serializable and contain no real secret.
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal public config: %v", err)
	}
	for _, secret := range []string{"super-secret-token", "keenetic-secret", "aGFzaA"} {
		if string(data) == "" || contains(string(data), secret) {
			t.Errorf("public config leaks %q", secret)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
