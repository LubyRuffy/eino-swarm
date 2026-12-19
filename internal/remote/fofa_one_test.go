package remote

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
	"github.com/LubyRuffy/eino-swarm/internal/provider"
)

func TestFOFAOneStatusFlagsOnlyForDesktopAccounts(t *testing.T) {
	for _, one := range []*OneStatus{nil, {SessionRevision: oneRandom()}} {
		raw, err := json.Marshal(Status{OneStatus: one})
		if err != nil {
			t.Fatal(err)
		}
		var status map[string]any
		if err := json.Unmarshal(raw, &status); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"model_ready", "can_start_agent"} {
			v, present := status[key]
			if present != (one != nil) || (present && v != false) {
				t.Fatalf("unexpected %s in %s", key, raw)
			}
		}
	}
}

type oneStart struct {
	State     string `json:"state"`
	Challenge string `json:"code_challenge"`
	Port      int    `json:"loopback_port"`
}

type oneEndpoint struct {
	t               *testing.T
	server          *httptest.Server
	cfg             *config.Config
	mu              sync.Mutex
	applications    map[string]oneStart
	next            map[string]func(http.ResponseWriter, *http.Request)
	calls           map[string]int
	uid             int
	access          OneAccess
	sessions        map[string]int
	challenge, code string
	badURI          bool
}

func newOneEndpoint(t *testing.T) *oneEndpoint {
	e := &oneEndpoint{t: t, applications: make(map[string]oneStart), next: make(map[string]func(http.ResponseWriter, *http.Request)), calls: make(map[string]int), uid: 17, access: OneAccess{State: OnePhoneRequired, Allowed: true}, sessions: make(map[string]int), challenge: oneRandom(), code: "012345"}
	e.server = httptest.NewTLSServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.server.Close)
	cfg, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.FOFAOne = config.FOFAOneConfig{APIOrigin: e.server.URL, WebOrigin: "https://login.example.org"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	e.cfg = cfg
	return e
}

func (e *oneEndpoint) account(models *AccountModels) *OneAccount {
	o := newOneAccount(e.cfg.Snapshot(), models)
	o.api.http.Transport = e.server.Client().Transport
	o.BindListener(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 52134})
	e.t.Cleanup(o.stop)
	return o
}

func (e *oneEndpoint) times(path string) int { e.mu.Lock(); defer e.mu.Unlock(); return e.calls[path] }
func (e *oneEndpoint) once(path string, h func(http.ResponseWriter, *http.Request)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.next[path] = h
}
func (e *oneEndpoint) setAccess(access OneAccess) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.access = access
}

func oneReply(w http.ResponseWriter, status, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": "sensitive upstream text", "data": v})
}
func (e *oneEndpoint) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, oneAPI)
	if path == r.URL.Path || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" {
		e.t.Error("unexpected destination or cookies")
	}
	e.mu.Lock()
	e.calls[path]++
	h := e.next[path]
	delete(e.next, path)
	e.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	body := json.NewDecoder(r.Body)
	body.DisallowUnknownFields()
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(path, "/desktop/") {
		if r.Method != "POST" || auth != "" {
			e.t.Error("credential on public request")
		}
	} else if !strings.HasPrefix(auth, "Bearer ") || e.sessions[strings.TrimPrefix(auth, "Bearer ")] == 0 || len(r.Header.Values("Authorization")) != 1 {
		e.t.Error("missing or wrong account session")
		oneReply(w, 401, -23, nil)
		return
	}
	switch path {
	case "/desktop/session":
		var in oneStart
		if body.Decode(&in) != nil || !config.OneOpaque(in.State) || !config.OneOpaque(in.Challenge) || in.Port != 52134 {
			e.t.Error("invalid proof registration")
		}
		id := oneRandom()
		e.applications[id] = in
		link := e.cfg.FOFAOne.WebOrigin + "/f_login?login_redirect_url=" + url.QueryEscape("/api/v1/fofa-one/desktop/callback/"+id)
		if e.badURI {
			link += "&next=other"
		}
		oneReply(w, 200, 0, oneApplication{ID: id, URI: link, ExpiresIn: 300})
	case "/desktop/exchange":
		var in struct {
			ID       string `json:"login_id"`
			Code     string `json:"code"`
			Verifier string `json:"code_verifier"`
		}
		if body.Decode(&in) != nil || !config.OneOpaque(in.Code) {
			e.t.Error("bad exchange")
		}
		d := sha256.Sum256([]byte(in.Verifier))
		if e.applications[in.ID].Challenge != base64.RawURLEncoding.EncodeToString(d[:]) {
			e.t.Error("proof mismatch")
		}
		token := oneRandom()
		e.sessions[token] = e.uid
		oneReply(w, 200, 0, map[string]any{"session_token": token, "expires_at": time.Now().UTC().Add(time.Hour), "user": map[string]any{"cas_uid": e.uid, "username": "account"}})
	case "/access":
		if r.Method != "GET" || r.ContentLength > 0 {
			e.t.Error("invalid access request")
		}
		oneReply(w, 200, 0, e.access)
	case "/phone/codes":
		var number OnePhone
		if body.Decode(&number) != nil || number != onePhoneForTest() {
			e.t.Error("unexpected SMS fields")
		}
		oneReply(w, 200, 0, OneChallenge{e.challenge, 180, 60})
	case "/phone/verify":
		var req OneVerification
		if body.Decode(&req) != nil || req.OnePhone != onePhoneForTest() {
			e.t.Error("unexpected verification fields")
		}
		if req.Code != e.code || req.ChallengeID != e.challenge {
			oneReply(w, 400, 86001, nil)
			return
		}
		e.access = OneAccess{State: OneGranted, Verified: true, Allowed: true}
		oneReply(w, 200, 0, e.access)
	default:
		e.t.Error("unexpected route")
		http.NotFound(w, r)
	}
}

