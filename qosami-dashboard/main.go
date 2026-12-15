package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/*
var webFiles embed.FS

const (
	sessionCookieName = "qosami_session"
	sessionDuration   = 8 * time.Hour
	maxJSONBody       = 16 * 1024
)

var (
	githubOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	githubRepoPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
)

type config struct {
	origin        *url.URL
	ownerEmail    string
	supabaseURL   *url.URL
	supabaseAnon  string
	githubToken   string
	githubRepo    string
	githubAPIURL  *url.URL
	gitlabToken   string
	gitlabBaseURL *url.URL
	listenAddress string
}

type session struct {
	email     string
	expiresAt time.Time
}

type application struct {
	cfg       config
	client    *http.Client
	mu        sync.Mutex
	sessions  map[string]session
	loginHits map[string][]time.Time
	statusMu  sync.RWMutex
	monitorMu sync.Mutex
	statuses  []integrationStatus
	checkedAt time.Time
}

type jsonResponse map[string]any

type integrationStatus struct {
	Provider string `json:"provider"`
	State    string `json:"state"`
	Identity string `json:"identity,omitempty"`
	Detail   string `json:"detail"`
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal("dashboard configuration is invalid; see README.md for required environment variables")
	}

	app := &application{
		cfg: cfg,
		client: &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		sessions:  make(map[string]session),
		loginHits: make(map[string][]time.Time),
	}
	server := &http.Server{
		Addr:              cfg.listenAddress,
		Handler:           app.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 * 1024,
	}

	log.Printf("QOSami dashboard listening on %s", cfg.listenAddress)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go app.monitor(ctx)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("dashboard server stopped")
	}
}

func loadConfig() (config, error) {
	var cfg config
	var err error

	cfg.origin, err = parseBaseURL(os.Getenv("DASHBOARD_ORIGIN"), true)
	if err != nil {
		return cfg, err
	}
	if strings.EqualFold(cfg.origin.Hostname(), "dashboard.example.com") {
		return cfg, errors.New("replace the dashboard origin placeholder")
	}
	cfg.ownerEmail = strings.ToLower(strings.TrimSpace(os.Getenv("OWNER_EMAIL")))
	if !validEmail(cfg.ownerEmail) {
		return cfg, errors.New("invalid owner email")
	}
	cfg.supabaseURL, err = parseBaseURL(os.Getenv("SUPABASE_URL"), false)
	if err != nil {
		return cfg, err
	}
	if cfg.supabaseURL.Path != "" || strings.EqualFold(cfg.supabaseURL.Hostname(), "your_project_ref.supabase.co") {
		return cfg, errors.New("replace the Supabase URL placeholder")
	}
	cfg.supabaseAnon = strings.TrimSpace(os.Getenv("SUPABASE_ANON_KEY"))
	if cfg.supabaseAnon == "" || strings.ContainsAny(cfg.supabaseAnon, "\r\n") ||
		cfg.supabaseAnon == "replace-with-the-public-anon-key" {
		return cfg, errors.New("missing Supabase anon key")
	}
	cfg.githubToken = strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY_TOKEN"))
	cfg.githubRepo = strings.TrimSpace(os.Getenv("QOSAMI_GITHUB_REPOSITORY"))
	if cfg.githubRepo == "" {
		cfg.githubRepo = "247TaxiDriver/si-GIT-QOSAMI"
	}
	if !validGitHubRepository(cfg.githubRepo) {
		return cfg, errors.New("invalid GitHub repository")
	}
	cfg.githubAPIURL, _ = url.Parse("https://api.github.com")
	cfg.gitlabToken = strings.TrimSpace(os.Getenv("GITLAB_READ_TOKEN"))
	if strings.ContainsAny(cfg.githubToken+cfg.gitlabToken, "\r\n") {
		return cfg, errors.New("invalid provider token")
	}
	gitlabURL := strings.TrimSpace(os.Getenv("GITLAB_BASE_URL"))
	if gitlabURL == "" {
		gitlabURL = "https://gitlab.com"
	}
	cfg.gitlabBaseURL, err = parseBaseURL(gitlabURL, false)
	if err != nil {
		return cfg, err
	}
	cfg.listenAddress = strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if cfg.listenAddress == "" {
		cfg.listenAddress = "127.0.0.1:8765"
	}
	host, _, err := net.SplitHostPort(cfg.listenAddress)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return cfg, errors.New("dashboard must listen on a loopback address")
	}
	return cfg, nil
}

func parseBaseURL(raw string, origin bool) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("invalid URL")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
		return nil, errors.New("HTTPS is required")
	}
	if origin && parsed.Path != "" && parsed.Path != "/" {
		return nil, errors.New("dashboard origin must not contain a path")
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		parsed.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		parsed.Host = "[" + host + "]"
	} else {
		parsed.Host = host
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed, nil
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

func validGitHubRepository(repository string) bool {
	parts := strings.Split(repository, "/")
	return len(parts) == 2 &&
		githubOwnerPattern.MatchString(parts[0]) &&
		githubRepoPattern.MatchString(parts[1]) &&
		parts[1] != "." && parts[1] != ".."
}

func validEmail(email string) bool {
	if email == "" || len(email) > 254 || strings.ContainsAny(email, "\r\n ") {
		return false
	}
	parsed, err := mail.ParseAddress(email)
	return err == nil && parsed.Address == email
}

func (a *application) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /api/me", a.handleMe)
	mux.HandleFunc("POST /api/login", a.handleLogin)
	mux.HandleFunc("POST /api/auth/callback", a.handleAuthCallback)
	mux.HandleFunc("POST /api/logout", a.handleLogout)
	mux.HandleFunc("GET /api/integrations", a.handleIntegrations)
	mux.HandleFunc("GET /api/github/issues", a.handleGitHubIssues)
	mux.HandleFunc("POST /api/github/issues", a.handleCreateGitHubIssue)
	mux.HandleFunc("PATCH /api/github/issues/{number}", a.handleUpdateGitHubIssue)

	static, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic("embedded dashboard assets are missing")
	}
	index, err := fs.ReadFile(static, "index.html")
	if err != nil {
		panic("embedded dashboard index is missing")
	}
	mux.HandleFunc("GET /auth/callback", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(index)
	})
	mux.Handle("GET /", http.FileServer(http.FS(static)))
	return a.securityHeaders(mux)
}

func (a *application) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'")
		if a.cfg.origin.Scheme == "https" {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (a *application) handleMe(w http.ResponseWriter, r *http.Request) {
	current, ok := a.currentSession(w, r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, jsonResponse{"error": "authentication_required"})
		return
	}
	writeJSON(w, http.StatusOK, jsonResponse{
		"email":             current.email,
		"github_repository": a.cfg.githubRepo,
	})
}

func (a *application) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !a.requireOrigin(w, r) {
		return
	}
	if !a.allowLogin(r) {
		writeJSON(w, http.StatusTooManyRequests, jsonResponse{"error": "try_again_later"})
		return
	}
	var body struct {
		Email string `json:"email"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if subtle.ConstantTimeCompare([]byte(email), []byte(a.cfg.ownerEmail)) != 1 {
		writeJSON(w, http.StatusAccepted, jsonResponse{"message": "If the address is authorized, a sign-in link will be sent."})
		return
	}

	redirect := a.cfg.origin.String() + "/auth/callback"
	endpoint := a.supabaseEndpoint("/auth/v1/otp")
	query := endpoint.Query()
	query.Set("redirect_to", redirect)
	endpoint.RawQuery = query.Encode()
	payload := map[string]any{"email": email, "create_user": false}
	response, err := a.supabaseRequest(r.Context(), http.MethodPost, endpoint, payload)
	if err != nil {
		log.Printf("Supabase sign-in request failed")
		writeJSON(w, http.StatusAccepted, jsonResponse{"message": "If the address is authorized, a sign-in link will be sent."})
		return
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		log.Printf("Supabase sign-in request returned a non-success status")
		writeJSON(w, http.StatusAccepted, jsonResponse{"message": "If the address is authorized, a sign-in link will be sent."})
		return
	}
	writeJSON(w, http.StatusAccepted, jsonResponse{"message": "If the address is authorized, a sign-in link will be sent."})
}

func (a *application) handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	if !a.requireOrigin(w, r) {
		return
	}
	if !a.allowLogin(r) {
		writeJSON(w, http.StatusTooManyRequests, jsonResponse{"error": "try_again_later"})
		return
	}
	var body struct {
		TokenHash   string `json:"token_hash"`
		AccessToken string `json:"access_token"`
		Type        string `json:"type"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	hasTokenHash := body.TokenHash != ""
	hasAccessToken := body.AccessToken != ""
	if hasTokenHash == hasAccessToken || (body.Type != "email" && body.Type != "magiclink") ||
		(hasTokenHash && (len(body.TokenHash) < 20 || len(body.TokenHash) > 2048 || strings.ContainsAny(body.TokenHash, "\r\n"))) ||
		(hasAccessToken && (len(body.AccessToken) < 20 || len(body.AccessToken) > 8192 || strings.ContainsAny(body.AccessToken, "\r\n"))) {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_sign_in_link"})
		return
	}

	var verifiedEmail string
	expiresIn := int(time.Hour.Seconds())
	if hasTokenHash {
		endpoint := a.supabaseEndpoint("/auth/v1/verify")
		payload := map[string]string{"token_hash": body.TokenHash, "type": body.Type}
		response, err := a.supabaseRequest(r.Context(), http.MethodPost, endpoint, payload)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "sign_in_verification_failed"})
			return
		}
		defer response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			writeJSON(w, http.StatusUnauthorized, jsonResponse{"error": "invalid_sign_in_link"})
			return
		}
		var verified struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
			User        struct {
				Email string `json:"email"`
			} `json:"user"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, maxJSONBody)).Decode(&verified); err != nil ||
			verified.AccessToken == "" || verified.ExpiresIn <= 0 {
			writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "sign_in_verification_failed"})
			return
		}
		verifiedEmail = verified.User.Email
		expiresIn = verified.ExpiresIn
	} else {
		var err error
		verifiedEmail, err = a.validateAccessToken(r.Context(), body.AccessToken)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, jsonResponse{"error": "invalid_sign_in_link"})
			return
		}
	}
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(verifiedEmail)), []byte(a.cfg.ownerEmail)) != 1 {
		writeJSON(w, http.StatusForbidden, jsonResponse{"error": "owner_account_required"})
		return
	}
	sessionID, err := randomHex(32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, jsonResponse{"error": "session_creation_failed"})
		return
	}
	lifetime := time.Duration(expiresIn) * time.Second
	if lifetime <= 0 || lifetime > sessionDuration {
		lifetime = sessionDuration
	}
	expiresAt := time.Now().Add(lifetime)
	a.mu.Lock()
	if len(a.sessions) >= 64 {
		for id, existing := range a.sessions {
			if !time.Now().Before(existing.expiresAt) {
				delete(a.sessions, id)
			}
		}
		if len(a.sessions) >= 64 {
			a.mu.Unlock()
			writeJSON(w, http.StatusServiceUnavailable, jsonResponse{"error": "session_limit_reached"})
			return
		}
	}
	a.sessions[sessionID] = session{email: a.cfg.ownerEmail, expiresAt: expiresAt}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sessionID,
		Path:     "/",
		Expires:  expiresAt,
		MaxAge:   int(lifetime.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, jsonResponse{
		"email":             a.cfg.ownerEmail,
		"github_repository": a.cfg.githubRepo,
	})
}

func (a *application) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !a.requireOrigin(w, r) {
		return
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		a.mu.Lock()
		delete(a.sessions, cookie.Value)
		a.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, jsonResponse{"ok": true})
}

func (a *application) handleIntegrations(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.currentSession(w, r); !ok {
		writeJSON(w, http.StatusUnauthorized, jsonResponse{"error": "authentication_required"})
		return
	}
	a.statusMu.RLock()
	stale := time.Since(a.checkedAt) > 5*time.Minute
	a.statusMu.RUnlock()
	if r.URL.Query().Get("refresh") == "1" || stale {
		a.refreshStatuses(r.Context())
	}
	a.statusMu.RLock()
	statuses := append([]integrationStatus(nil), a.statuses...)
	checkedAt := a.checkedAt
	a.statusMu.RUnlock()
	writeJSON(w, http.StatusOK, jsonResponse{
		"integrations": statuses,
		"mode":         "owner_scoped_github_issue_writes",
		"checked_at":   checkedAt.UTC().Format(time.RFC3339),
	})
}

type githubIssue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	HTMLURL   string    `json:"html_url"`
	UpdatedAt time.Time `json:"updated_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	PullRequest json.RawMessage `json:"pull_request,omitempty"`
}

func (a *application) handleGitHubIssues(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.currentSession(w, r); !ok {
		writeJSON(w, http.StatusUnauthorized, jsonResponse{"error": "authentication_required"})
		return
	}
	if a.cfg.githubToken == "" {
		writeJSON(w, http.StatusServiceUnavailable, jsonResponse{"error": "github_repository_token_not_configured"})
		return
	}
	state := r.URL.Query().Get("state")
	if state == "" {
		state = "open"
	}
	if state != "open" && state != "closed" && state != "all" {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_issue_state"})
		return
	}
	endpoint := a.githubRepositoryEndpoint("/issues")
	query := endpoint.Query()
	query.Set("state", state)
	query.Set("per_page", "50")
	query.Set("sort", "updated")
	query.Set("direction", "desc")
	endpoint.RawQuery = query.Encode()
	response, err := a.githubRequest(r.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_request_failed"})
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_request_failed"})
		return
	}
	var issues []githubIssue
	if err := json.NewDecoder(io.LimitReader(response.Body, maxJSONBody*16)).Decode(&issues); err != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_response_invalid"})
		return
	}
	filtered := make([]githubIssue, 0, len(issues))
	for _, issue := range issues {
		if len(issue.PullRequest) == 0 || string(issue.PullRequest) == "null" {
			filtered = append(filtered, issue)
		}
	}
	writeJSON(w, http.StatusOK, jsonResponse{"repository": a.cfg.githubRepo, "issues": filtered})
}

func (a *application) handleCreateGitHubIssue(w http.ResponseWriter, r *http.Request) {
	if !a.requireOwnerAndOrigin(w, r) {
		return
	}
	if a.cfg.githubToken == "" {
		writeJSON(w, http.StatusServiceUnavailable, jsonResponse{"error": "github_repository_token_not_configured"})
		return
	}
	var input struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	input.Title = strings.TrimSpace(input.Title)
	if input.Title == "" || len(input.Title) > 256 || len(input.Body) > 12_000 {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_issue"})
		return
	}
	response, err := a.githubRequest(r.Context(), http.MethodPost, a.githubRepositoryEndpoint("/issues"), input)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_request_failed"})
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_write_failed"})
		return
	}
	var issue githubIssue
	if err := json.NewDecoder(io.LimitReader(response.Body, maxJSONBody*2)).Decode(&issue); err != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_response_invalid"})
		return
	}
	log.Printf("owner created GitHub issue #%d in %s", issue.Number, a.cfg.githubRepo)
	writeJSON(w, http.StatusCreated, issue)
}

func (a *application) handleUpdateGitHubIssue(w http.ResponseWriter, r *http.Request) {
	if !a.requireOwnerAndOrigin(w, r) {
		return
	}
	if a.cfg.githubToken == "" {
		writeJSON(w, http.StatusServiceUnavailable, jsonResponse{"error": "github_repository_token_not_configured"})
		return
	}
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_issue_number"})
		return
	}
	var input struct {
		Title *string `json:"title"`
		Body  *string `json:"body"`
		State *string `json:"state"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if input.Title == nil && input.Body == nil && input.State == nil {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "no_issue_changes"})
		return
	}
	if input.Title != nil {
		*input.Title = strings.TrimSpace(*input.Title)
		if *input.Title == "" || len(*input.Title) > 256 {
			writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_issue_title"})
			return
		}
	}
	if input.Body != nil && len(*input.Body) > 12_000 {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_issue_body"})
		return
	}
	if input.State != nil && *input.State != "open" && *input.State != "closed" {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_issue_state"})
		return
	}
	path := fmt.Sprintf("/issues/%d", number)
	endpoint := a.githubRepositoryEndpoint(path)
	lookup, err := a.githubRequest(r.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_request_failed"})
		return
	}
	if lookup.StatusCode != http.StatusOK {
		_ = lookup.Body.Close()
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_issue_lookup_failed"})
		return
	}
	var existing githubIssue
	decodeErr := json.NewDecoder(io.LimitReader(lookup.Body, maxJSONBody*2)).Decode(&existing)
	_ = lookup.Body.Close()
	if decodeErr != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_response_invalid"})
		return
	}
	if len(existing.PullRequest) > 0 && string(existing.PullRequest) != "null" {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "pull_requests_are_not_managed_here"})
		return
	}
	response, err := a.githubRequest(r.Context(), http.MethodPatch, endpoint, input)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_request_failed"})
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_write_failed"})
		return
	}
	var issue githubIssue
	if err := json.NewDecoder(io.LimitReader(response.Body, maxJSONBody*2)).Decode(&issue); err != nil {
		writeJSON(w, http.StatusBadGateway, jsonResponse{"error": "github_response_invalid"})
		return
	}
	log.Printf("owner updated GitHub issue #%d in %s", issue.Number, a.cfg.githubRepo)
	writeJSON(w, http.StatusOK, issue)
}

func (a *application) requireOwnerAndOrigin(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := a.currentSession(w, r); !ok {
		writeJSON(w, http.StatusUnauthorized, jsonResponse{"error": "authentication_required"})
		return false
	}
	return a.requireOrigin(w, r)
}

func (a *application) githubRepositoryEndpoint(suffix string) *url.URL {
	endpoint := *a.cfg.githubAPIURL
	parts := strings.SplitN(a.cfg.githubRepo, "/", 2)
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") +
		"/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + suffix
	return &endpoint
}

func (a *application) githubRequest(ctx context.Context, method string, endpoint *url.URL, payload any) (*http.Response, error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.githubToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "QOSAMI-Control-Room")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return a.client.Do(req)
}

func (a *application) monitor(ctx context.Context) {
	a.refreshStatuses(ctx)
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.refreshStatuses(ctx)
		}
	}
}

func (a *application) refreshStatuses(parent context.Context) {
	a.monitorMu.Lock()
	defer a.monitorMu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()

	statuses := make([]integrationStatus, 3)
	var wait sync.WaitGroup
	wait.Add(len(statuses))
	go func() { defer wait.Done(); statuses[0] = a.checkGitHub(ctx) }()
	go func() { defer wait.Done(); statuses[1] = a.checkGitLab(ctx) }()
	go func() { defer wait.Done(); statuses[2] = a.checkSupabase(ctx) }()
	wait.Wait()

	a.statusMu.Lock()
	a.statuses = statuses
	a.checkedAt = time.Now()
	a.statusMu.Unlock()
}

func (a *application) checkGitHub(ctx context.Context) integrationStatus {
	if a.cfg.githubToken == "" {
		return integrationStatus{Provider: "GitHub", State: "not_configured", Detail: "Add a repository-scoped token with Issues read/write permission to the server environment."}
	}
	endpoint := a.githubRepositoryEndpoint("")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return integrationStatus{Provider: "GitHub", State: "error", Detail: "Could not create API request."}
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.githubToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "QOSAMI-Control-Room")
	return a.requestIdentity("GitHub", req, "full_name")
}

func (a *application) checkGitLab(ctx context.Context) integrationStatus {
	if a.cfg.gitlabToken == "" {
		return integrationStatus{Provider: "GitLab", State: "not_configured", Detail: "Add a read_user token to the server environment."}
	}
	endpoint := a.cfg.gitlabBaseURL.String() + "/api/v4/user"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return integrationStatus{Provider: "GitLab", State: "error", Detail: "Could not create API request."}
	}
	req.Header.Set("PRIVATE-TOKEN", a.cfg.gitlabToken)
	return a.requestIdentity("GitLab", req, "username")
}

func (a *application) checkSupabase(ctx context.Context) integrationStatus {
	endpoint := *a.cfg.supabaseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/auth/v1/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return integrationStatus{Provider: "Supabase", State: "error", Detail: "Could not create API request."}
	}
	req.Header.Set("apikey", a.cfg.supabaseAnon)
	response, err := a.client.Do(req)
	if err != nil {
		return integrationStatus{Provider: "Supabase", State: "error", Detail: "Health check failed."}
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return integrationStatus{Provider: "Supabase", State: "error", Detail: "Health check failed."}
	}
	return integrationStatus{Provider: "Supabase", State: "connected", Detail: "Auth service is reachable; this check does not use an admin key."}
}

func (a *application) requestIdentity(provider string, req *http.Request, identityField string) integrationStatus {
	response, err := a.client.Do(req)
	if err != nil {
		return integrationStatus{Provider: provider, State: "error", Detail: "Read-only connection check failed."}
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return integrationStatus{Provider: provider, State: "error", Detail: "Read-only connection check failed; verify token scope and server configuration."}
	}
	var identity map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(response.Body, maxJSONBody)).Decode(&identity); err != nil {
		return integrationStatus{Provider: provider, State: "error", Detail: "Provider returned an invalid response."}
	}
	var name string
	if raw, ok := identity[identityField]; ok {
		_ = json.Unmarshal(raw, &name)
	}
	detail := "Read-only identity check succeeded."
	if provider == "GitHub" {
		detail = "Repository access verified. Issue management is available to the signed-in owner."
	}
	return integrationStatus{Provider: provider, State: "connected", Identity: name, Detail: detail}
}

func (a *application) supabaseEndpoint(path string) *url.URL {
	endpoint := *a.cfg.supabaseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + path
	return &endpoint
}

func (a *application) supabaseRequest(ctx context.Context, method string, endpoint *url.URL, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("apikey", a.cfg.supabaseAnon)
	return a.client.Do(req)
}

func (a *application) validateAccessToken(ctx context.Context, token string) (string, error) {
	endpoint := a.supabaseEndpoint("/auth/v1/user")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("apikey", a.cfg.supabaseAnon)
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := a.client.Do(req)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", errors.New("Supabase rejected the access token")
	}
	var user struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxJSONBody)).Decode(&user); err != nil {
		return "", err
	}
	if !validEmail(user.Email) {
		return "", errors.New("Supabase returned an invalid user")
	}
	return user.Email, nil
}

func (a *application) currentSession(w http.ResponseWriter, r *http.Request) (session, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return session{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	current, ok := a.sessions[cookie.Value]
	if !ok || !time.Now().Before(current.expiresAt) {
		delete(a.sessions, cookie.Value)
		return session{}, false
	}
	if subtle.ConstantTimeCompare([]byte(current.email), []byte(a.cfg.ownerEmail)) != 1 {
		delete(a.sessions, cookie.Value)
		return session{}, false
	}
	return current, true
}

func (a *application) requireOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") != a.cfg.origin.String() {
		writeJSON(w, http.StatusForbidden, jsonResponse{"error": "origin_not_allowed"})
		return false
	}
	return true
}

func (a *application) allowLogin(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if remoteIP := net.ParseIP(host); remoteIP != nil && remoteIP.IsLoopback() {
		if proxyIP := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); proxyIP != nil {
			host = proxyIP.String()
		}
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.loginHits) >= 1024 {
		for address, hits := range a.loginHits {
			if len(hits) == 0 || now.Sub(hits[len(hits)-1]) >= time.Minute {
				delete(a.loginHits, address)
			}
		}
		if len(a.loginHits) >= 1024 {
			return false
		}
	}
	recent := a.loginHits[host][:0]
	for _, hit := range a.loginHits[host] {
		if now.Sub(hit) < time.Minute {
			recent = append(recent, hit)
		}
	}
	if len(recent) >= 5 {
		a.loginHits[host] = recent
		return false
	}
	a.loginHits[host] = append(recent, now)
	return true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	if r.Body == nil {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_request"})
		return false
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_request"})
		return false
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, http.StatusBadRequest, jsonResponse{"error": "invalid_request"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func randomHex(bytes int) (string, error) {
	value := make([]byte, bytes)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}
