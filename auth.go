package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type uploadRecord struct {
	Key         string    `json:"key"`
	URL         string    `json:"url"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type mediaSession struct {
	ID        string
	CSRF      string
	Owner     string
	Account   string
	ExpiresAt time.Time
}

type sessionManager struct {
	mu       sync.Mutex
	lifetime time.Duration
	sessions map[string]*mediaSession
}

func newSessionManager(lifetime time.Duration) *sessionManager {
	return &sessionManager{lifetime: lifetime, sessions: make(map[string]*mediaSession)}
}

func (m *sessionManager) Create(owner, account string, now time.Time) (*mediaSession, error) {
	id, err := randomID(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randomID(24)
	if err != nil {
		return nil, err
	}
	session := &mediaSession{ID: id, CSRF: csrf, Owner: owner, Account: account, ExpiresAt: now.Add(m.lifetime)}
	m.mu.Lock()
	for key, candidate := range m.sessions {
		if !now.Before(candidate.ExpiresAt) {
			delete(m.sessions, key)
		}
	}
	m.sessions[id] = session
	m.mu.Unlock()
	copy := *session
	return &copy, nil
}

func (m *sessionManager) Get(id string, now time.Time) (*mediaSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[id]
	if !ok || !now.Before(session.ExpiresAt) {
		delete(m.sessions, id)
		return nil, false
	}
	copy := *session
	return &copy, true
}

func (m *sessionManager) Delete(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

// Match new-api's optional sk- prefix and channel suffix for quota accounting.
func ownerID(secret, key string) string {
	key, _, _ = strings.Cut(strings.TrimPrefix(key, "sk-"), "-")
	return fingerprint(secret, key)
}

func fingerprint(secret, key string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

type rateWindow struct {
	StartedAt time.Time
	Count     int
}

type rateLimiter struct {
	mu      sync.Mutex
	windows map[string]rateWindow
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{windows: make(map[string]rateWindow)}
}

func (l *rateLimiter) Allow(key string, limit int, duration time.Duration, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.windows) >= 4096 {
		for k, entry := range l.windows {
			if now.Sub(entry.StartedAt) >= time.Hour {
				delete(l.windows, k)
			}
		}
		if _, exists := l.windows[key]; !exists && len(l.windows) >= 4096 {
			return false
		}
	}
	window := l.windows[key]
	if window.StartedAt.IsZero() || now.Sub(window.StartedAt) >= duration {
		window = rateWindow{StartedAt: now}
	}
	if window.Count >= limit {
		return false
	}
	window.Count++
	l.windows[key] = window
	return true
}

func (l *rateLimiter) Reset(key string) {
	l.mu.Lock()
	delete(l.windows, key)
	l.mu.Unlock()
}

type newAPIClient struct {
	siteURL string
	client  *http.Client
}

func newNewAPIClient(siteURL string) *newAPIClient {
	return &newAPIClient{
		siteURL: siteURL,
		client:  &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (c *newAPIClient) Verify(ctx context.Context, site, apiKey string) (bool, error) {
	if site != c.siteURL {
		return false, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.siteURL+"/v1/models", nil)
	if err != nil {
		return false, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+apiKey)
	request.Header.Set("User-Agent", "zpika-tc/1.0")
	response, err := c.client.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return false, nil
	}
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return false, fmt.Errorf("new-api returned status %d", response.StatusCode)
	}
	var payload struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &payload) != nil || payload.Object != "list" || payload.Data == nil {
		return false, errors.New("invalid new-api verification response")
	}
	return true, nil
}

func validKeyFormat(key string) bool {
	if len(key) == 0 || len(key) > 512 {
		return false
	}
	for _, c := range key {
		if c <= 32 || c > 126 {
			return false
		}
	}
	return true
}

func (a *App) requireKey(next func(http.ResponseWriter, *http.Request, *mediaSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := a.clientIP(r)
		if !a.limiter.Allow("api:"+ip, 120, time.Minute, time.Now()) {
			writeJSON(w, 429, map[string]string{"error": "请求过于频繁"})
			return
		}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !validKeyFormat(key) {
			a.loginDenied(w)
			return
		}
		identity, err := a.authenticate(r.Context(), key)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": "暂时无法验证 API Key"})
			return
		}
		if identity == nil {
			a.loginDenied(w)
			return
		}
		next(w, r, identity)
	}
}
