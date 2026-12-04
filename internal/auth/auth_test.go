package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lcorneliussen/md365/internal/config"
)

func TestEndpointsFor(t *testing.T) {
	cfg := &config.Config{Accounts: map[string]*config.Account{
		"default": {},
		"tenant":  {Tenant: "contoso.onmicrosoft.com"},
		"bad":     {Tenant: "../other"},
	}}

	defaults, err := endpointsFor(cfg, "default")
	if err != nil {
		t.Fatal(err)
	}
	if defaults.authorize != "https://login.microsoftonline.com/common/oauth2/v2.0/authorize" {
		t.Fatalf("default authorize endpoint = %q", defaults.authorize)
	}

	tenant, err := endpointsFor(cfg, "tenant")
	if err != nil {
		t.Fatal(err)
	}
	if tenant.token != "https://login.microsoftonline.com/contoso.onmicrosoft.com/oauth2/v2.0/token" {
		t.Fatalf("tenant token endpoint = %q", tenant.token)
	}

	if _, err := endpointsFor(cfg, "bad"); err == nil {
		t.Fatal("expected invalid tenant error")
	}
}

func TestGenerateState(t *testing.T) {
	first, err := generateState()
	if err != nil {
		t.Fatal(err)
	}
	second, err := generateState()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) < 43 {
		t.Fatalf("state length = %d, want at least 43", len(first))
	}
	if first == second {
		t.Fatal("consecutive OAuth state values matched")
	}
}

func TestRefreshLockSerializesAccountAndHonorsCancellation(t *testing.T) {
	account := "refresh-lock-" + t.Name()
	release, err := acquireRefreshLock(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := acquireRefreshLock(ctx, account); !errors.Is(err, context.Canceled) {
		t.Fatalf("second acquisition error = %v, want context.Canceled", err)
	}

	// The account is available again after the first refresh finishes.
	release()
	releaseAgain, err := acquireRefreshLock(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	releaseAgain()
}

func TestValidatedRefreshTokenRejectsIncompleteResponses(t *testing.T) {
	current := &Token{
		AccessToken:  "old-access-token",
		RefreshToken: "old-refresh-token",
		ExpiresOn:    100,
		Scope:        "User.Read offline_access",
	}
	now := time.Unix(1_700_000_000, 0)

	tests := []struct {
		name       string
		statusCode int
		body       string
		wantError  string
	}{
		{name: "malformed JSON", statusCode: http.StatusOK, body: "not-json", wantError: "failed to parse"},
		{name: "provider error", statusCode: http.StatusBadRequest, body: `{"error":"invalid_grant","error_description":"expired"}`, wantError: "invalid_grant"},
		{name: "HTTP error", statusCode: http.StatusBadGateway, body: `{}`, wantError: "HTTP status 502"},
		{name: "missing access token", statusCode: http.StatusOK, body: `{"expires_in":3600}`, wantError: "missing access_token"},
		{name: "missing expiry", statusCode: http.StatusOK, body: `{"access_token":"new"}`, wantError: "expires_in must be positive"},
		{name: "negative expiry", statusCode: http.StatusOK, body: `{"access_token":"new","expires_in":-1}`, wantError: "expires_in must be positive"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, err := validatedRefreshToken(tt.statusCode, []byte(tt.body), current, now)
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantError)
			}
			if token != nil {
				t.Fatalf("token = %#v, want nil", token)
			}
		})
	}
}

func TestValidatedRefreshTokenPreservesRotatableFields(t *testing.T) {
	current := &Token{
		AccessToken:  "old-access-token",
		RefreshToken: "old-refresh-token",
		ExpiresOn:    100,
		Scope:        "User.Read offline_access",
	}
	now := time.Unix(1_700_000_000, 0)

	token, err := validatedRefreshToken(http.StatusOK, []byte(`{"access_token":"new-access-token","expires_in":3600}`), current, now)
	if err != nil {
		t.Fatal(err)
	}
	if token.AccessToken != "new-access-token" {
		t.Fatalf("access token = %q", token.AccessToken)
	}
	if token.RefreshToken != current.RefreshToken {
		t.Fatalf("refresh token = %q, want existing token", token.RefreshToken)
	}
	if token.Scope != current.Scope {
		t.Fatalf("scope = %q, want existing scope", token.Scope)
	}
	if token.ExpiresOn != now.Unix()+3600 {
		t.Fatalf("expires_on = %d, want %d", token.ExpiresOn, now.Unix()+3600)
	}
}

func TestAuthCodeCallbackHandler(t *testing.T) {
	tests := []struct {
		name       string
		target     string
		wantStatus int
		wantCode   string
		wantError  string
	}{
		{name: "valid", target: "/?state=expected&code=auth-code", wantStatus: http.StatusOK, wantCode: "auth-code"},
		{name: "missing state", target: "/?code=auth-code", wantStatus: http.StatusBadRequest},
		{name: "mismatched state", target: "/?state=attacker&code=auth-code", wantStatus: http.StatusBadRequest},
		{name: "provider error", target: "/?state=expected&error=access_denied&error_description=cancelled", wantStatus: http.StatusBadRequest, wantError: "authorization error: access_denied - cancelled"},
		{name: "missing code", target: "/?state=expected", wantStatus: http.StatusBadRequest, wantError: "no authorization code received"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resultCh := make(chan string, 1)
			errorCh := make(chan error, 1)
			recorder := httptest.NewRecorder()
			authCodeCallbackHandler("expected", resultCh, errorCh).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tt.target, nil))

			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, tt.wantStatus)
			}
			select {
			case code := <-resultCh:
				if code != tt.wantCode {
					t.Fatalf("code = %q, want %q", code, tt.wantCode)
				}
			default:
				if tt.wantCode != "" {
					t.Fatalf("missing code %q", tt.wantCode)
				}
			}
			select {
			case err := <-errorCh:
				if tt.wantError == "" || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("error = %q, want %q", err, tt.wantError)
				}
			default:
				if tt.wantError != "" {
					t.Fatalf("missing error %q", tt.wantError)
				}
			}
		})
	}
}

func TestAuthCodeCallbackHandlerOnlyCompletesOnce(t *testing.T) {
	resultCh := make(chan string, 2)
	errorCh := make(chan error, 2)
	handler := authCodeCallbackHandler("expected", resultCh, errorCh)

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/?state=expected&code=first", nil))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/?state=expected&code=second", nil))

	if code := <-resultCh; code != "first" {
		t.Fatalf("code = %q, want first", code)
	}
	select {
	case code := <-resultCh:
		t.Fatalf("unexpected second completion: %q", code)
	default:
	}
}
