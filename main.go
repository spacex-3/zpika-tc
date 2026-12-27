package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const siteOrigin = "https://vip.zpika.com"
const batchLimit = 10
const sessionCookieName = "__Host-media"

//go:embed web/*
var webFiles embed.FS

type appConfig struct {
	ListenAddr        string
	PublicOrigin      string
	AllowedHost       string
	TrustCloudflare   bool
	CookieSecure      bool
	SiteURL           string
	SiteLabel         string
	Retention         time.Duration
	SessionLifetime   time.Duration
	MaxUploadBytes    int64
	MaxFiles          int
	MaxBytes          int64
	SiteBytes         int64
	AccountBytes      int64
	BindingDir        string
	OwnerSecret       string
	UploadLimit       int
	UploadWindow      time.Duration
	CleanupInterval   time.Duration
	R2Endpoint        string
	R2Bucket          string
	R2PublicURL       string
	R2AccessKeyID     string
	R2SecretAccessKey string
}

type tokenVerifier interface {
	Verify(ctx context.Context, site, apiKey string) (bool, error)
}

type objectStore interface {
	Put(ctx context.Context, key, contentType string, size int64, body io.Reader, expiresAt time.Time) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, owner string) ([]uploadRecord, error)
	PublicURL(key string) string
}

type App struct {
	admin     *adminConsole
	config    appConfig
	sessions  *sessionManager
	verifier  tokenVerifier
	lookup    func(context.Context, [32]byte) (int64, error)
	usernames func(context.Context, []int64) (map[int64]string, error)
	quota     quotaIndex
	objects   objectStore
	limiter   *rateLimiter
	locks     [256]sync.Mutex
	batches   chan struct{}
	static    http.Handler
}

type loginRequest struct {
	Site   string `json:"site"`
	APIKey string `json:"api_key"`
}

type deleteRequest struct {
	Key string `json:"key"`
}

