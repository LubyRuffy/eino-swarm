package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

// OneAccount owns a single desktop login and private session. mu protects
// publication, including durable handoff. Network calls never hold mu.
type OneAccount struct {
	mu            sync.Mutex
	cfg           *config.Config
	api           oneTransport
	models        *AccountModels
	resolver      OneModelResolver
	modelCancel   context.CancelFunc
	catalogCancel context.CancelFunc
	modelAttempt  uint64
	gatewayState  OneGatewayStatus
	allowGateway  bool
	scheduleRetry oneScheduleRetry
	port          int
	stopped       bool
	attempt       *oneAttempt
	loginError    string
	cleanupFailed bool
	revision      string
	session       config.OneSession
	sessionCtx    context.Context
	cancel        context.CancelFunc
	expiry        *time.Timer
	access        OneAccess
	validUntil    time.Time
	refresh       *oneRefresh
}

type oneAttempt struct {
	ctx                         context.Context
	cancel                      context.CancelFunc
	state, verifier, id, manual string
	issued, exchanging          bool
	expires                     time.Time
	timer                       *time.Timer
}

func oneRandom() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func newOneAccount(cfg *config.Config, models *AccountModels) *OneAccount {
	return &OneAccount{cfg: cfg, api: newOneTransport(cfg.FOFAOne), models: models, revision: oneRandom()}
}

// One returns nil for a conventional gateway or local installation.
func (h *Host) One() *OneAccount {
	if h == nil {
		return nil
	}
	return h.one
}

// BindListener runs after the actual desktop listener has been allocated.
// A configured address, Host header or forwarded origin cannot select the port.
func (o *OneAccount) BindListener(addr net.Addr) {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok || tcp == nil || !tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) || tcp.Port < 1024 || tcp.Port > 65535 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.port != 0 || o.stopped {
		return
	}
	o.port = tcp.Port
	s, err := o.cfg.ReadOneSession()
	if err != nil {
		o.loginError = "one_storage_unavailable"
		return
	}
	if s.Token != "" {
		o.installLocked(s)
	}
}

func (o *OneAccount) LocalAddress() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.port == 0 || o.stopped {
		return ""
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(o.port))
}

func (o *OneAccount) installLocked(s config.OneSession) {
	o.session = s
	o.revision = s.Revision
	o.sessionCtx, o.cancel = context.WithCancel(context.Background())
	o.loginError = ""
	o.access = OneAccess{State: OneChecking}
	o.expiry = time.AfterFunc(time.Until(s.ExpiresAt), func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.revision == s.Revision {
			o.signOutLocked()
		}
	})
	o.startRefreshLocked()
}

func (o *OneAccount) clearLocked() {
	o.allowGateway = false
	o.endAttemptLocked("")
	if o.expiry != nil {
		o.expiry.Stop()
		o.expiry = nil
	}
	if o.cancel != nil {
		o.cancel()
		o.cancel = nil
	}
	o.sessionCtx = nil
	o.session = config.OneSession{}
	o.revision = oneRandom()
	o.access = OneAccess{}
	o.validUntil = time.Time{}
	o.scheduleRetry = oneScheduleRetry{}
	o.refresh = nil
	o.dropModelsLocked()
}

func (o *OneAccount) signOutLocked() {
	o.retireGrantLocked()
	o.clearLocked()
	o.cleanupFailed = o.cfg.RemoveOneSession() != nil
	if o.cleanupFailed {
		o.loginError = "one_cleanup_failed"
	}
}

func (o *OneAccount) expireLocked() {
	if o.session.Token != "" && !o.session.ExpiresAt.After(time.Now()) {
		o.signOutLocked()
	}
	if p := o.attempt; p != nil && !time.Now().Before(p.expires) {
		o.endAttemptLocked("one_login_expired")
	}
}

func (o *OneAccount) stop() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stopped = true
	o.clearLocked() // Process shutdown keeps the private session for restart.
}

// Logout is local. A storage failure leaves the account blocked until retry.
func (o *OneAccount) Logout() *OneFailure {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.signOutLocked()
	if o.cleanupFailed {
		return oneError(500, "one_cleanup_failed", "Could not remove the private session. Retry logout.")
	}
	return nil
}

func (o *OneAccount) status() Status {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expireLocked()
	login := &LoginStatus{State: "signed_out", ErrorCode: o.loginError}
	st := Status{Login: login, LoginAvailable: o.port != 0 && !o.stopped, Enabled: true, AuthMode: config.RemoteAuthAccount, OneStatus: &OneStatus{SessionRevision: o.revision}}
	if p := o.attempt; p != nil {
		login.State = "starting"
		if p.id != "" {
			login.State = "authorization_pending"
			login.VerificationURI = p.manual
		}
	}
	if s := o.session; s.Token != "" {
		login.State = "authorized"
		login.CASUID = s.CASUID
		login.Username = s.Username
		access := o.access
		if !o.validUntil.IsZero() && !time.Now().Before(o.validUntil) {
			access = OneAccess{State: OneUnavailable}
		}
		st.FOFAOneAccess = &access
		st.Gateway = o.gatewayStatusLocked(access.State)
		st.ModelReady = access.State == OneGranted && o.modelReadyLocked()
		st.CanStartAgent = st.ModelReady
	}
	return st
}

