package remote

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

func pauseOne(t *testing.T, e *oneEndpoint, path string, status, code int, result any) (<-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{})
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	t.Cleanup(release)
	e.once(path, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-unblock:
		case <-time.After(5 * time.Second):
		}
		oneReply(w, status, code, result)
	})
	return started, release
}
func awaitOne(t *testing.T, ready <-chan struct{}) {
	t.Helper()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("request never started")
	}
}

func TestFOFAOneLateReadCannotOverwriteVerify(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	rev := loginOne(t, o).SessionRevision
	started, release := pauseOne(t, e, "/access", 200, 0, OneAccess{State: OnePhoneRequired, Allowed: true})
	done := make(chan *OneFailure, 1)
	go func() { done <- o.Refresh(t.Context()) }()
	awaitOne(t, started)
	if _, f := o.Verify(t.Context(), rev, e.verification()); f != nil {
		t.Fatal(f.Code)
	}
	release()
	if f := <-done; f == nil || f.Status != 409 || o.status().FOFAOneAccess.State != OneGranted {
		t.Fatal("stale access response replaced phone result")
	}
}

func TestFOFAOneLogoutInvalidatesConcurrentOperations(t *testing.T) {
	for _, path := range []string{"/desktop/exchange", "/access", "/phone/codes", "/phone/verify"} {
		t.Run(path, func(t *testing.T) {
			e := newOneEndpoint(t)
			o := e.account(nil)
			var rev, state string
			if path == "/desktop/exchange" {
				state, _ = pendingOne(t, o, false)
			} else {
				rev = loginOne(t, o).SessionRevision
			}
			started, release := pauseOne(t, e, path, 401, -23, nil)
			done := make(chan *OneFailure, 1)
			go func() {
				var f *OneFailure
				switch path {
				case "/desktop/exchange":
					f = o.Complete(t.Context(), state, oneRandom())
				case "/access":
					f = o.Refresh(t.Context())
				case "/phone/codes":
					_, f = o.SendCode(t.Context(), rev, onePhoneForTest())
				case "/phone/verify":
					_, f = o.Verify(t.Context(), rev, e.verification())
				}
				done <- f
			}()
			awaitOne(t, started)
			if f := o.Logout(); f != nil {
				t.Fatal(f.Code)
			}
			e.mu.Lock()
			e.uid = 99
			e.mu.Unlock()
			e.setAccess(OneAccess{State: OneDenied})
			next := loginOne(t, o)
			release()
			if f := <-done; f == nil || f.Status != 409 {
				t.Fatal("stale request returned current result")
			}
			current := o.status()
			if current.Login.CASUID != 99 || current.SessionRevision == rev || current.SessionRevision != next.SessionRevision || current.FOFAOneAccess.State != OneDenied {
				t.Fatal("new account overwritten")
			}
			record, err := e.cfg.ReadOneSession()
			if err != nil || record.CASUID != 99 || record.Revision != next.SessionRevision {
				t.Fatal("wrong account on disk")
			}
		})
	}
}

func TestFOFAOneFailedAccessRetentionAndReconciliation(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	login := loginOne(t, o)
	for _, bad := range []struct {
		status int
		code   int
		value  any
	}{
		{500, 23, nil}, {401, 1, nil}, {200, 0, map[string]any{"state": OneGranted, "has_permission": true}},
		{200, 0, OneAccess{State: OneGranted, Verified: true}}, {200, 0, OneAccess{State: OneDenied, Allowed: true}},
	} {
		e.once("/access", func(w http.ResponseWriter, r *http.Request) { oneReply(w, bad.status, bad.code, bad.value) })
		if f := o.Refresh(t.Context()); f == nil {
			t.Fatal("unexpected access success")
		}
		if s := o.status(); s.Login.State != "authorized" || s.FOFAOneAccess.State != OneUnavailable || s.SessionRevision != login.SessionRevision || s.CanStartAgent {
			t.Fatal("transient error cleared login or granted work")
		}
	}
	if f := o.Refresh(t.Context()); f != nil {
		t.Fatal(f.Code)
	}
	e.once("/phone/verify", func(w http.ResponseWriter, r *http.Request) {
		e.setAccess(OneAccess{State: OneGranted, Verified: true, Allowed: true})
		oneReply(w, 504, 2, nil)
	})
	if _, f := o.Verify(t.Context(), login.SessionRevision, e.verification()); f == nil {
		t.Fatal("unknown write reported success")
	}
	waitOne(t, func() bool { return o.status().FOFAOneAccess.State == OneGranted })
	e.once("/access", func(w http.ResponseWriter, r *http.Request) { oneReply(w, 401, -23, nil) })
	if f := o.Refresh(t.Context()); f == nil || f.Status != 401 {
		t.Fatal("auth rejection")
	}
	s := o.status()
	if s.Login.State != "signed_out" || s.SessionRevision == login.SessionRevision || s.FOFAOneAccess != nil {
		t.Fatal("expired auth revived")
	}
	if stored, err := e.cfg.ReadOneSession(); err != nil || stored.Token != "" {
		t.Fatal("revoked auth persisted")
	}
}

