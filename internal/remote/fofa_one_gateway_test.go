package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/provider"
	"github.com/cloudwego/eino/schema"
)

func TestFOFAOneGatewayAccountProof(t *testing.T) {
	const issuer = "https://accounts.example.org"
	for _, tc := range []struct {
		name string
		uid  string
		want bool
	}{
		{"other", "17", true}, {"other", "18", false}, {"other", "null", false},
		{"other", `"17"`, true}, {"other", "", false}, {"nosec_unrelated_abcd", "", false},
	} {
		if oneUserMatches(issuer, 17, tc.name, json.RawMessage(tc.uid)) != tc.want {
			t.Errorf("unexpected match for %s / %s", tc.name, tc.uid)
		}
	}
}

const testIssuer = "https://accounts.example.org"

type desktopFixture struct {
	e                                    *oneEndpoint
	g                                    *accountGateway
	mu                                   sync.Mutex
	token, proof, hostKey, subject, mode string
	starts, polls, releases              int
	opens                                atomic.Int32
}

func newOneDesktopFixture(t *testing.T) *desktopFixture {
	d := &desktopFixture{e: newOneEndpoint(t), g: newAccountGateway(t), subject: "17"}
	d.e.cfg.Remote.HubURL = d.g.server.URL
	d.e.cfg.FOFAOne.GatewayIssuer = testIssuer
	d.g.extra = d.serve
	d.g.bootstrap = d.bootstrap
	return d
}

func (d *desktopFixture) set(mode string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mode = mode
}
func (d *desktopFixture) counts() (int, int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.starts, d.polls, d.releases
}

func (d *desktopFixture) account(t *testing.T) *OneAccount {
	models := NewAccountModels(d.e.cfg, provider.New(d.e.cfg), nil)
	o := newOneAccount(d.e.cfg.Snapshot(), models)
	o.api.http.Transport = d.e.server.Client().Transport
	o.EnableDesktopGateway(func(link string) error {
		if !strings.HasPrefix(link, d.g.server.URL+desktopVerificationFixturePath+"?desktop_code=") {
			t.Error("unexpected authorization destination")
		}
		d.opens.Add(1)
		return nil
	}, "test")
	o.resolver.(*oneDesktopGateway).wait = func(ctx context.Context, delay time.Duration) error {
		if delay < loginInterval {
			t.Error("did not respect poll delay")
		}
		return waitLogin(ctx, 5*time.Millisecond)
	}
	models.Start()
	o.BindListener(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 52134})
	t.Cleanup(func() { o.stop(); models.Stop() })
	return o
}

func (d *desktopFixture) serve(w http.ResponseWriter, r *http.Request) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	respond := func(status int, data any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	switch r.URL.Path {
	case "/client/models/v1/capabilities":
		switch d.mode {
		case "missing_capabilities":
			respond(200, map[string]any{})
		case "capabilities_expired":
			w.WriteHeader(401)
		case "chat_disabled":
			disabled := &provider.SourceCapabilities{Authorized: true, Available: true}
			respond(200, provider.ClientCapabilities{Version: 1, ModelRolesVersion: 3, Sources: map[string]*provider.SourceCapabilities{"preset": disabled, "gateway": disabled}})
		default:
			return false
		}
	case desktopAuthPrefix + "start":
		d.starts++
		var req loginStartRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.PublicKey == "" || req.Challenge == "" || !tokenShape(req.Candidate) || req.Previous != "" || req.PublicKey == d.hostKey || req.Candidate == d.token {
			d.e.t.Error("missing or reused candidate")
		}
		d.token, d.proof, d.hostKey = req.Candidate, req.Challenge, req.PublicKey
		if d.mode == "conflict" {
			w.WriteHeader(409)
			return true
		}
		uri := d.g.server.URL + desktopVerificationFixturePath + "?desktop_code=ABCD-EFGH"
		if d.mode == "unsafe" {
			uri = "https://unexpected.example.org/login?desktop_code=ABCD-EFGH"
		}
		respond(201, loginStartResponse{DeviceCode: strings.Repeat("q", 48), UserCode: "ABCD-EFGH", VerificationURI: uri, Interval: 5, ExpiresAt: time.Now().Add(time.Minute)})
	case desktopAuthPrefix + "poll":
		d.polls++
		var in map[string]string
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["device_code"] != strings.Repeat("q", 48) || pkceChallenge(in["code_verifier"]) != d.proof {
			d.e.t.Error("bad ownership proof")
		}
		switch d.mode {
		case "authorization_pending", "expired", "access_denied", "account_rejected", "account_pending":
			respond(200, map[string]string{"status": d.mode})
			return true
		case "retry":
			d.mode = ""
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return true
		}
		subject := d.subject
		if d.mode == "foreign" {
			subject = "900"
		}
		id := sha256.Sum256([]byte("nosec\x00" + testIssuer + "\x00" + subject))
		respond(200, map[string]any{"status": "authorized", "host_id": strings.Repeat("a", 32), "user": map[string]any{"id": strings.Repeat("b", 32), "username": "nosec_member_" + hex.EncodeToString(id[:8])}})
	case desktopAuthPrefix + "logout":
		d.releases++
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			d.e.t.Error("missing cleanup token")
		}
		respond(200, map[string]bool{"logged_out": true})
	default:
		return false
	}
	return true
}
func (d *desktopFixture) bootstrap(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+d.token {
		d.e.t.Error("unexpected bootstrap credential")
	}
	if d.mode == "invalid" {
		w.WriteHeader(401)
		return
	}
	if d.mode == "offline" {
		w.WriteHeader(503)
		return
	}
	subject, _ := strconv.Atoi(d.subject)
	if d.mode == "wrong_owner" {
		subject++
	}
	api := d.g.server.URL + "/client/desktop/v1"
	if d.mode == "unbilled" {
		api = d.g.server.URL + "/client/models/v1/gateway"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
		"user":    map[string]any{"id": strings.Repeat("b", 32), "cas_uid": subject},
		"host_id": strings.Repeat("a", 32),
		"models":  map[string]any{"source_id": accountModelsSourceID, "source_kind": "gateway", "execution": "desktop", "api_base_url": api, "catalog_url": api + "/models", "api_access_enabled": d.mode != "no_key"},
	}})
}