// Begin coalesces duplicate starts. An explicit retry replaces a pending
// browser handoff but cannot race a redemption or an authenticated account.
func (o *OneAccount) Begin(retry bool, open func(string) error) *OneFailure {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expireLocked()
	if o.port == 0 || o.stopped {
		return oneError(409, "one_desktop_required", "Use the loopback desktop app to sign in.")
	}
	if o.cleanupFailed {
		return oneError(409, "one_cleanup_failed", "Retry logout first.")
	}
	if o.session.Token != "" {
		return oneError(409, "one_signed_in", "Sign out before switching accounts.")
	}
	if p := o.attempt; p != nil {
		if !retry || p.id == "" || p.exchanging {
			return nil
		}
		o.endAttemptLocked("")
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &oneAttempt{ctx: ctx, cancel: cancel, state: oneRandom(), verifier: oneRandom(), expires: time.Now().Add(5 * time.Minute)}
	o.attempt = p
	o.loginError = ""
	go o.launch(p, o.port, open)
	return nil
}

func (o *OneAccount) launch(p *oneAttempt, port int, open func(string) error) {
	proof := sha256.Sum256([]byte(p.verifier))
	started := time.Now()
	app, f := o.api.start(p.ctx, p.state, base64.RawURLEncoding.EncodeToString(proof[:]), port)
	o.mu.Lock()
	if o.attempt != p {
		o.mu.Unlock()
		return
	}
	if f != nil {
		o.endAttemptLocked(f.Code)
		o.mu.Unlock()
		return
	}
	p.expires = started.Add(time.Duration(app.ExpiresIn) * time.Second)
	if time.Until(p.expires) <= 0 {
		o.endAttemptLocked("one_login_expired")
		o.mu.Unlock()
		return
	}
	p.timer = time.AfterFunc(time.Until(p.expires), func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.attempt == p {
			o.endAttemptLocked("one_login_expired")
		}
	})
	p.id = app.ID
	p.issued = true
	o.mu.Unlock()
	if p.ctx.Err() != nil {
		return
	}
	if open == nil || open(app.URI) != nil {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.attempt == p && !p.exchanging {
			p.manual = app.URI
			o.loginError = "one_browser_unavailable"
		}
	}
}

func (o *OneAccount) endAttemptLocked(reason string) {
	if p := o.attempt; p != nil {
		p.cancel()
		if p.timer != nil {
			p.timer.Stop()
		}
		o.attempt = nil
	}
	o.loginError = reason
}

// Cancel distinguishes dismissing the prompt from explicitly abandoning
// a login. A browser that has already opened may finish after dismissal.
func (o *OneAccount) Cancel(dismiss bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if p := o.attempt; p != nil && (!dismiss || !p.issued || p.manual != "") {
		o.endAttemptLocked("")
	}
}

func oneStale() *OneFailure {
	return oneError(409, "one_stale", "The account or login attempt changed.")
}

// Complete accepts only a pending local proof. Cancellation or replacement
// between the remote exchange and the atomic write wins.
func (o *OneAccount) Complete(ctx context.Context, state, code string) *OneFailure {
	if !config.OneOpaque(state) || !config.OneOpaque(code) {
		return oneError(400, "one_invalid_callback", "Invalid callback.")
	}
	o.mu.Lock()
	o.expireLocked()
	p := o.attempt
	if p == nil || p.id == "" || p.exchanging || subtle.ConstantTimeCompare([]byte(p.state), []byte(state)) != 1 {
		o.mu.Unlock()
		return oneStale()
	}
	p.exchanging = true
	p.manual = ""
	o.mu.Unlock()
	request, cancel := context.WithCancel(p.ctx)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()
	s, f := o.api.exchange(request, p.id, code, p.verifier)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expireLocked()
	if o.attempt != p {
		return oneStale()
	}
	if f != nil {
		o.endAttemptLocked(f.Code)
		return f
	}
	if err := o.cfg.WriteOneSession(s); err != nil {
		// A directory sync can fail after rename. Never report a committed
		// login without confirming private storage.
		o.signOutLocked()
		if !o.cleanupFailed {
			o.loginError = "one_storage_unavailable"
		}
		return oneError(500, o.loginError, "Could not save the desktop session.")
	}
	o.endAttemptLocked("")
	o.allowGateway = true
	o.installLocked(s)
	return nil
}