func onePhoneForTest() OnePhone { return OnePhone{DialCode: "+86", Phone: "15400000001"} }
func (e *oneEndpoint) verification() OneVerification {
	return OneVerification{OnePhone: onePhoneForTest(), Code: e.code, ChallengeID: e.challenge}
}

func waitOne(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for account transition")
}

func pendingOne(t *testing.T, o *OneAccount, retry bool) (state, verifier string) {
	t.Helper()
	done := make(chan struct{}, 1)
	if f := o.Begin(retry, func(string) error { done <- struct{}{}; return nil }); f != nil {
		t.Fatal(f.Code)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("browser was not opened")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.attempt.state, o.attempt.verifier
}
func loginOne(t *testing.T, o *OneAccount) Status {
	t.Helper()
	state, _ := pendingOne(t, o, false)
	if f := o.Complete(t.Context(), state, oneRandom()); f != nil {
		t.Fatal(f.Code)
	}
	waitOne(t, func() bool { s := o.status(); return s.FOFAOneAccess != nil && s.FOFAOneAccess.State != OneChecking })
	return o.status()
}

func TestFOFAOneLoginRetryAndPrivateRestart(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	before := o.status()
	state, verifier := pendingOne(t, o, false)
	if f := o.Begin(false, nil); f != nil {
		t.Fatal(f.Code)
	}
	o.Cancel(true)
	if o.status().Login.State != "authorization_pending" || e.times("/desktop/session") != 1 {
		t.Fatal("dismissal invalidated a dispatched handoff")
	}
	if f := o.Complete(t.Context(), oneRandom(), oneRandom()); f == nil || f.Status != 409 {
		t.Fatal("foreign state")
	}
	fresh, _ := pendingOne(t, o, true)
	if f := o.Complete(t.Context(), state, oneRandom()); f == nil || e.times("/desktop/exchange") != 0 {
		t.Fatal("old attempt exchanged")
	}
	code := oneRandom()
	if f := o.Complete(t.Context(), fresh, code); f != nil {
		t.Fatal(f.Code)
	}
	if f := o.Complete(t.Context(), fresh, code); f == nil || e.times("/desktop/exchange") != 1 {
		t.Fatal("duplicate accepted")
	}
	waitOne(t, func() bool { return o.status().FOFAOneAccess.State == OnePhoneRequired })
	s := o.status()
	if s.Login.CASUID != 17 || s.Login.State != "authorized" || s.Login.VerificationURI != "" || s.CanStartAgent || s.SessionRevision == before.SessionRevision {
		t.Fatal("wrong login snapshot")
	}
	for range 15 {
		_ = o.status()
	}
	if e.times("/access") != 1 {
		t.Fatal("status polled the server")
	}
	stored, err := e.cfg.ReadOneSession()
	if err != nil || stored.Token == "" {
		t.Fatalf("private persistence: %v", err)
	}
	public, _ := json.Marshal(s)
	for _, value := range []string{state, fresh, code, verifier, stored.Token, e.challenge, e.code, onePhoneForTest().Phone, "sensitive upstream text"} {
		if strings.Contains(string(public), value) {
			t.Fatal("secret leaked to status")
		}
	}
	raw, _ := os.ReadFile(filepath.Join(e.cfg.RemoteDir(), "fofa-one-session.json"))
	var contents map[string]any
	if json.Unmarshal(raw, &contents) != nil || len(contents) != 6 {
		t.Fatal("wrong private fields")
	}
	o.Cancel(false)
	o.stop()
	restart := e.account(nil)
	waitOne(t, func() bool {
		s := restart.status()
		return s.FOFAOneAccess != nil && s.FOFAOneAccess.State == OnePhoneRequired
	})
	if restart.status().SessionRevision != s.SessionRevision || e.times("/access") != 2 {
		t.Fatal("restart did not recheck")
	}
	e.server.Close()
	if f := restart.Logout(); f != nil {
		t.Fatal(f.Code)
	}
	if f := restart.Logout(); f != nil {
		t.Fatal(f.Code)
	}
	if e.account(nil).status().Login.State != "signed_out" {
		t.Fatal("offline logout did not persist")
	}
}

func TestFOFAOnePhoneAndWorkAdmission(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	s := loginOne(t, o)
	rev := s.SessionRevision
	if _, f := o.SendCode(t.Context(), "stale", onePhoneForTest()); f == nil || f.Status != 409 {
		t.Fatal("stale request")
	}
	if _, f := o.SendCode(t.Context(), rev, OnePhone{"+1", "15400000001"}); f == nil || e.times("/phone/codes") != 0 {
		t.Fatal("invalid local input")
	}
	c, f := o.SendCode(t.Context(), rev, onePhoneForTest())
	if f != nil || c.ChallengeID != e.challenge || c.ResendAfter != 60 {
		t.Fatal("challenge")
	}
	e.once("/phone/codes", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "47")
		oneReply(w, 429, 86003, nil)
	})
	if _, f := o.SendCode(t.Context(), rev, onePhoneForTest()); f == nil || f.RetryAfter != 47 || strings.Contains(f.Message, "sensitive") {
		t.Fatal("retry mapping")
	}
	in := e.verification()
	in.Code = "999999"
	if _, f := o.Verify(t.Context(), rev, in); f == nil || f.Code != "one_code_incorrect" {
		t.Fatal("wrong code")
	}
	access, f := o.Verify(t.Context(), rev, e.verification())
	if f != nil || access.State != OneGranted || o.status().FOFAOneAccess.State != OneGranted || o.status().CanStartAgent {
		t.Fatal("binding is independent from models")
	}
	if _, f := o.Verify(t.Context(), rev, e.verification()); f == nil || e.times("/phone/verify") != 2 {
		t.Fatal("verified account tried to bind again")
	}
	if f := o.Admit(t.Context()); f == nil || f.Code != "one_model_pending" || e.times("/access") != 2 {
		t.Fatal("gateway reservation bypass")
	}
	e.setAccess(OneAccess{State: OneDenied, Verified: true})
	if f := o.Admit(t.Context()); f == nil || f.Code != "one_access_required" || o.status().FOFAOneAccess.State != OneDenied {
		t.Fatal("revocation ignored")
	}
	if _, f := o.SendCode(t.Context(), rev, onePhoneForTest()); f == nil || e.times("/phone/codes") != 2 {
		t.Fatal("revoked account sent SMS")
	}
}

