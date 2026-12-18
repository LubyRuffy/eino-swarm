package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFOFAOnePrivateSessionRequiresOwnedStorage(t *testing.T) {
	var cfg Config
	if _, err := cfg.ReadOneSession(); err == nil || cfg.RemoveOneSession() == nil || OneOpaque("short") {
		t.Fatal("missing storage or malformed proof accepted")
	}
	cfg.dataDir = t.TempDir()
	if got, err := cfg.ReadOneSession(); err != nil || got.Token != "" || cfg.RemoveOneSession() != nil {
		t.Fatal("unexpected session before first login")
	}
	if err := os.WriteFile(cfg.RemoteDir(), []byte("regular file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.ReadOneSession(); err == nil || cfg.RemoveOneSession() == nil {
		t.Fatal("credential directory must not be a file")
	}
	cfg.dataDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.RemoteDir(), OneSessionFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RemoveOneSession(); err == nil {
		t.Fatal("logout removed a directory")
	}
}

func TestFOFAOneInstallationAndSession(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FOFAOne.Enabled() {
		t.Fatal("opt-in required")
	}
	before, _ := os.ReadFile(cfg.Path())
	if bytes.Contains(before, []byte("fofa_one")) {
		t.Fatal("default file changed")
	}
	site := "https://login.example.org"
	for _, bad := range []string{"", "http://localhost", "https://a.example.org/page", "https://user@a.example.org", "https://a.example.org?", "https://a.example.org#", "https://:80", "https://api.example.org:99999"} {
		cfg.FOFAOne = FOFAOneConfig{APIOrigin: bad, WebOrigin: site}
		if err := cfg.Save(); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	cfg.FOFAOne = FOFAOneConfig{APIOrigin: "https://api.example.org", WebOrigin: site}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(cfg.dataDir)
	if err != nil || !cfg.FOFAOne.Enabled() {
		t.Fatalf("load: %v", err)
	}
	if err := cfg.Update(func(n *Config) error { n.FOFAOne.WebOrigin = "https://redirect.example.org"; return nil }); err == nil {
		t.Fatal("live origin change")
	}
	if err := cfg.Update(func(n *Config) error { n.Product.Mode = ProductModeLocal; return nil }); err == nil {
		t.Fatal("policy bypass")
	}
	if err := cfg.Update(func(n *Config) error { n.Remote.AuthMode = RemoteAuthIndependent; return nil }); err == nil {
		t.Fatal("auth bypass")
	}
	if err := cfg.writeRemoteCredential(RemoteCredential{Token: "legacy", Schema: 1, Authorized: true, Origin: cfg.Remote.HubURL, HostID: "host", UserID: "uid"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := cfg.ReadRemoteCredential(); got.Token != "" {
		t.Fatal("legacy token available")
	}
	if got, err := cfg.ReadOneSession(); err != nil || got.Token != "" {
		t.Fatalf("empty session: %v", err)
	}
	s := OneSession{Token: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)), Revision: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)), ExpiresAt: time.Now().UTC().Add(time.Hour), CASUID: 17, Username: "account", APIOrigin: cfg.FOFAOne.APIOrigin}
	oversize := s
	oversize.Username = strings.Repeat("a", 16<<10)
	if err := cfg.WriteOneSession(oversize); err == nil {
		t.Fatal("unreadable record was saved")
	}
	if err := cfg.WriteOneSession(s); err != nil {
		t.Fatal(err)
	}
	if got, err := cfg.ReadOneSession(); err != nil || got != s {
		t.Fatalf("restore: %v", err)
	}
	public, _ := json.Marshal(cfg)
	yml, _ := os.ReadFile(cfg.Path())
	if strings.Contains(string(public)+string(yml), s.Token) {
		t.Fatal("session leaked")
	}
	other := cfg.Snapshot()
	other.FOFAOne.APIOrigin = site
	if err := cfg.Replace(other); err == nil {
		t.Fatal("a live config replacement silently discarded new account origins")
	}
	if got, _ := other.ReadOneSession(); got.Token != "" {
		t.Fatal("foreign origin")
	}
	s.ExpiresAt = time.Now().Add(-time.Hour)
	if err := cfg.WriteOneSession(s); err == nil {
		t.Fatal("expired session persisted")
	}
	if err := cfg.RemoveOneSession(); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RemoveOneSession(); err != nil {
		t.Fatal(err)
	}
	if got, err := cfg.ReadOneSession(); err != nil || got.Token != "" {
		t.Fatal("logout")
	}
	if got, _ := os.ReadFile(cfg.remoteTokenPath()); !bytes.Contains(got, []byte("legacy")) {
		t.Fatal("removed unrelated gateway record")
	}
}
