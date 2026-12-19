package remote

import (
	"context"
	"encoding/json"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

// Only the browser handoff is public. The device code, verifier and bearer
// never leave the backend.
type OneGatewayStatus struct {
	State           string `json:"state"`
	ErrorCode       string `json:"error_code,omitempty"`
	VerificationURI string `json:"verification_uri,omitempty"`
	UserCode        string `json:"user_code,omitempty"`
	Retryable       bool   `json:"retryable"`
}

func gatewayFailed(code string) OneGatewayStatus {
	return OneGatewayStatus{State: "error", ErrorCode: code, Retryable: true}
}

func oneBootstrapMatches(raw []byte, grant *config.OneGatewayGrant) bool {
	var envelope struct {
		Data struct {
			Host string `json:"host_id"`
			User struct {
				ID       string          `json:"id"`
				Username string          `json:"username"`
				UID      json.RawMessage `json:"cas_uid"`
			} `json:"user"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil ||
		!uniqueAccountFields(raw, []string{"data"}, []string{"host_id", "user"}) ||
		!uniqueAccountFields(raw, []string{"data"}, []string{"user"}, []string{"id", "username", "cas_uid"}) {
		return false
	}
	u := envelope.Data.User
	return grant.HostID == envelope.Data.Host && grant.UserID == u.ID && oneUserMatches(grant.Issuer, grant.CASUID, u.Username, u.UID)
}

func (o *OneAccount) gatewayStatusLocked(access string) *OneGatewayStatus {
	g, ok := o.resolver.(*oneDesktopGateway)
	if !ok {
		return nil
	}
	if access != OneGranted {
		return &OneGatewayStatus{State: "blocked"}
	}
	origin, err := config.RemoteOrigin(o.models.cfg.Snapshot().Remote.HubURL)
	if err != nil || origin != g.origin {
		return &OneGatewayStatus{State: "error", ErrorCode: "gateway_changed"}
	}
	state := o.gatewayState
	if o.modelCancel != nil {
		return &state
	}
	if _, ok := o.models.identity(); !ok {
		if state.State == "error" {
			return &state
		}
		return &OneGatewayStatus{State: "authorization_required", Retryable: true}
	}
	catalog := o.models.State()
	switch catalog.State {
	case AccountReady:
		if !o.models.pool.FeatureAvailable(catalog.SourceID, "conversation") {
			return &OneGatewayStatus{State: "loading"}
		}
		return &OneGatewayStatus{State: "ready"}
	case AccountPending:
		return &OneGatewayStatus{State: "loading"}
	case AccountNoAccess:
		reason := catalog.Reason
		if reason == "" {
			reason = "model_access_unavailable"
		}
		return &OneGatewayStatus{State: "no_access", ErrorCode: reason, Retryable: true}
	case AccountSignedOut:
		return &OneGatewayStatus{State: "authorization_required", ErrorCode: catalog.Reason, Retryable: true}
	default:
		unavailable := gatewayFailed(catalog.Reason)
		return &unavailable
	}
}

func (o *OneAccount) retireGrantLocked() {
	if g := o.session.Gateway; g != nil && tokenShape(g.Token) {
		releaseOneHost(g.Origin, g.Token)
	}
}

func (o *OneAccount) removeGrantLocked() bool {
	if o.session.Gateway == nil {
		return true
	}
	next := o.session
	next.Gateway = nil
	if err := o.cfg.WriteOneSession(next); err != nil {
		o.gatewayState = gatewayFailed("credential_unavailable")
		return false
	}
	o.retireGrantLocked()
	o.session = next
	return true
}

// RetryModels rechecks access outside the lock. Duplicate retries join an
// existing browser attempt and never invalidate a working login.
func (o *OneAccount) RetryModels(ctx context.Context, revision string) *OneFailure {
	o.mu.Lock()
	o.expireLocked()
	if o.session.Token == "" {
		o.mu.Unlock()
		return oneError(401, "login_required", "Please sign in.")
	}
	if revision == "" || revision != o.revision {
		o.mu.Unlock()
		return oneStale()
	}
	if _, ok := o.resolver.(*oneDesktopGateway); !ok {
		o.mu.Unlock()
		return oneError(409, "one_gateway_disabled", "Gateway sign-in is unavailable.")
	}
	pending := o.modelCancel != nil
	o.mu.Unlock()
	if pending {
		return nil
	}
	if f := o.refreshFor(ctx, revision); f != nil {
		return f
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expireLocked()
	if o.revision != revision {
		return oneStale()
	}
	if o.access.State != OneGranted || !time.Now().Before(o.validUntil) {
		return oneError(403, "one_access_required", "Confirm access and verify a phone first.")
	}
	state := o.gatewayStatusLocked(OneGranted)
	if state == nil || state.ErrorCode == "gateway_changed" {
		return oneError(409, "one_gateway_changed", "Restart after changing the gateway.")
	}
	if !state.Retryable || o.modelCancel != nil {
		return nil
	}
	if o.session.Gateway != nil {
		switch state.ErrorCode {
		case AccountReasonNetwork, AccountReasonGateway, AccountReasonUnsupported, AccountReasonNoModels:
			o.models.Trigger()
			return nil
		}
	}
	o.dropModelsLocked()
	if !o.removeGrantLocked() {
		return oneError(500, "one_storage_unavailable", "Could not clear the previous model login.")
	}
	o.allowGateway = true
	o.prepareModelsLocked()
	return nil
}
