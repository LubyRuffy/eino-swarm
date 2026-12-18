package remote

import (
	"context"
	"strconv"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

// OneModelResolver is intentionally unconfigured. A future gateway integration
// must independently authenticate this principal and return a distinct,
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
	o.scheduleRetry = time.Time{}
	if o.access.State == OneGranted && time.Now().Before(o.validUntil) {
		o.prepareModelsLocked()
	}
}

func (o *OneAccount) dropModelsLocked() {
	if o.modelCancel != nil {
		o.modelCancel()
		o.modelCancel = nil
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
	return ok && id.revision == o.revision && o.models.State().State == AccountReady
}

func (o *OneAccount) prepareModelsLocked() {
	if o.models == nil || o.resolver == nil || o.modelCancel != nil {
		return
	}
	if id, ok := o.models.identity(); ok && id.revision == o.revision {
		if o.models.State().State != AccountReady {
			o.models.Trigger()
		}
		return
	}
	o.dropModelsLocked()
	origin, err := config.RemoteOrigin(o.models.cfg.Snapshot().Remote.HubURL)
	if err != nil {
		return
	}
	principal := OnePrincipal{CASUID: o.session.CASUID, Revision: o.revision, GatewayOrigin: origin}
	ctx, cancel := context.WithTimeout(o.sessionCtx, oneTimeout)
	o.modelCancel = cancel
	o.modelAttempt++
	go o.resolve(ctx, cancel, o.resolver, principal, o.modelAttempt)
}

func (o *OneAccount) resolve(ctx context.Context, cancel context.CancelFunc, r OneModelResolver, p OnePrincipal, attempt uint64) {
	defer cancel()
	value, err := r.ResolveOneModel(ctx, p)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.revision != p.Revision || o.modelAttempt != attempt || ctx.Err() == context.Canceled {
		return
	}
	o.modelCancel = nil
	if err != nil || ctx.Err() != nil || value.Principal != p || value.Token == "" || value.Token == o.session.Token ||
		!time.Now().Before(value.ExpiresAt) || o.access.State != OneGranted || !time.Now().Before(o.validUntil) {
		return
	}
	origin, err := config.RemoteOrigin(o.models.cfg.Snapshot().Remote.HubURL)
	if err != nil || origin != p.GatewayOrigin {
		return
	}
	id := accountIdentity{revision: p.Revision, origin: origin, token: value.Token, username: o.session.Username, userID: strconv.Itoa(p.CASUID)}
	o.scheduleRetry = time.Time{}
	o.models.oneIdentity.Store(&oneModelIdentity{accountIdentity: id, ctx: o.sessionCtx, expires: value.ExpiresAt})
	o.models.Seal()
	o.models.Trigger()
}
