package remote

import (
	"context"
	"strconv"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

// OneModelResolver must independently authenticate this principal and return a distinct,
// account-bound credential. It never receives the desktop bearer.
type OneModelResolver interface {
	ResolveOneModel(context.Context, OnePrincipal) (OneModelCredential, error)
}

type OnePrincipal struct {
	CASUID        int
	Revision      string
	GatewayOrigin string
}

type OneModelCredential struct {
	Principal OnePrincipal
	Token     string
	ExpiresAt time.Time
}

type oneModelIdentity struct {
	accountIdentity
	ctx     context.Context
	expires time.Time
}

func (o *OneAccount) SetModelResolver(r OneModelResolver) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dropModelsLocked()
	o.resolver = r
	o.scheduleRetry = oneScheduleRetry{}
	if o.access.State == OneGranted && time.Now().Before(o.validUntil) {
		o.prepareModelsLocked()
	}
}

func (o *OneAccount) dropModelsLocked() {
	o.gatewayState = OneGatewayStatus{}
	if o.modelCancel != nil {
		o.modelCancel()
		o.modelCancel = nil
	}
	if o.catalogCancel != nil {
		o.catalogCancel()
		o.catalogCancel = nil
	}
	if o.models != nil && o.models.oneIdentity.Swap(nil) != nil {
		o.models.Seal()
	}
}

func (o *OneAccount) modelReadyLocked() bool {
	if o.models == nil {
		return false
	}
	id, ok := o.models.identity()
	if !ok || id.revision != o.revision {
		return false
	}
	state := o.models.State()
	return state.State == AccountReady && (id.grant == nil || o.models.pool.FeatureAvailable(state.SourceID, "conversation"))
}

func (o *OneAccount) prepareModelsLocked() {
	if o.models == nil || o.resolver == nil || o.modelCancel != nil {
		return
	}
	if id, ok := o.models.identity(); ok && id.revision == o.revision {
		// A Desktop retry decides whether to refresh the same catalog or
		// replace the credential. Never race it with another old bootstrap.
		if id.grant == nil && o.models.State().State != AccountReady {
			o.models.Trigger()
		}
		return
	}
	origin, err := config.RemoteOrigin(o.models.cfg.Snapshot().Remote.HubURL)
	if err != nil {
		return
	}
	principal := OnePrincipal{CASUID: o.session.CASUID, Revision: o.revision, GatewayOrigin: origin}
	resolver, timeout := o.resolver, oneTimeout
	g, desktop := resolver.(*oneDesktopGateway)
	if desktop && (origin != g.origin || o.session.Gateway == nil && !o.allowGateway) {
		return
	}
	o.dropModelsLocked()
	o.modelAttempt++
	attempt := o.modelAttempt
	if desktop {
		o.allowGateway = false
		current := *g
		current.grant, current.expires = o.session.Gateway, o.session.ExpiresAt
		current.notify = func(s OneGatewayStatus) bool {
			o.mu.Lock()
			defer o.mu.Unlock()
			if o.modelAttempt != attempt || o.revision != principal.Revision || o.modelCancel == nil || o.access.State != OneGranted {
				return false
			}
			o.gatewayState = s
			return true
		}
		resolver = &current
		timeout = loginLifetime
		o.gatewayState = OneGatewayStatus{State: "starting"}
	}
	ctx, cancel := context.WithTimeout(o.sessionCtx, timeout)
	o.modelCancel = cancel
	go o.resolve(ctx, cancel, resolver, principal, attempt)
}

func (o *OneAccount) resolve(ctx context.Context, cancel context.CancelFunc, r OneModelResolver, p OnePrincipal, attempt uint64) {
	defer cancel()
	g, desktop := r.(*oneDesktopGateway)
	fresh := desktop && g.grant == nil
	value, err := r.ResolveOneModel(ctx, p)
	if fresh && g.grant != nil {
		adopted := false
		defer func() {
			if !adopted {
				releaseOneHost(g.origin, g.grant.Token)
			}
		}()
		// Authorization can outlive the initial access check.
		if err == nil && ctx.Err() == nil {
			if f := o.refreshFor(ctx, p.Revision); f != nil {
				err = oneGatewayFailure("access_unavailable")
			}
		}
		adopted = o.finishResolve(ctx, p, attempt, value, err, g)
		return
	}
	o.finishResolve(ctx, p, attempt, value, err, g)
}

func (o *OneAccount) finishResolve(ctx context.Context, p OnePrincipal, attempt uint64, value OneModelCredential, err error, g *oneDesktopGateway) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.revision != p.Revision || o.modelAttempt != attempt || ctx.Err() == context.Canceled {
		return false
	}
	o.modelCancel = nil
	if err != nil || ctx.Err() != nil || value.Principal != p || value.Token == "" || value.Token == o.session.Token ||
		!time.Now().Before(value.ExpiresAt) || o.access.State != OneGranted || !time.Now().Before(o.validUntil) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		o.gatewayState = gatewayFailed(string(gatewayFailure(err)))
		return false
	}
	origin, err := config.RemoteOrigin(o.models.cfg.Snapshot().Remote.HubURL)
	if err != nil || origin != p.GatewayOrigin {
		o.gatewayState = gatewayFailed("gateway_changed")
		return false
	}
	id := accountIdentity{revision: p.Revision, origin: origin, token: value.Token, username: o.session.Username, userID: strconv.Itoa(p.CASUID)}
	if g != nil {
		if o.session.Gateway != g.grant {
			next := o.session
			next.Gateway = g.grant
			if err := o.cfg.WriteOneSession(next); err != nil {
				o.gatewayState = gatewayFailed("credential_unavailable")
				return false
			}
			o.session = next
		}
		id.grant = g.grant
		o.gatewayState = OneGatewayStatus{State: "loading"}
	}
	catalogCtx, cancel := context.WithCancel(o.sessionCtx)
	o.catalogCancel = cancel
	o.models.oneIdentity.Store(&oneModelIdentity{accountIdentity: id, ctx: catalogCtx, expires: value.ExpiresAt})
	o.models.Seal()
	o.models.Trigger()
	return true
}
