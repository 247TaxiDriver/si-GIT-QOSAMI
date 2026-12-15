package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const ownerAddress = "tourasami@gmail.com"

func testApplication(t *testing.T, supabaseHandler http.HandlerFunc) (*application, *httptest.Server) {
	t.Helper()
	supabase := httptest.NewServer(supabaseHandler)
	supabaseURL, err := url.Parse(supabase.URL)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := url.Parse("https://control.example.com")
	if err != nil {
		t.Fatal(err)
	}
	app := &application{
		cfg: config{
			origin:        origin,
			ownerEmail:    ownerAddress,
			supabaseURL:   supabaseURL,
			supabaseAnon:  "public-test-key",
			githubRepo:    "247TaxiDriver/si-GIT-QOSAMI",
			githubAPIURL:  supabaseURL,
			gitlabBaseURL: supabaseURL,
		},
		client:    supabase.Client(),
		sessions:  make(map[string]session),
		loginHits: make(map[string][]time.Time),
	}
	return app, supabase
}

func TestParseBaseURLRequiresHTTPSExceptLoopback(t *testing.T) {
	if _, err := parseBaseURL("http://dashboard.example.com", true); err == nil {
		t.Fatal("expected non-HTTPS public origin to be rejected")
	}
	if _, err := parseBaseURL("https://user:pass@example.com", false); err == nil {
		t.Fatal("expected URL credentials to be rejected")
	}
	if _, err := parseBaseURL("https://example.com/path", true); err == nil {
		t.Fatal("expected dashboard origin path to be rejected")
	}
	if _, err := parseBaseURL("http://127.0.0.1:8765", true); err != nil {
		t.Fatalf("loopback HTTP should be allowed for local development: %v", err)
	}
	normalized, err := parseBaseURL("https://CONTROL.example.com:443/", true)
	if err != nil || normalized.String() != "https://control.example.com" {
		t.Fatalf("origin was not normalized: %v %v", normalized, err)
	}
}

func TestGitHubRepositoryNameIsRestrictedToOwnerAndRepository(t *testing.T) {
	for _, invalid := range []string{"../other", "owner/..", "owner/name/extra", "owner name/repo"} {
		if validGitHubRepository(invalid) {
			t.Errorf("repository name %q should be rejected", invalid)
		}
	}
	if !validGitHubRepository("247TaxiDriver/si-GIT-QOSAMI") {
		t.Fatal("configured repository name should be accepted")
	}
}

func TestCallbackCreatesOwnerOnlySecureSession(t *testing.T) {
	app, supabase := testApplication(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/v1/verify" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			TokenHash string `json:"token_hash"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		email := ownerAddress
		if body.TokenHash == "non-owner-token-hash-0123456789" {
			email = "someone-else@example.com"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "must-not-be-sent-to-browser",
			"expires_in":   3600,
			"user":         map[string]string{"email": email},
		})
	})
	defer supabase.Close()
	handler := app.routes()

	request := httptest.NewRequest(http.MethodPost, "/api/auth/callback",
		strings.NewReader(`{"token_hash":"owner-token-hash-0123456789","type":"email"}`))
	request.Header.Set("Origin", app.cfg.origin.String())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("owner callback status = %d, want 200: %s", response.Code, response.Body.String())
	}
	cookie := response.Result().Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie missing security attributes: %#v", cookie)
	}
	if strings.Contains(response.Body.String(), "must-not-be-sent-to-browser") {
		t.Fatal("Supabase access token leaked in callback response")
	}

	meRequest := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	meRequest.AddCookie(cookie)
	meResponse := httptest.NewRecorder()
	handler.ServeHTTP(meResponse, meRequest)
	if meResponse.Code != http.StatusOK || !strings.Contains(meResponse.Body.String(), ownerAddress) {
		t.Fatalf("owner session was not recognized: %d %s", meResponse.Code, meResponse.Body.String())
	}

	nonOwnerRequest := httptest.NewRequest(http.MethodPost, "/api/auth/callback",
		strings.NewReader(`{"token_hash":"non-owner-token-hash-0123456789","type":"email"}`))
	nonOwnerRequest.Header.Set("Origin", app.cfg.origin.String())
	nonOwnerResponse := httptest.NewRecorder()
	handler.ServeHTTP(nonOwnerResponse, nonOwnerRequest)
	if nonOwnerResponse.Code != http.StatusForbidden || len(nonOwnerResponse.Result().Cookies()) != 0 {
		t.Fatalf("non-owner must not receive a session: %d", nonOwnerResponse.Code)
	}
}

