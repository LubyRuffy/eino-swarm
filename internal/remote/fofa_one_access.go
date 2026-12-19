package remote

import (
	"context"
	"regexp"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

const oneDisplayTTL = 5 * time.Minute

type oneScheduleRetry struct {
	until        time.Time
	waitForModel bool
}

type oneRefresh struct {
	done    chan struct{}
	failure *OneFailure
}

func (o *OneAccount) startRefreshLocked() *oneRefresh {
	if o.refresh != nil {
		return o.refresh
	}
	r := &oneRefresh{done: make(chan struct{})}
	o.refresh = r
	go o.readAccess(o.sessionCtx, o.session, r)
	return r
}

func (o *OneAccount) readAccess(ctx context.Context, s config.OneSession, r *oneRefresh) {
	access, f := o.api.access(ctx, oneCall{path: "/access", token: s.Token})
	o.mu.Lock()
	defer o.mu.Unlock()
	defer close(r.done)
	o.expireLocked()
	if o.revision != s.Revision || o.refresh != r {
		r.failure = oneStale()
		return
	}
	o.refresh = nil
	r.failure = f
	if f != nil {
		if f.Code == "one_session_invalid" {
			o.signOutLocked()
			return
		}
		o.applyAccessLocked(OneAccess{State: OneUnavailable})
		return
	}
	o.applyAccessLocked(access)
}

func (o *OneAccount) applyAccessLocked(access OneAccess) {
	o.access = access
	o.validUntil = time.Now().Add(oneDisplayTTL)
	if o.validUntil.After(o.session.ExpiresAt) {
		o.validUntil = o.session.ExpiresAt
	}
	if access.State != OneGranted {
		o.dropModelsLocked()
		o.allowGateway = false
		if access.State == OneDenied || access.State == OnePhoneRequired {
			o.removeGrantLocked()
		}
		return
	}
	o.scheduleRetry = oneScheduleRetry{}
	o.prepareModelsLocked()
}

// Refresh shares an in-flight read within the same session only. An aborted
// waiter does not cancel another caller's work or the initial access check.
func (o *OneAccount) Refresh(ctx context.Context) *OneFailure {
	return o.refreshFor(ctx, "")
}

func (o *OneAccount) refreshFor(ctx context.Context, revision string) *OneFailure {
	o.mu.Lock()
	o.expireLocked()
	if revision != "" && revision != o.revision {
		o.mu.Unlock()
		return oneStale()
	}
	if o.session.Token == "" {
		o.mu.Unlock()
		return oneError(401, "login_required", "Please sign in.")
	}
	r := o.startRefreshLocked()
	o.mu.Unlock()
	select {
	case <-r.done:
		return r.failure
	case <-ctx.Done():
		return oneUnavailable()
	}
}

// AdmitScheduled is called only for due work. A transient failure drops
// model identity, so a signed-in account must be able to rebuild it here.
func (o *OneAccount) AdmitScheduled() bool {
	o.mu.Lock()
	o.expireLocked()
	ctx, rev := o.sessionCtx, o.revision
	canCheck := ctx != nil && o.models != nil && o.resolver != nil
	// A credential can arrive before or after Admit returns. Only a ready
	// catalog ends a wait for models early. Access backoff still applies.
	if canCheck && time.Now().Before(o.scheduleRetry.until) {
		canCheck = o.scheduleRetry.waitForModel && o.modelReadyLocked()
	}
	o.mu.Unlock()
	if !canCheck {
		return false
	}
	f := o.Admit(ctx)
	if f == nil {
		return true
	}
	// A schedule can remain overdue for hours. Do not hammer access on
	// every tick or apply an old account's backoff to a new login.
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.revision == rev && !o.modelReadyLocked() {
		delay := 15 * time.Second
		if f.RetryAfter > 0 {
			delay = time.Duration(f.RetryAfter) * time.Second
		}
		o.scheduleRetry = oneScheduleRetry{
			until:        time.Now().Add(delay),
			waitForModel: f.Code == "one_model_pending",
		}
	}
	return false
}

// Admit never relies on the status display cache. A concurrent account
// switch cannot borrow a successful check from the previous account.
func (o *OneAccount) Admit(ctx context.Context) *OneFailure {
	o.mu.Lock()
	rev := o.revision
	o.mu.Unlock()
	if f := o.Refresh(ctx); f != nil {
		return f
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expireLocked()
	if rev != o.revision || o.session.Token == "" {
		return oneStale()
	}
	if o.access.State != OneGranted || !time.Now().Before(o.validUntil) {
		return oneError(403, "one_access_required", "Confirm access and verify a phone first.")
	}
	if !o.modelReadyLocked() {
		return oneError(403, "one_model_pending", "The account model is not ready.")
	}
	return nil
}

var oneMobile = regexp.MustCompile(`^1[3-9][0-9]{9}$`)
var oneDigits = regexp.MustCompile(`^[0-9]{6}$`)

func (o *OneAccount) phoneSession(ctx context.Context, rev string, in OnePhone) (context.Context, context.CancelFunc, string, *OneFailure) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expireLocked()
	if rev == "" || rev != o.revision {
		return nil, nil, "", oneStale()
	}
	if o.session.Token == "" {
		return nil, nil, "", oneError(401, "login_required", "Please sign in.")
	}
	if o.access.State != OnePhoneRequired || !time.Now().Before(o.validUntil) {
		return nil, nil, "", oneError(403, "one_verification_unavailable", "Refresh account access before verification.")
	}
	if in.DialCode != "+86" || !oneMobile.MatchString(in.Phone) {
		return nil, nil, "", oneError(400, "one_invalid_phone", "Check the country code and mobile number.")
	}
	request, cancel := context.WithCancel(o.sessionCtx)
	stop := context.AfterFunc(ctx, cancel)
	return request, func() { stop(); cancel() }, o.session.Token, nil
}

// finishPhoneLocked also invalidates any older F4 response when a phone
// mutation completes. An indeterminate write must be reconciled on the primary.
func (o *OneAccount) finishPhoneLocked(rev string, verify bool, f *OneFailure) *OneFailure {
	o.expireLocked()
	if rev != o.revision || o.session.Token == "" {
		return oneStale()
	}
	if f != nil {
		switch {
		case f.Code == "one_session_invalid":
			o.signOutLocked()
		case f.Status == 403 || f.Code == "one_phone_bound" || (verify && (f.Status >= 500 || f.Code == "one_conflict")):
			o.refresh = nil
			o.applyAccessLocked(OneAccess{State: OneChecking})
			o.startRefreshLocked()
		}
		return f
	}
	if !verify && o.access.State != OnePhoneRequired {
		return oneStale()
	}
	return nil
}

func (o *OneAccount) SendCode(ctx context.Context, rev string, in OnePhone) (OneChallenge, *OneFailure) {
	request, cancel, token, f := o.phoneSession(ctx, rev, in)
	if f != nil {
		return OneChallenge{}, f
	}
	defer cancel()
	var result OneChallenge
	f = o.api.do(request, oneCall{path: "/phone/codes", input: in, token: token}, &result)
	if f == nil && (!config.OneOpaque(result.ChallengeID) || result.ExpiresIn <= 0 || result.ResendAfter <= 0) {
		f = oneUnavailable()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if f = o.finishPhoneLocked(rev, false, f); f != nil {
		return OneChallenge{}, f
	}
	return result, nil
}

func (o *OneAccount) Verify(ctx context.Context, rev string, in OneVerification) (OneAccess, *OneFailure) {
	request, cancel, token, f := o.phoneSession(ctx, rev, in.OnePhone)
	if f != nil {
		return OneAccess{}, f
	}
	defer cancel()
	if !config.OneOpaque(in.ChallengeID) || !oneDigits.MatchString(in.Code) {
		return OneAccess{}, oneError(400, "one_invalid_verification", "Check the challenge and six-digit code.")
	}
	access, f := o.api.access(request, oneCall{path: "/phone/verify", input: in, token: token})
	if f == nil && access.State != OneGranted {
		f = oneUnavailable()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if f = o.finishPhoneLocked(rev, true, f); f != nil {
		return OneAccess{}, f
	}
	o.refresh = nil
	o.allowGateway = true
	o.applyAccessLocked(access)
	return access, nil
}