func main() {
	config, err := loadConfig()
	if err != nil {
		slog.Error("configuration error")
		os.Exit(1)
	}
	store, err := newR2Store(context.Background(), config)
	if err != nil {
		slog.Error("Storage initialization failed")
		os.Exit(1)
	}
	db, err := openLookup()
	if err != nil {
		slog.Error("account lookup unavailable")
		os.Exit(1)
	}
	defer db.Close()
	staticFS, err := fs.Sub(webFiles, "web")
	if err != nil {
		slog.Error("static file initialization failed")
		os.Exit(1)
	}
	app := &App{
		batches: make(chan struct{}, 2), config: config, sessions: newSessionManager(config.SessionLifetime),
		verifier:  newNewAPIClient(config.SiteURL),
		lookup:    db.lookup,
		usernames: db.usernames,
		objects:   store, limiter: newRateLimiter(), static: http.FileServer(http.FS(staticFS)),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	if err := app.rebuild(ctx); err != nil {
		slog.Error("quota inventory unavailable")
		os.Exit(1)
	}
	cancel()
	if os.Getenv("ADMIN_SECRET_FILE") != "" {
		app.admin, err = openAdmin(app)
		if err != nil {
			slog.Error("admin initialization failed")
			os.Exit(1)
		}
		defer app.admin.db.Close()
	}
	cleanupContext, cancelCleanup := context.WithCancel(context.Background())
	defer cancelCleanup()
	go app.cleanupLoop(cleanupContext)

	server := &http.Server{
		Addr: config.ListenAddr, Handler: app.routes(),
		ReadTimeout: 10 * time.Minute, WriteTimeout: 11 * time.Minute, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second,
	}
	slog.Info("media service listening", "address", config.ListenAddr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped")
		os.Exit(1)
	}
}

func loadConfig() (appConfig, error) {
	publicOrigin, err := canonicalOrigin(os.Getenv("PUBLIC_ORIGIN"))
	if err != nil {
		return appConfig{}, fmt.Errorf("PUBLIC_ORIGIN: %w", err)
	}
	maxFiles, err := envInt("MAX_FILES_PER_ACCOUNT", 30, 1, 10000)
	if err != nil {
		return appConfig{}, err
	}
	maxMB, err := envInt("MAX_MB_PER_ACCOUNT", 150, 1, 100000)
	if err != nil {
		return appConfig{}, err
	}
	siteMB, err := envInt("MAX_SITE_MB", 5000, 1, 10000000)
	if err != nil {
		return appConfig{}, err
	}
	accountMB, err := envInt("MAX_R2_ACCOUNT_MB", 0, 0, 10000000)
	if err != nil {
		return appConfig{}, err
	}
	secret, err := readRequiredSecret("OWNER_SECRET_FILE")
	if err != nil || len(secret) < 32 {
		return appConfig{}, errors.New("OWNER_SECRET_FILE must contain at least 32 random characters")
	}
	retentionHours, err := envInt("RETENTION_HOURS", 24, 1, 24*30)
	if err != nil {
		return appConfig{}, err
	}
	maxUploadMiB, err := envInt("MAX_UPLOAD_MIB", 95, 1, 95)
	if err != nil {
		return appConfig{}, err
	}
	sessionHours, err := envInt("SESSION_HOURS", 4, 1, 24)
	if err != nil {
		return appConfig{}, err
	}
	accessKey, err := readRequiredSecret("R2_ACCESS_KEY_ID_FILE")
	if err != nil {
		return appConfig{}, err
	}
	secretKey, err := readRequiredSecret("R2_SECRET_ACCESS_KEY_FILE")
	if err != nil {
		return appConfig{}, err
	}
	endpoint, err := canonicalOrigin(os.Getenv("R2_ENDPOINT"))
	if err != nil {
		return appConfig{}, fmt.Errorf("R2_ENDPOINT: %w", err)
	}
	publicURL, err := canonicalOrigin(os.Getenv("R2_PUBLIC_URL"))
	if err != nil || publicURL == publicOrigin {
		return appConfig{}, errors.New("R2_PUBLIC_URL must be a separate HTTPS origin")
	}
	config := appConfig{
		ListenAddr: envOr("LISTEN_ADDR", ":8080"), PublicOrigin: publicOrigin,
		AllowedHost: strings.TrimPrefix(publicOrigin, "https://"), TrustCloudflare: envBool("TRUST_CLOUDFLARE", false),
		CookieSecure: true, SiteURL: siteOrigin, MaxFiles: maxFiles, MaxBytes: int64(maxMB) * 1000000, OwnerSecret: secret,
		SiteLabel: envOr("NEW_API_SITE_LABEL", "ZPika VIP"), Retention: time.Duration(retentionHours) * time.Hour,
		SessionLifetime: time.Duration(sessionHours) * time.Hour, MaxUploadBytes: int64(maxUploadMiB) << 20,
		UploadLimit: 60, UploadWindow: time.Hour, CleanupInterval: 15 * time.Minute,
		SiteBytes: int64(siteMB) * 1000000, AccountBytes: int64(accountMB) * 1000000, BindingDir: "/var/lib/tc",
		R2Endpoint: endpoint, R2Bucket: strings.TrimSpace(os.Getenv("R2_BUCKET")), R2PublicURL: publicURL,
		R2AccessKeyID: accessKey, R2SecretAccessKey: secretKey,
	}
	if config.R2Endpoint == "" || config.R2Bucket == "" || config.R2PublicURL == "" {
		return appConfig{}, errors.New("R2_ENDPOINT, R2_BUCKET, and R2_PUBLIC_URL are required")
	}
	return config, nil
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func envBool(name string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	return err == nil && parsed
}

func envInt(name string, fallback, minimum, maximum int) (int, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < minimum || parsed > maximum {
		return 0, fmt.Errorf("%s must be between %d and %d", name, minimum, maximum)
	}
	return parsed, nil
}

func readRequiredSecret(envName string) (string, error) {
	path := strings.TrimSpace(os.Getenv(envName))
	if path == "" {
		return "", fmt.Errorf("%s is required", envName)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", envName, err)
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", fmt.Errorf("%s is empty", envName)
	}
	return value, nil
}

func canonicalOrigin(raw string) (string, error) {
	parsed, err := url.ParseRequestURI(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.ForceQuery || strings.ContainsAny(raw, "#?") || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("must be an HTTPS origin without a path")
	}
	return parsed.String(), nil
}

func randomID(bytesCount int) (string, error) {
	data := make([]byte, bytesCount)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil || decoder.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式无效"})
		return false
	}
	return true
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	if a.admin != nil {
		a.adminRoutes(mux)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"site": a.config.SiteURL, "site_label": a.config.SiteLabel, "hours": int(a.config.Retention.Hours()),
		})
	})
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/logout", a.requireSession(a.logout))
	mux.HandleFunc("GET /api/session", a.requireSession(a.sessionInfo))
	mux.HandleFunc("GET /api/files", a.requireSession(a.listFiles))
	mux.HandleFunc("POST /api/files", a.requireSession(a.uploadFile))
	mux.HandleFunc("DELETE /api/files", a.requireSession(a.deleteFile))
	mux.HandleFunc("GET /v1/files", a.requireKey(a.listFiles))
	mux.HandleFunc("POST /v1/files", a.requireKey(a.uploadFile))
	mux.HandleFunc("DELETE /v1/files", a.requireKey(a.deleteFile))
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", a.static))
	mux.HandleFunc("GET /", a.serveIndex)
	return a.securityHeaders(mux)
}