func TestFOFAOneCancellationAndBrowserFailure(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	block := make(chan struct{})
	e.once("/desktop/session", func(w http.ResponseWriter, r *http.Request) {
		defer close(block)
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	var opened atomic.Int32
	if f := o.Begin(false, func(string) error { opened.Add(1); return nil }); f != nil {
		t.Fatal(f.Code)
	}
	waitOne(t, func() bool { return e.times("/desktop/session") == 1 })
	o.Cancel(true)
	<-block
	if opened.Load() != 0 || o.status().Login.State != "signed_out" {
		t.Fatal("opened after cancellation")
	}
	if f := o.Begin(false, func(string) error { return errors.New("sensitive details") }); f != nil {
		t.Fatal(f.Code)
	}
	waitOne(t, func() bool { return o.status().Login.VerificationURI != "" })
	if !strings.HasPrefix(o.status().Login.VerificationURI, e.cfg.FOFAOne.WebOrigin+"/f_login?") {
		t.Fatal("manual fallback")
	}
	o.Cancel(false)
	e.mu.Lock()
	e.badURI = true
	e.mu.Unlock()
	if f := o.Begin(false, func(string) error { opened.Add(1); return nil }); f != nil {
		t.Fatal(f.Code)
	}
	waitOne(t, func() bool { return o.status().Login.ErrorCode != "" })
	if opened.Load() != 0 || o.status().Login.VerificationURI != "" {
		t.Fatal("unexpected browser origin or query")
	}
}

type oneResolveFunc func(context.Context, OnePrincipal) (OneModelCredential, error)

func (fn oneResolveFunc) ResolveOneModel(ctx context.Context, p OnePrincipal) (OneModelCredential, error) {
	return fn(ctx, p)
}

func TestFOFAOneGatewayBindingAndRevocation(t *testing.T) {
	e := newOneEndpoint(t)
	g := newAccountGateway(t)
	e.cfg.Remote.HubURL = g.server.URL
	pool := provider.New(e.cfg)
	models := NewAccountModels(e.cfg, pool, nil)
	o := e.account(models)
	e.setAccess(OneAccess{State: OneGranted, Allowed: true, Verified: true})
	s := loginOne(t, o)
	if s.ModelReady || len(g.seen()) != 0 || o.AdmitScheduled() {
		t.Fatal("unconfigured adapter sent a request")
	}
	started := make(chan struct{})
	cancelled := make(chan struct{})
	o.SetModelResolver(oneResolveFunc(func(ctx context.Context, p OnePrincipal) (OneModelCredential, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return OneModelCredential{p, "too-late", time.Now().Add(time.Hour)}, nil
	}))
	awaitOne(t, started)
	var resolved atomic.Bool
	o.SetModelResolver(oneResolveFunc(func(ctx context.Context, p OnePrincipal) (OneModelCredential, error) {
		defer resolved.Store(true)
		p.CASUID++
		return OneModelCredential{p, accountModelsToken, time.Now().Add(time.Hour)}, nil
	}))
	awaitOne(t, cancelled)
	waitOne(t, func() bool { o.mu.Lock(); defer o.mu.Unlock(); return resolved.Load() && o.modelCancel == nil })
	if _, ok := models.identity(); ok {
		t.Fatal("foreign credential")
	}
	o.SetModelResolver(oneResolveFunc(func(ctx context.Context, p OnePrincipal) (OneModelCredential, error) {
		if p.CASUID != 17 || p.Revision != s.SessionRevision || p.GatewayOrigin != g.server.URL {
			t.Error("wrong principal")
		}
		return OneModelCredential{p, accountModelsToken, time.Now().Add(time.Hour)}, nil
	}))
	waitOne(t, func() bool { _, ok := models.identity(); return ok })
	if models.Refresh(t.Context()).State != AccountReady || !o.status().CanStartAgent || o.Admit(t.Context()) != nil {
		t.Fatal("model admission")
	}
	e.once("/access", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "45")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	if o.AdmitScheduled() || o.status().ModelReady || pool.AccountSourceID() != "" {
		t.Fatal("scheduled work retained models after a failed access check")
	}
	afterFailure := e.times("/access")
	if o.AdmitScheduled() || e.times("/access") != afterFailure {
		t.Fatal("scheduler ignored retry delay")
	}
	o.mu.Lock()
	retry := time.Until(o.scheduleRetry.until)
	o.scheduleRetry.until = time.Now().Add(-time.Second)
	o.mu.Unlock()
	if retry <= 30*time.Second || retry > 45*time.Second {
		t.Fatal("ignored server retry interval")
	}
	if o.AdmitScheduled() || e.times("/access") != afterFailure+1 {
		t.Fatal("a fresh grant must wait for the new catalog")
	}
	waitOne(t, func() bool { _, ok := models.identity(); return ok })
	if o.AdmitScheduled() || e.times("/access") != afterFailure+1 {
		t.Fatal("a credential alone must not trigger another access request")
	}
	if models.Refresh(t.Context()).State != AccountReady || !o.AdmitScheduled() {
		t.Fatal("overdue work could not recover without opening the account panel")
	}
	if e.times("/access") != afterFailure+2 {
		t.Fatal("a ready catalog still needs a fresh access check")
	}
	stored, _ := e.cfg.ReadOneSession()
	g.mu.Lock()
	for _, a := range g.auths {
		if strings.Contains(a, stored.Token) {
			t.Error("desktop credential forwarded")
		}
	}
	g.mu.Unlock()
	e.setAccess(OneAccess{State: OneDenied, Verified: true})
	if o.Admit(t.Context()) == nil || o.status().ModelReady || pool.AccountSourceID() != "" {
		t.Fatal("revocation did not clear account catalog")
	}
}