func TestCallbackAcceptsSupabaseAccessTokenWithoutReturningIt(t *testing.T) {
	app, supabase := testApplication(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/v1/user" || r.Header.Get("Authorization") != "Bearer one-time-access-token-for-test" {
			http.Error(w, "unexpected request", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"email":"tourasami@gmail.com"}`))
	})
	defer supabase.Close()

	request := httptest.NewRequest(http.MethodPost, "/api/auth/callback",
		strings.NewReader(`{"access_token":"one-time-access-token-for-test","type":"magiclink"}`))
	request.Header.Set("Origin", app.cfg.origin.String())
	response := httptest.NewRecorder()
	app.routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("access-token callback status = %d: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "one-time-access-token-for-test") {
		t.Fatal("access token leaked in callback response")
	}
	if len(response.Result().Cookies()) == 0 {
		t.Fatal("owner session cookie was not set")
	}
}

func TestLoginUsesAllowlistAndRateLimitsRequests(t *testing.T) {
	var otpRequests atomic.Int32
	app, supabase := testApplication(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/v1/otp" {
			otpRequests.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	})
	defer supabase.Close()
	handler := app.routes()

	disallowed := httptest.NewRequest(http.MethodPost, "/api/login",
		strings.NewReader(`{"email":"other@example.com"}`))
	disallowed.RemoteAddr = "198.51.100.2:1234"
	disallowed.Header.Set("Origin", app.cfg.origin.String())
	disallowedResponse := httptest.NewRecorder()
	handler.ServeHTTP(disallowedResponse, disallowed)
	if disallowedResponse.Code != http.StatusAccepted || otpRequests.Load() != 0 {
		t.Fatalf("disallowed email should receive generic response without OTP request")
	}

	for i := 0; i < 5; i++ {
		request := httptest.NewRequest(http.MethodPost, "/api/login",
			strings.NewReader(`{"email":"`+ownerAddress+`"}`))
		request.Header.Set("Origin", app.cfg.origin.String())
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusAccepted {
			t.Fatalf("authorized login request %d status = %d", i+1, response.Code)
		}
	}
	sixth := httptest.NewRequest(http.MethodPost, "/api/login",
		strings.NewReader(`{"email":"`+ownerAddress+`"}`))
	sixth.Header.Set("Origin", app.cfg.origin.String())
	sixthResponse := httptest.NewRecorder()
	handler.ServeHTTP(sixthResponse, sixth)
	if sixthResponse.Code != http.StatusTooManyRequests || otpRequests.Load() != 5 {
		t.Fatalf("rate limit failed: status=%d otp_requests=%d", sixthResponse.Code, otpRequests.Load())
	}
}

func TestLoginResponseDoesNotRevealSupabaseDeliveryErrors(t *testing.T) {
	app, supabase := testApplication(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "provider-specific details", http.StatusServiceUnavailable)
	})
	defer supabase.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/login",
		strings.NewReader(`{"email":"`+ownerAddress+`"}`))
	request.Header.Set("Origin", app.cfg.origin.String())
	response := httptest.NewRecorder()
	app.routes().ServeHTTP(response, request)
	if response.Code != http.StatusAccepted ||
		!strings.Contains(response.Body.String(), "If the address is authorized") ||
		strings.Contains(response.Body.String(), "provider-specific") {
		t.Fatalf("delivery failure exposed account/provider status: %d %s", response.Code, response.Body.String())
	}
}

func TestIntegrationsRequiresOwnerSessionAndReturnsReadOnlyStatus(t *testing.T) {
	app, supabase := testApplication(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/v1/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	})
	defer supabase.Close()
	handler := app.routes()

	unauthenticated := httptest.NewRequest(http.MethodGet, "/api/integrations", nil)
	unauthenticatedResponse := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticatedResponse, unauthenticated)
	if unauthenticatedResponse.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated integration status = %d, want 401", unauthenticatedResponse.Code)
	}

	app.sessions["owner-session"] = session{email: ownerAddress, expiresAt: time.Now().Add(time.Hour)}
	request := httptest.NewRequest(http.MethodGet, "/api/integrations", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authenticated integration status = %d: %s", response.Code, response.Body.String())
	}
	var body struct {
		Mode         string              `json:"mode"`
		Integrations []integrationStatus `json:"integrations"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Mode != "owner_scoped_github_issue_writes" || len(body.Integrations) != 3 ||
		body.Integrations[2].State != "connected" {
		t.Fatalf("unexpected integration response: %#v", body)
	}
	if strings.Contains(response.Body.String(), "public-test-key") {
		t.Fatal("Supabase anon key leaked in integration status")
	}
}

func TestStateChangingRequestsRequireExactOrigin(t *testing.T) {
	app, supabase := testApplication(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("Supabase must not be called for a rejected origin")
	})
	defer supabase.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/logout", strings.NewReader("{}"))
	request.Header.Set("Origin", "https://attacker.example")
	response := httptest.NewRecorder()
	app.routes().ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("unexpected origin status = %d, want 403", response.Code)
	}
}

