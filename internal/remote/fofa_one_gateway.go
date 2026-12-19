package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
	"github.com/LubyRuffy/pairlink/crypto"
)

// A dedicated model login uses the Desktop protocol without publishing its
// host token to Pairlink, sharing, legacy settings or the local REST client.
// A copy of this resolver belongs to one cancellable authorization attempt.
type oneDesktopGateway struct {
	origin, issuer, name, version string
	open                          func(string) error
	wait                          func(context.Context, time.Duration) error
	notify                        func(OneGatewayStatus) bool
	expires                       time.Time
	grant                         *config.OneGatewayGrant
}

func (o *OneAccount) EnableDesktopGateway(open func(string) error, version string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.port != 0 || o.models == nil || o.resolver != nil || o.cfg.FOFAOne.GatewayIssuer == "" {
		return
	}
	origin, err := config.RemoteOrigin(o.cfg.Remote.HubURL)
	if err != nil {
		return
	}
	o.resolver = &oneDesktopGateway{origin: origin, issuer: o.cfg.FOFAOne.GatewayIssuer, name: o.cfg.Remote.DisplayName, version: version, open: open, wait: waitLogin}
}

// Prefer the explicit subject. An invalid or contradictory explicit value
// must never fall through to the legacy NOSEC enrollment name.
func oneUserMatches(issuer string, uid int, name string, subject json.RawMessage) bool {
	if uid <= 0 || issuer == "" {
		return false
	}
	id := strconv.Itoa(uid)
	if len(subject) != 0 {
		return string(subject) == id || string(subject) == strconv.Quote(id)
	}
	digest := sha256.Sum256([]byte("nosec\x00" + issuer + "\x00" + id))
	return strings.HasPrefix(name, "nosec_") && strings.HasSuffix(name, "_"+hex.EncodeToString(digest[:8]))
}

type oneGatewayFailure string

func (e oneGatewayFailure) Error() string { return string(e) }

func gatewayFailure(err error) oneGatewayFailure {
	var e oneGatewayFailure
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "expired"
	}
	var reply *loginHTTPError
	if errors.As(err, &reply) {
		switch reply.code {
		case http.StatusConflict:
			return "device_conflict"
		case http.StatusTooManyRequests:
			return "rate_limited"
		case http.StatusUnauthorized, http.StatusForbidden:
			return "access_denied"
		default:
			return "gateway_unavailable"
		}
	}
	return "network_unavailable"
}

func (g *oneDesktopGateway) ResolveOneModel(ctx context.Context, p OnePrincipal) (OneModelCredential, error) {
	var empty OneModelCredential
	if g.origin != p.GatewayOrigin {
		return empty, oneGatewayFailure("gateway_changed")
	}
	if g.grant == nil {
		grant, err := g.authorize(ctx, p)
		if err != nil {
			return empty, err
		}
		g.grant = grant
	}
	k := g.grant
	if !k.Matches(g.origin, g.issuer, p.CASUID) {
		return empty, oneGatewayFailure("invalid_credential")
	}
	// The gateway does not advertise a separate host-token expiry. The
	// desktop session is our upper bound. Bootstrap can reject it earlier.
	return OneModelCredential{Principal: p, Token: k.Token, ExpiresAt: g.expires}, nil
}

func (g *oneDesktopGateway) authorize(ctx context.Context, p OnePrincipal) (*config.OneGatewayGrant, error) {
	// The public key is unique to this login. Reusing the independent host
	// identity would let a previous account's registration block a switch.
	identity, err := crypto.Generate()
	if err != nil {
		return nil, oneGatewayFailure("credential_unavailable")
	}
	token, err := newCandidateToken()
	if err != nil {
		return nil, oneGatewayFailure("credential_unavailable")
	}
	verifier, err := randomLoginValue()
	if err != nil {
		return nil, oneGatewayFailure("credential_unavailable")
	}
	req := loginStartRequest{Name: g.name, Version: g.version, PublicKey: crypto.PublicBase64(identity.Public()), Candidate: token, Challenge: pkceChallenge(verifier)}
	client := newLoginClient()
	var started loginStartResponse
	if err = loginHTTP(ctx, client, g.origin+desktopAuthPrefix+"start", req, &started, http.StatusCreated); err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			releaseOneHost(g.origin, token)
		}
	}()
	if verifyLoginResponse(g.origin, started) != nil {
		return nil, oneGatewayFailure("unsafe_response")
	}
	pending := OneGatewayStatus{State: "authorization_pending", VerificationURI: started.VerificationURI, UserCode: started.UserCode}
	if !g.notify(pending) {
		return nil, context.Canceled
	}
	if g.open == nil || g.open(started.VerificationURI) != nil {
		pending.ErrorCode = "browser_unavailable"
		if !g.notify(pending) {
			return nil, context.Canceled
		}
	}
	polled, err := g.poll(ctx, client, started, verifier, pending)
	if err != nil {
		return nil, err
	}
	if polled.User == nil || !resourceID(polled.HostID) || !resourceID(polled.User.ID) || len(polled.User.Username) > 1024 {
		return nil, oneGatewayFailure("unsafe_response")
	}
	if !oneUserMatches(g.issuer, p.CASUID, polled.User.Username, polled.User.CASUID) {
		return nil, oneGatewayFailure("account_mismatch")
	}
	keep = true
	return &config.OneGatewayGrant{Token: token, HostID: polled.HostID, UserID: polled.User.ID, CASUID: p.CASUID, Issuer: g.issuer, Origin: g.origin}, nil
}

func (g *oneDesktopGateway) poll(ctx context.Context, client *http.Client, start loginStartResponse, verifier string, pending OneGatewayStatus) (loginPollResponse, error) {
	ctx, cancel := context.WithDeadline(ctx, start.ExpiresAt)
	defer cancel()
	delay := loginInterval
	proof := map[string]string{"device_code": start.DeviceCode, "code_verifier": verifier}
	for i := 0; i < int(loginLifetime/loginInterval); i++ {
		var result loginPollResponse
		if err := g.wait(ctx, delay); err != nil {
			return result, err
		}
		delay = loginInterval
		err := loginHTTP(ctx, client, g.origin+desktopAuthPrefix+"poll", proof, &result, http.StatusOK)
		if err != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			var reply *loginHTTPError
			if errors.As(err, &reply) {
				if reply.code == http.StatusTooManyRequests {
					delay = reply.retry
				} else if reply.code >= 400 && reply.code < 500 {
					return result, err
				}
			}
			status := pending
			status.ErrorCode = string(gatewayFailure(err))
			if !g.notify(status) {
				return result, context.Canceled
			}
			continue
		}
		switch result.Status {
		case "authorized":
			return result, nil
		case "authorization_pending", "account_pending":
			pending.State = result.Status
			if !g.notify(pending) {
				return result, context.Canceled
			}
		case "access_denied", "account_rejected", "expired":
			return result, oneGatewayFailure(result.Status)
		default:
			return result, oneGatewayFailure("unsafe_response")
		}
	}
	return loginPollResponse{}, oneGatewayFailure("expired")
}

// Best-effort release of this login's disposable host only. Local sign-out
// completes offline and never touches either website session.
func releaseOneHost(origin, token string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), oneTimeout)
		defer cancel()
		_ = logoutCredential(ctx, newLoginClient(), origin, token)
	}()
}