func TestFOFAOneExpirationCleanupAndPrivateWriteFailure(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	s := loginOne(t, o)
	o.mu.Lock()
	o.validUntil = time.Now().Add(-time.Second)
	o.mu.Unlock()
	if o.status().FOFAOneAccess.State != OneUnavailable {
		t.Fatal("stale display access")
	}
	if _, f := o.SendCode(t.Context(), s.SessionRevision, onePhoneForTest()); f == nil {
		t.Fatal("stale display allowed send")
	}
	o.mu.Lock()
	o.session.ExpiresAt = time.Now().Add(-time.Second)
	o.mu.Unlock()
	if o.status().Login.State != "signed_out" {
		t.Fatal("expired session")
	}
	path := filepath.Join(e.cfg.RemoteDir(), "fofa-one-session.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	state, _ := pendingOne(t, o, false)
	if f := o.Complete(t.Context(), state, oneRandom()); f == nil || f.Status != 500 {
		t.Fatal("reported login when write failed")
	}
	if o.status().Login.State == "authorized" || o.Logout() == nil || o.Begin(false, nil) == nil {
		t.Fatal("storage failure did not block use")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if f := o.Logout(); f != nil {
		t.Fatal(f.Code)
	}
	if loginOne(t, o).Login.State != "authorized" {
		t.Fatal("cleanup retry")
	}
}

func TestFOFAOneWrongPortAndRedirectRejected(t *testing.T) {
	e := newOneEndpoint(t)
	for _, addr := range []net.Addr{nil, &net.TCPAddr{IP: net.IPv4zero, Port: 5000}, &net.TCPAddr{IP: net.IPv6loopback, Port: 5000}, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80}} {
		o := newOneAccount(e.cfg, nil)
		o.BindListener(addr)
		if o.LocalAddress() != "" || o.Begin(false, nil) == nil {
			t.Fatal("accepted unsafe listener")
		}
	}
	o := e.account(nil)
	s := loginOne(t, o)
	seen := atomic.Bool{}
	e.once("/other", func(w http.ResponseWriter, r *http.Request) { seen.Store(true) })
	e.once("/access", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, e.server.URL+oneAPI+"/other", 307) })
	if f := o.Refresh(t.Context()); f == nil || seen.Load() || o.status().SessionRevision != s.SessionRevision {
		t.Fatal("followed API redirect")
	}
	e.once("/access", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": OneAccess{State: OneGranted, Verified: true, Allowed: true}})
	})
	if f := o.Refresh(t.Context()); f == nil {
		t.Fatal("missing success code")
	}
}

func TestFOFAOneLoginSurvivesOneCancelledWaiter(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	if f := o.Refresh(t.Context()); f == nil || f.Status != 401 {
		t.Fatal("signed out refresh")
	}
	if _, f := o.SendCode(t.Context(), o.status().SessionRevision, onePhoneForTest()); f == nil || f.Status != 401 {
		t.Fatal("signed out SMS")
	}
	loginOne(t, o)
	if f := o.Begin(true, nil); f == nil || f.Code != "one_signed_in" {
		t.Fatal("replaced active session")
	}
	previous := e.times("/access")
	started, release := pauseOne(t, e, "/access", 200, 0, OneAccess{State: OneDenied})
	result := make(chan *OneFailure, 1)
	go func() { result <- o.Refresh(t.Context()) }()
	awaitOne(t, started)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if f := o.Refresh(ctx); f == nil || f.Code != "one_unavailable" {
		t.Fatal("request cancellation")
	}
	release()
	if f := <-result; f != nil || e.times("/access") != previous+1 || o.status().FOFAOneAccess.State != OneDenied {
		t.Fatal("cancelled waiter changed shared request")
	}
}