func TestAuthCallbackRouteServesApplicationShell(t *testing.T) {
	app, supabase := testApplication(t, func(http.ResponseWriter, *http.Request) {
		t.Fatal("callback shell must not make an Auth request")
	})
	defer supabase.Close()
	request := httptest.NewRequest(http.MethodGet, "/auth/callback?token_hash=ignored", nil)
	response := httptest.NewRecorder()
	app.routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "QOSAMI Control Room") {
		t.Fatalf("callback route did not serve the app shell: %d", response.Code)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("callback shell should not be cached")
	}
}

func TestGitHubIssueListRequiresOwnerAndFiltersPullRequests(t *testing.T) {
	app, server := testApplication(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/247TaxiDriver/si-GIT-QOSAMI/issues" ||
			r.URL.Query().Get("state") != "open" ||
			r.Header.Get("Authorization") != "Bearer scoped-test-token" {
			http.Error(w, "unexpected GitHub request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
				{"number":7,"title":"Track dashboard","state":"open","html_url":"https://github.com/247TaxiDriver/si-GIT-QOSAMI/issues/7"},
				{"number":8,"title":"A pull request","state":"open","pull_request":{"url":"https://api.github.com/pulls/8"}}
			]`))
	})
	defer server.Close()
	app.cfg.githubToken = "scoped-test-token"
	app.sessions["owner-session"] = session{email: ownerAddress, expiresAt: time.Now().Add(time.Hour)}

	request := httptest.NewRequest(http.MethodGet, "/api/github/issues", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	response := httptest.NewRecorder()
	app.routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("issue list status = %d: %s", response.Code, response.Body.String())
	}
	var result struct {
		Repository string        `json:"repository"`
		Issues     []githubIssue `json:"issues"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Repository != "247TaxiDriver/si-GIT-QOSAMI" || len(result.Issues) != 1 ||
		result.Issues[0].Number != 7 {
		t.Fatalf("unexpected issue list result: %#v", result)
	}

	unauthenticated := httptest.NewRequest(http.MethodGet, "/api/github/issues", nil)
	unauthenticatedResponse := httptest.NewRecorder()
	app.routes().ServeHTTP(unauthenticatedResponse, unauthenticated)
	if unauthenticatedResponse.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list status = %d, want 401", unauthenticatedResponse.Code)
	}
}

func TestGitHubIssueWritesAreOwnerOnlyAndRepositoryScoped(t *testing.T) {
	var requests atomic.Int32
	app, server := testApplication(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer scoped-test-token" {
			http.Error(w, "unexpected GitHub write", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			if r.URL.Path == "/repos/247TaxiDriver/si-GIT-QOSAMI/issues/13" {
				_, _ = w.Write([]byte(`{"number":13,"title":"Pull request","pull_request":{"url":"https://api.github.com/pulls/13"}}`))
				return
			}
			if r.URL.Path != "/repos/247TaxiDriver/si-GIT-QOSAMI/issues/12" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"number":12,"title":"Close this issue","state":"open"}`))
			return
		}
		requests.Add(1)
		if r.Method != http.MethodPatch || r.URL.Path != "/repos/247TaxiDriver/si-GIT-QOSAMI/issues/12" {
			http.Error(w, "unexpected GitHub method", http.StatusBadRequest)
			return
		}
		var input map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["state"] != "closed" {
			http.Error(w, "unexpected issue update body", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"number":12,"title":"Close this issue","state":"closed"}`))
	})
	defer server.Close()
	app.cfg.githubToken = "scoped-test-token"
	app.sessions["owner-session"] = session{email: ownerAddress, expiresAt: time.Now().Add(time.Hour)}

	request := httptest.NewRequest(http.MethodPatch, "/api/github/issues/12",
		strings.NewReader(`{"state":"closed"}`))
	request.Header.Set("Origin", app.cfg.origin.String())
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	response := httptest.NewRecorder()
	app.routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"closed"`) {
		t.Fatalf("owner update failed: %d %s", response.Code, response.Body.String())
	}

	invalidOrigin := httptest.NewRequest(http.MethodPatch, "/api/github/issues/12",
		strings.NewReader(`{"state":"open"}`))
	invalidOrigin.Header.Set("Origin", "https://attacker.example")
	invalidOrigin.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	invalidResponse := httptest.NewRecorder()
	app.routes().ServeHTTP(invalidResponse, invalidOrigin)
	if invalidResponse.Code != http.StatusForbidden || requests.Load() != 1 {
		t.Fatalf("invalid origin reached GitHub: status=%d requests=%d", invalidResponse.Code, requests.Load())
	}

	invalidState := httptest.NewRequest(http.MethodPatch, "/api/github/issues/12",
		strings.NewReader(`{"state":"deleted"}`))
	invalidState.Header.Set("Origin", app.cfg.origin.String())
	invalidState.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	invalidStateResponse := httptest.NewRecorder()
	app.routes().ServeHTTP(invalidStateResponse, invalidState)
	if invalidStateResponse.Code != http.StatusBadRequest || requests.Load() != 1 {
		t.Fatalf("invalid issue state was not rejected locally: status=%d requests=%d",
			invalidStateResponse.Code, requests.Load())
	}

	pullRequest := httptest.NewRequest(http.MethodPatch, "/api/github/issues/13",
		strings.NewReader(`{"state":"closed"}`))
	pullRequest.Header.Set("Origin", app.cfg.origin.String())
	pullRequest.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	pullRequestResponse := httptest.NewRecorder()
	app.routes().ServeHTTP(pullRequestResponse, pullRequest)
	if pullRequestResponse.Code != http.StatusBadRequest || requests.Load() != 1 {
		t.Fatalf("pull request was not excluded from issue management: status=%d writes=%d",
			pullRequestResponse.Code, requests.Load())
	}
}

func TestGitHubIssueCreationValidatesOwnerInput(t *testing.T) {
	var requests atomic.Int32
	app, server := testApplication(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/repos/247TaxiDriver/si-GIT-QOSAMI/issues" {
			http.Error(w, "unexpected GitHub request", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer scoped-test-token" {
			http.Error(w, "missing scoped token", http.StatusUnauthorized)
			return
		}
		var input map[string]string
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil ||
			input["title"] != "New issue" || input["body"] != "Describe the change" {
			http.Error(w, "unexpected issue body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":21,"title":"New issue","state":"open"}`))
	})
	defer server.Close()
	app.cfg.githubToken = "scoped-test-token"
	app.sessions["owner-session"] = session{email: ownerAddress, expiresAt: time.Now().Add(time.Hour)}

	request := httptest.NewRequest(http.MethodPost, "/api/github/issues",
		strings.NewReader(`{"title":"   ","body":"invalid title"}`))
	request.Header.Set("Origin", app.cfg.origin.String())
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	response := httptest.NewRecorder()
	app.routes().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || requests.Load() != 0 {
		t.Fatalf("invalid issue input reached GitHub: status=%d requests=%d", response.Code, requests.Load())
	}

	create := httptest.NewRequest(http.MethodPost, "/api/github/issues",
		strings.NewReader(`{"title":"New issue","body":"Describe the change"}`))
	create.Header.Set("Origin", app.cfg.origin.String())
	create.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "owner-session"})
	created := httptest.NewRecorder()
	app.routes().ServeHTTP(created, create)
	if created.Code != http.StatusCreated || requests.Load() != 1 {
		t.Fatalf("valid issue create failed: status=%d body=%s", created.Code, created.Body.String())
	}
}
