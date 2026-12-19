package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/app"
	"github.com/LubyRuffy/eino-swarm/internal/config"
	"github.com/LubyRuffy/eino-swarm/internal/remote"
	"github.com/LubyRuffy/eino-swarm/internal/server"
)

// Exercise the actual listener. A pending local TLS peer holds F1 until
// cancellation, so this test cannot open the system browser or reach a site.
func TestFOFAOneDesktopRoutesAndWork(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.FOFAOne = config.FOFAOneConfig{APIOrigin: "https://" + l.Addr().String(), WebOrigin: "https://login.example.org"}
	if err = cfg.Save(); err != nil {
		t.Fatal(err)
	}
	a, err := app.New(app.Options{DataDir: dir, Addr: "127.0.0.1:0", Mock: true, Mode: server.ModeEngine, Version: "test", NoAssets: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	base, err := a.Listen()
	if err != nil {
		t.Fatal(err)
	}
	if base != "http://"+a.Remote.One().LocalAddress() {
		t.Fatal("actual port not recorded")
	}
	go func() { _ = a.Serve() }()
	client := &http.Client{Timeout: 4 * time.Second}
	call := func(method, path, body string, status int, headers ...string) string {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		for i := 0; i < len(headers); i += 2 {
			if headers[i] == "Host" {
				r.Host = headers[i+1]
			} else {
				r.Header.Set(headers[i], headers[i+1])
			}
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s returned %d, want %d: %.180s", method, strings.Split(path, "?")[0], res.StatusCode, status, b)
		}
		if strings.HasPrefix(path, remote.OneCallbackPath) && (res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" || strings.Contains(string(b), "test-marker")) {
			t.Fatal("unsafe callback response")
		}
		if res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("unexpected cross-origin access")
		}
		return string(b)
	}
	status := func(raw string) remote.Status {
		var s remote.Status
		if json.Unmarshal([]byte(raw), &s) != nil || s.Login == nil || !config.OneOpaque(s.SessionRevision) || strings.Contains(raw, "session_token") || strings.Contains(raw, "code_verifier") {
			t.Fatal("invalid status or leaked credential")
		}
		return s
	}
	const account = "/api/remote"
	const login = account + "/login"
	start := status(call("GET", account+"/status", "", 200))
	if start.Login.State != "signed_out" || !start.LoginAvailable || start.CanStartAgent {
		t.Fatal("incorrect startup")
	}
	call("GET", account+"/status?refresh_access=1", "", 401)
	const retryModels = account + "/fofa-one/models/retry"
	call("POST", retryModels, `{}`, 401)
	call("POST", retryModels, `{"host_token":"unexpected"}`, 400)
	call("POST", retryModels, `{}`, 403, "Host", "untrusted.example")
	call("POST", retryModels, `{}`, 403, "X-Forwarded-For", "127.0.0.1")
	call("POST", retryModels+"?force=1", `{}`, 400)
	call("GET", account+"/status", "", 403, "Host", "untrusted.example")
	call("POST", login, `{"open_browser":true}`, 403, "X-Forwarded-For", "127.0.0.1")
	call("DELETE", login, "", 403, "X-Forwarded-For", "127.0.0.1")
	call("POST", account+"/logout", "{}", 403, "X-Forwarded-For", "127.0.0.1")
	call("POST", login, `{"open_browser":true}`, 403, "Origin", "https://external.example")
	call("POST", login, `{"open_browser":true,"uid":1}`, 400)
	call("POST", login, `{"open_browser":true,"retry":true}{}`, 400)
	call("POST", login, `{"open_browser":true,"new_device":true,"confirmed":true}`, 400)
	if s := status(call("POST", login, `{"open_browser":true,"enable_account":true,"retry":true}`, 202)); s.Login.State != "starting" {
		t.Fatal("login not asynchronous")
	}
	callback := remote.OneCallbackPath + "?code=test-marker&state=" + url.QueryEscape(strings.Repeat("A", 43))
	call("GET", callback, "", 400)
	call("GET", callback+"&state=two", "", 400)
	call("GET", callback+"&redirect=other", "", 400)
	call("GET", callback, "", 403, "Host", "example.org")
	call("GET", callback, "", 403, "X-Forwarded-For", "127.0.0.1")
	call("GET", remote.OneCallbackPath+"?code="+strings.Repeat("A", 43)+"&state="+strings.Repeat("A", 43), "", 409)
	if s := status(call("DELETE", login+"?dismiss=1", "", 200)); s.Login.State != "signed_out" {
		t.Fatal("pending launch was retained")
	}
	call("DELETE", login, "", 200)
	for _, sub := range []string{"/codes", "/verify"} {
		path := account + "/fofa-one/phone" + sub
		call("POST", path, `{"session_revision":"stale"}`, 409)
		call("POST", path, `{"uid":17}`, 400)
		call("POST", path, `{} {}`, 400)
		call("POST", path, `{}`, 403, "Origin", "https://foreign.example")
		call("POST", path, `{}`, 403, "X-Forwarded-For", "127.0.0.1")
	}
	call("POST", account+"/logout", `{"remote":true}`, 400)
	if s := status(call("POST", account+"/logout", "{}", 200)); s.Login.State != "signed_out" || s.SessionRevision == start.SessionRevision {
		t.Fatal("logout retained stale state")
	}
	var result struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if json.Unmarshal([]byte(call("POST", "/api/threads", "{}", 201)), &result) != nil || result.Thread.ID == "" {
		t.Fatal("missing draft")
	}
	thread := "/api/threads/" + result.Thread.ID
	call("POST", thread+"/turns", `{"text":"test"}`, 403, "X-Forwarded-For", "127.0.0.1")
	for _, op := range []struct{ path, body string }{
		{"/turns", `{"text":"test"}`}, {"/continue", `{"continue":true}`}, {"/retry", `{"turn_id":"dummy"}`},
		{"/followups", `{"text":"test"}`}, {"/answers", "{}"}, {"/plan/implement", "{}"}, {"/preempt", "{}"},
		{"/review", "{}"}, {"/compact", "{}"}, {"/side-chat", "{}"}, {"/translation", "{}"}, {"/decision", "{}"},
	} {
		if got := call("POST", thread+op.path, op.body, 401); !strings.Contains(got, "login_required") {
			t.Fatalf("unrelated rejection for %s", op.path)
		}
	}
	call("POST", "/api/audio/transcriptions", "{}", 401)
	call("POST", "/api/audio/speech", "{}", 401)
	call("POST", "/api/schedules/missing/run", "{}", 401)
	call("PATCH", "/api/schedules/missing", `{"status":"active"}`, 401)
	call("GET", thread, "", 200)
	call("GET", thread+"/turns", "", 200)
}
