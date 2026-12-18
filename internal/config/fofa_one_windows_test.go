package config

import (
	"bytes"
	"encoding/base64"
	"testing"
	"time"
)

func TestFOFAOneWindowsSessionNeedsPrivateACL(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.FOFAOne = FOFAOneConfig{APIOrigin: "https://api.example.org", WebOrigin: "https://login.example.org"}
	key := func(b byte) string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }
	s := OneSession{Token: key(1), Revision: key(2), APIOrigin: cfg.FOFAOne.APIOrigin, ExpiresAt: time.Now().UTC().Add(time.Hour), CASUID: 17}
	if err := cfg.WriteOneSession(s); err != nil {
		t.Fatal(err)
	}
	current := remoteTestWindowsSID(t)
	path := cfg.oneSessionPath()
	safe := remoteTestWindowsPrivateSDDL(current)
	t.Cleanup(func() { remoteTestWindowsACL(t, path, safe) })
	for _, principal := range []string{"WD", "BU", "AU"} {
		remoteTestWindowsACL(t, path, "O:"+current.String()+"D:P(A;;FA;;;"+current.String()+")(A;;FR;;;"+principal+")")
		if got, err := cfg.ReadOneSession(); err == nil || got.Token != "" {
			t.Fatal("shared desktop session was readable")
		}
	}
	remoteTestWindowsACL(t, path, safe)
	if got, err := cfg.ReadOneSession(); err != nil || got != s {
		t.Fatalf("private session was not restored: %v", err)
	}
}