func TestFOFAOneHostAndExpiredAttempt(t *testing.T) {
	e := newOneEndpoint(t)
	h := New(nil, e.cfg, nil)
	t.Cleanup(h.Stop)
	o := h.One()
	if o == nil || (*Host)(nil).One() != nil {
		t.Fatal("desktop policy")
	}
	o.api.http.Transport = e.server.Client().Transport
	h.Start()
	o.BindListener(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 52134})
	o.BindListener(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 52135})
	if o.LocalAddress() != "127.0.0.1:52134" || !h.Status().LoginAvailable {
		t.Fatal("changed listener")
	}
	state, _ := pendingOne(t, o, false)
	o.mu.Lock()
	o.attempt.expires = time.Now().Add(-time.Second)
	o.mu.Unlock()
	if status := h.Status(); status.Login.ErrorCode != "one_login_expired" || status.Login.State != "signed_out" {
		t.Fatal("pending login did not expire")
	}
	if f := o.Complete(t.Context(), state, oneRandom()); f == nil || f.Status != 409 {
		t.Fatal("expired callback accepted")
	}
	if f := o.Complete(t.Context(), "bad", oneRandom()); f == nil || f.Status != 400 {
		t.Fatal("malformed callback accepted")
	}
	state, _ = pendingOne(t, o, false)
	e.once("/desktop/exchange", func(w http.ResponseWriter, _ *http.Request) {
		oneReply(w, 200, 0, map[string]any{"session_token": oneRandom()})
	})
	if f := o.Complete(t.Context(), state, oneRandom()); f == nil || h.Status().Login.State != "signed_out" {
		t.Fatal("incomplete session was accepted")
	}
	if loginOne(t, o).Login.State != "authorized" {
		t.Fatal("could not start again")
	}
}

func TestFOFAOnePhoneRejectsIncompleteOrRevokedResponses(t *testing.T) {
	e := newOneEndpoint(t)
	o := e.account(nil)
	rev := loginOne(t, o).SessionRevision
	for _, data := range []any{OneChallenge{ChallengeID: oneRandom()}, nil, []string{"invalid"}} {
		e.once("/phone/codes", func(w http.ResponseWriter, _ *http.Request) { oneReply(w, 200, 0, data) })
		if _, f := o.SendCode(t.Context(), rev, onePhoneForTest()); f == nil || f.Code != "one_unavailable" {
			t.Fatal("missing challenge or cooldown")
		}
	}
	e.once("/phone/codes", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "37")
		http.Error(w, "rate limited", 429)
	})
	if _, f := o.SendCode(t.Context(), rev, onePhoneForTest()); f == nil || f.RetryAfter != 37 {
		t.Fatal("lost upstream delay")
	}
	e.once("/phone/codes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 40<<10)))
	})
	if _, f := o.SendCode(t.Context(), rev, onePhoneForTest()); f == nil || f.Code != "one_unavailable" {
		t.Fatal("large response")
	}
	in := e.verification()
	in.Code = "12345"
	if _, f := o.Verify(t.Context(), rev, in); f == nil || f.Status != 400 || e.times("/phone/verify") != 0 {
		t.Fatal("submitted shortened code")
	}
	e.once("/phone/verify", func(w http.ResponseWriter, _ *http.Request) {
		oneReply(w, 200, 0, OneAccess{State: OneDenied})
	})
	if _, f := o.Verify(t.Context(), rev, e.verification()); f == nil || f.Code != "one_unavailable" {
		t.Fatal("non-grant reported as successful verification")
	}
	waitOne(t, func() bool { return o.status().FOFAOneAccess.State == OnePhoneRequired })
	e.once("/phone/codes", func(w http.ResponseWriter, _ *http.Request) { oneReply(w, 401, -23, nil) })
	if _, f := o.SendCode(t.Context(), rev, onePhoneForTest()); f == nil || f.Status != 401 || o.status().Login.State != "signed_out" {
		t.Fatal("expired session was retained")
	}
}

func TestFOFAOneBusinessFailuresAreStable(t *testing.T) {
	for _, item := range []struct {
		status, code int
		want         string
	}{
		{400, -1, "one_invalid_request"}, {409, -1, "one_conflict"}, {410, -1, "one_login_expired"},
		{400, 86001, "one_code_incorrect"}, {410, 86002, "one_code_expired"}, {409, 86006, "one_phone_used"},
		{409, 86007, "one_phone_bound"}, {422, 86008, "one_sms_rejected"}, {502, 0, "one_unavailable"}, {403, -403, "one_forbidden"},
		{429, 86003, "one_rate_limited"}, {401, -23, "one_session_invalid"}, {401, 0, "one_unavailable"},
	} {
		if f := oneResponseError(&http.Response{StatusCode: item.status}, item.code); f.Code != item.want {
			t.Fatalf("code %d: %s", item.code, f.Code)
		}
	}
	if config.OneOpaque("short") {
		t.Fatal("noncanonical proof")
	}
}
