package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeVerifier struct {
	valid bool
	err   error
	key   string
}

func (v *fakeVerifier) Verify(_ context.Context, _ string, key string) (bool, error) {
	v.key = key
	return v.valid, v.err
}

type fakeObjectStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	types   map[string]string
}

func newFakeObjectStore() *fakeObjectStore {
	return &fakeObjectStore{objects: make(map[string][]byte), types: make(map[string]string)}
}

func (s *fakeObjectStore) Put(_ context.Context, key, contentType string, size int64, body io.Reader, _ time.Time) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return io.ErrUnexpectedEOF
	}
	s.mu.Lock()
	s.objects[key], s.types[key] = data, contentType
	s.mu.Unlock()
	return nil
}

func (s *fakeObjectStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	delete(s.objects, key)
	delete(s.types, key)
	s.mu.Unlock()
	return nil
}

func (s *fakeObjectStore) DeleteExpired(_ context.Context, _ time.Time) (int, error) {
	return 0, nil
}

func (s *fakeObjectStore) PublicURL(key string) string {
	return "https://media.example/" + key
}

func testApp(verifier tokenVerifier, store objectStore) *App {
	return &App{
		config: appConfig{
			PublicOrigin: "https://tc.example", AllowedHost: "tc.example", CookieSecure: true,
			SiteURL: "https://api.example", SiteLabel: "Test API",
			Retention: 24 * time.Hour, SessionLifetime: 4 * time.Hour, MaxUploadBytes: 95 << 20,
			UploadLimit: 60, UploadWindow: time.Hour, R2PublicURL: "https://media.example",
		},
		sessions: newSessionManager(4 * time.Hour), verifier: verifier, objects: store,
		limiter: newRateLimiter(), static: http.NotFoundHandler(),
	}
}

func TestLoginCreatesSessionWithoutKeepingAPIKeyInResponse(t *testing.T) {
	verifier := &fakeVerifier{valid: true}
	app := testApp(verifier, newFakeObjectStore())
	body := `{"site":"https://api.example","api_key":"sk-customer-secret"}`
	request := httptest.NewRequest(http.MethodPost, "https://tc.example/api/login", strings.NewReader(body))
	request.Header.Set("Origin", "https://tc.example")
	request.Header.Set("Content-Type", "application/json")
	request.Host = "tc.example"
	recorder := httptest.NewRecorder()

	app.routes().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if verifier.key != "sk-customer-secret" {
		t.Fatalf("verifier received unexpected key")
	}
	if strings.Contains(recorder.Body.String(), "customer-secret") {
		t.Fatalf("login response exposed the API key")
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie does not have the expected security attributes")
	}
}

func TestLoginUsesGenericFailureForInvalidAPIKey(t *testing.T) {
	app := testApp(&fakeVerifier{}, newFakeObjectStore())
	body := `{"site":"https://api.example","api_key":"sk-customer-secret"}`
	request := httptest.NewRequest(http.MethodPost, "https://tc.example/api/login", strings.NewReader(body))
	request.Header.Set("Origin", "https://tc.example")
	request.Host = "tc.example"
	recorder := httptest.NewRecorder()

	app.routes().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recorder.Code)
	}
	if strings.Contains(recorder.Body.String(), "customer-secret") {
		t.Fatalf("failure response disclosed verification details")
	}
}

func TestAuthenticatedUploadValidatesContentAndStoresExactBytes(t *testing.T) {
	store := newFakeObjectStore()
	app := testApp(&fakeVerifier{valid: true}, store)
	session, err := app.sessions.Create("192.0.2.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	png := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte{0}, 32)...)
	request := httptest.NewRequest(http.MethodPost, "https://tc.example/api/files", bytes.NewReader(png))
	request.Host = "tc.example"
	request.Header.Set("Origin", "https://tc.example")
	request.Header.Set("X-CSRF-Token", session.CSRF)
	request.Header.Set("X-File-Extension", ".png")
	request.Header.Set("Content-Type", "image/png")
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
	recorder := httptest.NewRecorder()

	app.routes().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var result uploadRecord
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	stored := store.objects[result.Key]
	if !bytes.Equal(stored, png) {
		t.Fatalf("stored bytes differ from uploaded file")
	}
	if result.ContentType != "image/png" || !strings.HasPrefix(result.URL, "https://media.example/tc/") {
		t.Fatalf("unexpected upload response: %+v", result)
	}
}

func TestValidateMediaRejectsExecutableContentWithImageExtension(t *testing.T) {
	_, err := validateMedia(".png", "image/png", []byte("<script>alert(1)</script>"))
	if err == nil {
		t.Fatal("expected non-media content to be rejected")
	}
}

func TestNewAPIClientUsesCustomerCredentialWithModelsEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-customer-secret" {
			t.Fatalf("unexpected verification request")
		}
		if r.Header.Get("New-Api-User") != "" || r.Header.Get("Content-Type") != "" {
			t.Fatalf("verification request included administrator or body headers")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			t.Fatalf("verification request must not have a body")
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": []any{}})
	}))
	defer server.Close()
	client := newNewAPIClient(server.URL)

	valid, err := client.Verify(context.Background(), server.URL, "sk-customer-secret")
	if err != nil || !valid {
		t.Fatalf("unexpected verification result valid=%v err=%v", valid, err)
	}
}

func TestNewAPIClientTreatsUnauthorizedAsInvalid(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid key"})
	}))
	defer server.Close()

	valid, err := newNewAPIClient(server.URL).Verify(context.Background(), server.URL, "sk-invalid")
	if err != nil || valid {
		t.Fatalf("expected invalid key without upstream error, valid=%v err=%v", valid, err)
	}
}

func TestDeleteRejectsKeysOutsideTemporaryMediaPrefix(t *testing.T) {
	store := &r2Store{}
	for _, key := range []string{"other/file.png", "tc/v1/123/file.png", "tc/v1/9999999999/../../file.png"} {
		if err := store.Delete(context.Background(), key); err == nil {
			t.Fatalf("expected key %q to be rejected", key)
		}
	}
}
