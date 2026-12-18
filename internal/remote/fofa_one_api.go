package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

const (
	oneAPI           = "/v1/fofa-one"
	oneTimeout       = 15 * time.Second
	OneCallbackPath  = "/fofa-one/login/callback"
	OneDenied        = "no_access"
	OnePhoneRequired = "phone_required"
	OneGranted       = "granted"
	OneChecking      = "checking"
	OneUnavailable   = "unavailable"
)

// OneFailure is constructed locally. Neither raw HTTP errors nor upstream
// messages (which might include a request or a credential) reach the UI.
type OneFailure struct {
	Status     int
	Code       string
	Message    string
	RetryAfter int
}

func oneError(status int, code, message string) *OneFailure {
	return &OneFailure{Status: status, Code: code, Message: message}
}

func oneUnavailable() *OneFailure {
	return oneError(http.StatusBadGateway, "one_unavailable", "Account service unavailable. Please retry.")
}

func oneResponseError(res *http.Response, code int) *OneFailure {
	switch res.StatusCode {
	case http.StatusUnauthorized:
		// An unrelated proxy challenge does not prove session expiry.
		if code == -23 {
			return oneError(401, "one_session_invalid", "Please sign in again.")
		}
	case http.StatusBadRequest:
		if code == 86001 {
			return oneError(400, "one_code_incorrect", "Incorrect verification code.")
		}
		return oneError(400, "one_invalid_request", "Please check your input.")
	case http.StatusForbidden:
		return oneError(403, "one_forbidden", "Access denied.")
	case http.StatusConflict:
		switch code {
		case 86006:
			return oneError(409, "one_phone_used", "The number is unavailable.")
		case 86007:
			return oneError(409, "one_phone_bound", "This account already has a verified number.")
		}
		return oneError(409, "one_conflict", "This request was already processed or replaced.")
	case http.StatusGone:
		if code == 86002 {
			return oneError(410, "one_code_expired", "Please request a new verification code.")
		}
		return oneError(410, "one_login_expired", "Please start a new login.")
	case http.StatusTooManyRequests:
		f := oneError(429, "one_rate_limited", "Please wait and try again.")
		if n, err := strconv.ParseInt(res.Header.Get("Retry-After"), 10, 32); err == nil && n > 0 {
			f.RetryAfter = int(n)
		}
		return f
	case http.StatusUnprocessableEntity:
		if code == 86008 {
			return oneError(http.StatusUnprocessableEntity, "one_sms_rejected", "Could not send a verification code.")
		}
	}
	return oneUnavailable()
}

type oneTransport struct {
	origins config.FOFAOneConfig
	http    *http.Client
}

func newOneTransport(origins config.FOFAOneConfig) oneTransport {
	return oneTransport{origins: origins, http: &http.Client{
		Timeout: oneTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type oneCall struct {
	path  string
	token string
	input any // nil for GET
}

func (a oneTransport) do(ctx context.Context, call oneCall, output any) *OneFailure {
	method := http.MethodGet
	var body io.Reader
	if call.input != nil {
		b, err := json.Marshal(call.input)
		if err != nil {
			return oneUnavailable()
		}
		body = bytes.NewReader(b)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, a.origins.APIOrigin+oneAPI+call.path, body)
	if err != nil {
		return oneUnavailable()
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if call.token != "" {
		req.Header.Set("Authorization", "Bearer "+call.token)
	}
	res, err := a.http.Do(req)
	if err != nil {
		return oneUnavailable()
	}
	defer res.Body.Close()
	const maxResponse = 32 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return oneUnavailable()
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Code == nil {
		if res.StatusCode == http.StatusTooManyRequests {
			return oneResponseError(res, 0)
		}
		return oneUnavailable()
	}
	if res.StatusCode != http.StatusOK || *envelope.Code != 0 {
		return oneResponseError(res, *envelope.Code)
	}
	if len(envelope.Data) == 0 || envelope.Data[0] != '{' || json.Unmarshal(envelope.Data, output) != nil {
		return oneUnavailable()
	}
	return nil
}

type oneApplication struct {
	ID        string `json:"login_id"`
	URI       string `json:"verification_uri"`
	ExpiresIn int    `json:"expires_in"`
}

func (a oneTransport) start(ctx context.Context, state, challenge string, port int) (oneApplication, *OneFailure) {
	input := struct {
		State     string `json:"state"`
		Challenge string `json:"code_challenge"`
		Port      int    `json:"loopback_port"`
	}{state, challenge, port}
	var app oneApplication
	if f := a.do(ctx, oneCall{path: "/desktop/session", input: input}, &app); f != nil {
		return oneApplication{}, f
	}
	expected := a.origins.WebOrigin + "/f_login?login_redirect_url=" + url.QueryEscape("/api/v1/fofa-one/desktop/callback/"+app.ID)
	if !config.OneOpaque(app.ID) || app.URI != expected || app.ExpiresIn <= 0 || app.ExpiresIn > 300 {
		return oneApplication{}, oneUnavailable()
	}
	return app, nil
}

func (a oneTransport) exchange(ctx context.Context, id, code, verifier string) (config.OneSession, *OneFailure) {
	input := struct {
		ID       string `json:"login_id"`
		Code     string `json:"code"`
		Verifier string `json:"code_verifier"`
	}{id, code, verifier}
	var resp struct {
		Token     string    `json:"session_token"`
		ExpiresAt time.Time `json:"expires_at"`
		User      struct {
			CASUID   int    `json:"cas_uid"`
			Username string `json:"username"`
		} `json:"user"`
	}
	if f := a.do(ctx, oneCall{path: "/desktop/exchange", input: input}, &resp); f != nil {
		return config.OneSession{}, f
	}
	if !config.OneOpaque(resp.Token) || resp.User.CASUID <= 0 || !resp.ExpiresAt.After(time.Now()) {
		return config.OneSession{}, oneUnavailable()
	}
	return config.OneSession{APIOrigin: a.origins.APIOrigin, Token: resp.Token, ExpiresAt: resp.ExpiresAt.UTC(), Revision: oneRandom(), CASUID: resp.User.CASUID, Username: resp.User.Username}, nil
}

// OneAccess contains no account identifiers or phone number.
type OneAccess struct {
	State    string `json:"state"`
	Verified bool   `json:"phone_verified"`
	Allowed  bool   `json:"has_permission"`
}

func (a oneTransport) access(ctx context.Context, call oneCall) (OneAccess, *OneFailure) {
	var result struct {
		State    string `json:"state"`
		Verified *bool  `json:"phone_verified"`
		Allowed  *bool  `json:"has_permission"`
	}
	if f := a.do(ctx, call, &result); f != nil {
		return OneAccess{}, f
	}
	if result.Verified == nil || result.Allowed == nil {
		return OneAccess{}, oneUnavailable()
	}
	access := OneAccess{State: result.State, Verified: *result.Verified, Allowed: *result.Allowed}
	want := OneDenied
	if access.Allowed {
		want = OnePhoneRequired
		if access.Verified {
			want = OneGranted
		}
	}
	if access.State != want {
		return OneAccess{}, oneUnavailable()
	}
	return access, nil
}

type OnePhone struct {
	DialCode string `json:"dial_code"`
	Phone    string `json:"phone"`
}

type OneVerification struct {
	OnePhone
	ChallengeID string `json:"challenge_id"`
	Code        string `json:"code"`
}

type OneChallenge struct {
	ChallengeID string `json:"challenge_id"`
	ExpiresIn   int    `json:"expires_in"`
	ResendAfter int    `json:"resend_after"`
}