func (d *desktopFixture) granted() {
	d.e.setAccess(OneAccess{State: OneGranted, Verified: true, Allowed: true})
}

func TestFOFAOneDesktopLoginRecoverRevoke(t *testing.T) {
	d := newOneDesktopFixture(t)
	o := d.account(t)
	s := loginOne(t, o)
	if s.Gateway.State != "blocked" || o.RetryModels(t.Context(), s.SessionRevision) == nil || d.opens.Load() != 0 {
		t.Fatal("phone gate")
	}
	d.set("retry")
	if _, f := o.Verify(t.Context(), s.SessionRevision, d.e.verification()); f != nil {
		t.Fatal(f)
	}
	waitOne(t, func() bool { return o.status().CanStartAgent })
	stored, err := d.e.cfg.ReadOneSession()
	if err != nil || stored.Gateway == nil || stored.Gateway.Token == stored.Token || o.Admit(t.Context()) != nil {
		t.Fatal("durable model identity")
	}
	raw, _ := json.Marshal(o.status())
	if strings.Contains(string(raw), stored.Gateway.Token) || strings.Contains(string(raw), stored.Token) || strings.Contains(string(raw), "code_verifier") {
		t.Fatal("secret in status")
	}
	if n, p, _ := d.counts(); n != 1 || p != 2 || d.opens.Load() != 1 {
		t.Fatal("unexpected attempts")
	}
	o.stop()
	o.models.Stop()
	second := d.account(t)
	waitOne(t, func() bool { return second.status().CanStartAgent })
	if d.opens.Load() != 1 || !second.AdmitScheduled() {
		t.Fatal("reopened browser on recovery")
	}
	d.e.setAccess(OneAccess{State: OneDenied, Verified: true})
	if f := second.Admit(t.Context()); f == nil || second.status().CanStartAgent || second.models.pool.AccountSourceID() != "" {
		t.Fatal("revocation")
	}
	after, _ := d.e.cfg.ReadOneSession()
	if after.Gateway != nil || after.Token != stored.Token {
		t.Fatal("revocation did not isolate credentials")
	}
	waitOne(t, func() bool { _, _, n := d.counts(); return n == 1 })
}

