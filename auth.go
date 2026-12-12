package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	IP        string
	ExpiresAt time.Time
	Uploads   map[string]uploadRecord
}

type sessionManager struct {
	mu       sync.Mutex
	lifetime time.Duration
	sessions map[string]*mediaSession
}

func newSessionManager(lifetime time.Duration) *sessionManager {
	return &sessionManager{lifetime: lifetime, sessions: make(map[string]*mediaSession)}
}

func (m *sessionManager) Create(ip string, now time.Time) (*mediaSession, error) {
	id, err := randomID(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randomID(24)
	if err != nil {
		return nil, err
	}
	session := &mediaSession{ID: id, CSRF: csrf, IP: ip, ExpiresAt: now.Add(m.lifetime), Uploads: make(map[string]uploadRecord)}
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

func (m *sessionManager) AddUpload(id string, record uploadRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if session := m.sessions[id]; session != nil {
		if len(session.Uploads) >= 100 {
			var oldestKey string
			var oldestTime time.Time
			for key, item := range session.Uploads {
				if oldestTime.IsZero() || item.ExpiresAt.Before(oldestTime) {
					oldestKey, oldestTime = key, item.ExpiresAt
				}
			}
			delete(session.Uploads, oldestKey)
		}
		session.Uploads[record.Key] = record
	}
}

func (m *sessionManager) Uploads(id string) []uploadRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := make([]uploadRecord, 0)
	if session := m.sessions[id]; session != nil {
		items = make([]uploadRecord, 0, len(session.Uploads))
		for _, item := range session.Uploads {
			if time.Now().Before(item.ExpiresAt) {
				items = append(items, item)
			}
		}
	}
	return items
}

func (m *sessionManager) OwnsUpload(id, key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[id]
	if session == nil {
		return false
	}
	_, ok := session.Uploads[key]
	return ok
}

func (m *sessionManager) RemoveUpload(id, key string) {
	m.mu.Lock()
	if session := m.sessions[id]; session != nil {
		delete(session.Uploads, key)
	}
	m.mu.Unlock()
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
		Object string          `json:"object"`
		Data   json.RawMessage `json:"data"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 32<<10))
	if err := decoder.Decode(&payload); err != nil {
		return false, errors.New("invalid new-api verification response")
	}
	if payload.Object != "list" || payload.Data == nil {
		return false, errors.New("invalid new-api verification response")
	}
	var models []json.RawMessage
	if err := json.Unmarshal(payload.Data, &models); err != nil {
		return false, errors.New("invalid new-api verification response")
	}
	return true, nil
}