func (a *App) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil && !strings.Contains(a.config.AllowedHost, ":") {
			host = h
		}
		if a.config.AllowedHost != "" && host != a.config.AllowedHost {
			http.Error(w, "invalid host", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' "+a.config.R2PublicURL+"; media-src 'self' "+a.config.R2PublicURL+"; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

func versionPage(file string, assets ...string) (string, error) {
	data, err := webFiles.ReadFile("web/" + file)
	if err != nil {
		return "", err
	}
	page := string(data)
	for _, name := range assets {
		asset, err := webFiles.ReadFile("web/" + name)
		if err != nil {
			return "", err
		}
		hash := sha256.Sum256(asset)
		path := "/assets/" + name
		page = strings.ReplaceAll(page, path, fmt.Sprintf("%s?v=%x", path, hash[:8]))
	}
	return page, nil
}

var indexPage = sync.OnceValues(func() (string, error) { return versionPage("index.html", "app.js", "styles.css") })

func (a *App) serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := indexPage()
	if err != nil {
		http.Error(w, "page unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, data)
}

func (a *App) clientIP(r *http.Request) string {
	if a.config.TrustCloudflare {
		if value := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(value) != nil {
			return value
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (a *App) validOrigin(r *http.Request) bool {
	return r.Header.Get("Origin") == a.config.PublicOrigin
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	if !a.validOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "请求验证失败"})
		return
	}
	ip := a.clientIP(r)
	if !a.limiter.Allow("login:"+ip, 8, 15*time.Minute, time.Now()) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "尝试次数过多，请稍后再试"})
		return
	}
	var request loginRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	request.Site = strings.TrimRight(strings.TrimSpace(request.Site), "/")
	request.APIKey = strings.TrimSpace(request.APIKey)
	if request.Site != a.config.SiteURL || !validKeyFormat(request.APIKey) {
		a.loginDenied(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	identity, err := a.authenticate(ctx, request.APIKey)
	request.APIKey = ""
	if err != nil {
		slog.Warn("new-api verification unavailable")
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "暂时无法验证 API Key，请稍后重试"})
		return
	}
	if identity == nil {
		a.loginDenied(w)
		return
	}
	session, err := a.sessions.Create(identity.Owner, identity.Account, time.Now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "登录失败，请重试"})
		return
	}
	if old, err := r.Cookie(sessionCookieName); err == nil {
		a.sessions.Delete(old.Value)
	}
	slog.Info("login accepted")
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: session.ID, Path: "/", MaxAge: int(a.config.SessionLifetime.Seconds()),
		HttpOnly: true, Secure: a.config.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
	a.limiter.Reset("login:" + ip)
	writeJSON(w, http.StatusOK, a.sessionResponse(session))
}

func (a *App) loginDenied(w http.ResponseWriter) {
	slog.Warn("login denied")
	writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "站点或 API Key 无效"})
}

func (a *App) requireSession(next func(http.ResponseWriter, *http.Request, *mediaSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先登录"})
			return
		}
		session, ok := a.sessions.Get(cookie.Value, time.Now())
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "登录已过期，请重新登录"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !a.validOrigin(r) || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(session.CSRF)) != 1 {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "请求验证失败"})
				return
			}
		}
		next(w, r, session)
	}
}

func (a *App) sessionResponse(session *mediaSession) map[string]any {
	return map[string]any{
		"limits": a.limits(), "authenticated": true, "csrf_token": session.CSRF, "expires_at": session.ExpiresAt.Unix(),
		"site": a.config.SiteURL, "site_label": a.config.SiteLabel,
		"retention_hours": int(a.config.Retention.Hours()), "max_upload_bytes": a.config.MaxUploadBytes,
	}
}

func (a *App) sessionInfo(w http.ResponseWriter, _ *http.Request, session *mediaSession) {
	writeJSON(w, http.StatusOK, a.sessionResponse(session))
}

func (a *App) logout(w http.ResponseWriter, r *http.Request, session *mediaSession) {
	a.sessions.Delete(session.ID)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: a.config.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) cleanupLoop(ctx context.Context) {
	run := func() {
		cleanupContext, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		count, err := a.deleteExpired(cleanupContext, time.Now().UTC())
		if err != nil {
			slog.Error("expired object cleanup failed")
			return
		}
		if count > 0 {
			slog.Info("expired objects deleted", "count", count)
		}
	}
	run()
	ticker := time.NewTicker(a.config.CleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

func mediaType(value string) string {
	parsed, _, err := mime.ParseMediaType(value)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed)
}