func TestFOFAOneDesktopErrorsAndRecovery(t *testing.T) {
	for _, tc := range []struct{ mode, state, reason string }{
		{"foreign", "error", "account_mismatch"}, {"unsafe", "error", "unsafe_response"}, {"expired", "error", "expired"},
		{"missing_capabilities", "error", AccountReasonUnsupported}, {"capabilities_expired", "authorization_required", AccountReasonRejected},
		{"chat_disabled", "no_access", AccountReasonNoModels},
		{"access_denied", "error", "access_denied"}, {"account_rejected", "error", "account_rejected"}, {"conflict", "error", "device_conflict"},
		{"wrong_owner", "error", "account_mismatch"}, {"unbilled", "error", AccountReasonUnsafe},
		{"no_key", "no_access", "model_access_unavailable"}, {"invalid", "authorization_required", AccountReasonRejected}, {"offline", "error", AccountReasonGateway},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			d := newOneDesktopFixture(t)
			d.granted()
			d.set(tc.mode)
			o := d.account(t)
			s := loginOne(t, o)
			waitOne(t, func() bool {
				g := o.status().Gateway
				return g != nil && g.State == tc.state && g.ErrorCode == tc.reason
			})
			if o.status().CanStartAgent || o.status().ModelReady {
				t.Fatal("unsafe model ready")
			}
			if tc.mode == "unsafe" && d.opens.Load() != 0 {
				t.Fatal("untrusted browser launch")
			}
			if tc.mode == "foreign" || tc.mode == "unsafe" || tc.mode == "conflict" {
				for _, path := range d.g.seen() {
					if strings.HasPrefix(path, desktopModelsPrefix) {
						t.Fatal("sent foreign credential")
					}
				}
			}
			if f := o.RetryModels(t.Context(), oneRandom()); f == nil || f.Code != "one_stale" {
				t.Fatal("stale retry")
			}
			d.set("")
			if f := o.RetryModels(t.Context(), s.SessionRevision); f != nil {
				t.Fatal(f)
			}
			waitOne(t, func() bool { return o.status().CanStartAgent })
			if n, _, _ := d.counts(); tc.mode == "offline" && n != 1 {
				t.Fatal("new registration on transient error")
			}
			if f := o.Logout(); f != nil {
				t.Fatal(f)
			}
			saved, err := d.e.cfg.ReadOneSession()
			if err != nil || saved.Token != "" || saved.Gateway != nil || o.status().CanStartAgent {
				t.Fatal("logout retained identity")
			}
		})
	}
}

func TestFOFAOneDesktopCancelSwitch(t *testing.T) {
	d := newOneDesktopFixture(t)
	d.granted()
	d.set("account_pending")
	o := d.account(t)
	s := loginOne(t, o)
	waitOne(t, func() bool { return o.status().Gateway.State == "account_pending" })
	for i := 0; i < 4; i++ {
		if f := o.RetryModels(t.Context(), s.SessionRevision); f != nil {
			t.Fatal(f)
		}
	}
	if d.opens.Load() != 1 {
		t.Fatal("duplicate browser")
	}
	if f := o.Logout(); f != nil {
		t.Fatal(f)
	}
	waitOne(t, func() bool { _, _, n := d.counts(); return n == 1 })
	d.e.mu.Lock()
	d.e.uid = 22
	d.e.mu.Unlock()
	d.mu.Lock()
	d.subject = "22"
	d.mode = ""
	d.mu.Unlock()
	next := loginOne(t, o)
	waitOne(t, func() bool { return o.status().CanStartAgent })
	if next.SessionRevision == s.SessionRevision || d.opens.Load() != 2 || o.status().Login.CASUID != 22 {
		t.Fatal("switch not isolated")
	}
	if f := o.RetryModels(t.Context(), s.SessionRevision); f == nil || f.Code != "one_stale" {
		t.Fatal("accepted another user's retry")
	}
	if f := o.Logout(); f != nil {
		t.Fatal(f)
	}
}

func TestFOFAOneDesktopMustStillHaveAccessAfterBrowser(t *testing.T) {
	d := newOneDesktopFixture(t)
	d.granted()
	d.set("authorization_pending")
	o := d.account(t)
	s := loginOne(t, o)
	waitOne(t, func() bool { _, n, _ := d.counts(); return n > 0 })
	d.e.setAccess(OneAccess{State: OneDenied, Verified: true})
	d.set("")
	waitOne(t, func() bool { _, _, n := d.counts(); return n == 1 })
	got, err := d.e.cfg.ReadOneSession()
	if err != nil || got.Gateway != nil || o.status().Gateway.State != "blocked" || o.status().CanStartAgent {
		t.Fatal("gateway approved after invitation removed")
	}
	for _, p := range d.g.seen() {
		if strings.HasPrefix(p, desktopModelsPrefix) {
			t.Fatal("model request after revocation")
		}
	}
	if f := o.RetryModels(t.Context(), s.SessionRevision); f == nil || f.Status != 403 {
		t.Fatal("retry after revocation")
	}
}

func TestFOFAOneDesktopRevocationStopsCatalog(t *testing.T) {
	d := newOneDesktopFixture(t)
	d.granted()
	started, cancelled := make(chan struct{}), make(chan struct{})
	d.g.catalog = func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(6 * time.Second):
			t.Error("old catalog still in flight")
		}
	}
	o := d.account(t)
	loginOne(t, o)
	awaitOne(t, started)
	if o.status().Gateway.State != "loading" || o.status().CanStartAgent {
		t.Fatal("premature readiness")
	}
	d.e.setAccess(OneAccess{State: OnePhoneRequired, Allowed: true})
	if f := o.Refresh(t.Context()); f != nil {
		t.Fatal(f)
	}
	awaitOne(t, cancelled)
	if o.status().CanStartAgent || o.models.pool.AccountSourceID() != "" {
		t.Fatal("model remained usable")
	}
}

func TestFOFAOneDesktopRetryWithoutAutoOpeningBrowser(t *testing.T) {
	d := newOneDesktopFixture(t)
	d.granted()
	d.e.once("/access", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	o := d.account(t)
	s := loginOne(t, o)
	if s.Gateway.State != "blocked" || o.Refresh(t.Context()) != nil || o.status().Gateway.State != "authorization_required" || d.opens.Load() != 0 {
		t.Fatal("background access check launched a browser")
	}
	d.set("authorization_pending")
	o.resolver.(*oneDesktopGateway).open = func(string) error { return context.Canceled }
	if f := o.RetryModels(t.Context(), s.SessionRevision); f != nil {
		t.Fatal(f)
	}
	waitOne(t, func() bool { _, n, _ := d.counts(); return n > 0 })
	g := o.status().Gateway
	if g.ErrorCode != "browser_unavailable" || g.VerificationURI == "" || g.UserCode == "" {
		t.Fatal("no manual authorization link")
	}
	d.set("")
	waitOne(t, func() bool { return o.status().CanStartAgent })
	if o.status().Gateway.VerificationURI != "" {
		t.Fatal("link remained after authorization")
	}
}

func TestFOFAOneDesktopNoCatalogAndRecovery(t *testing.T) {
	d := newOneDesktopFixture(t)
	d.granted()
	normal := d.g.catalog
	var empty atomic.Bool
	empty.Store(true)
	d.g.catalog = func(w http.ResponseWriter, r *http.Request) {
		if empty.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []string{}})
			return
		}
		normal(w, r)
	}
	o := d.account(t)
	s := loginOne(t, o)
	waitOne(t, func() bool { return o.status().Gateway.State == "no_access" })
	if o.status().Gateway.ErrorCode != AccountReasonNoModels || o.status().ModelReady {
		t.Fatal("empty catalog")
	}
	empty.Store(false)
	if f := o.RetryModels(t.Context(), s.SessionRevision); f != nil {
		t.Fatal(f)
	}
	waitOne(t, func() bool { return o.status().CanStartAgent })
	if d.opens.Load() != 1 {
		t.Fatal("empty catalog forced a new authorization")
	}
}

func TestFOFAOneDesktopInferenceAndCachedClient(t *testing.T) {
	d := newOneDesktopFixture(t)
	d.granted()
	var calls atomic.Int32
	d.g.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != desktopModelsPrefix+"responses" {
			return d.serve(w, r)
		}
		calls.Add(1)
		d.mu.Lock()
		expected := "Bearer " + d.token
		d.mu.Unlock()
		if r.Header.Get("Authorization") != expected || r.Method != http.MethodPost {
			t.Error("inference used a different login")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"r","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ack"}]}]}`)
		return true
	}
	o := d.account(t)
	loginOne(t, o)
	waitOne(t, func() bool { return o.status().CanStartAgent })
	pool := o.models.pool
	if !pool.OfficialOnly() || pool.DefaultProviderID() != accountModelsSourceID || o.Admit(t.Context()) != nil {
		t.Fatal("incorrect default")
	}
	m, err := pool.Get(t.Context(), accountModelsSourceID, "server-model")
	if err != nil {
		t.Fatal(err)
	}
	input := []*schema.Message{schema.UserMessage("test")}
	if result, err := m.Generate(t.Context(), input); err != nil || result == nil || result.Content != "ack" || calls.Load() != 1 {
		t.Fatalf("desktop response failed %v", err)
	}
	d.set("offline")
	if o.models.Refresh(t.Context()).State == AccountReady || o.status().CanStartAgent {
		t.Fatal("offline catalog still allowed a new turn")
	}
	d.set("")
	if f := o.RetryModels(t.Context(), o.status().SessionRevision); f != nil {
		t.Fatal(f)
	}
	waitOne(t, func() bool { return o.status().CanStartAgent })
	if err := o.Logout(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Generate(t.Context(), input); err == nil || calls.Load() != 1 {
		t.Fatal("cached client called gateway after logout")
	}
}

func TestFOFAOneDesktopRejectsNonChatCatalog(t *testing.T) {
	d := newOneDesktopFixture(t)
	d.granted()
	d.g.catalog = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"embed","model_type":"embedding"}]}`)
	}
	o := d.account(t)
	loginOne(t, o)
	waitOne(t, func() bool { return o.status().Gateway.State == "no_access" })
	if o.status().CanStartAgent || o.status().Gateway.ErrorCode != AccountReasonNoModels {
		t.Fatal("embedding granted a conversation")
	}
}
