package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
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

func (s *fakeObjectStore) List(_ context.Context, owner string) ([]uploadRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []uploadRecord{}
	for key, data := range s.objects {
		if strings.HasPrefix(key, rootPrefix+owner+"/") {
			out = append(out, uploadRecord{Key: key, Size: int64(len(data)), ContentType: s.types[key], ExpiresAt: time.Now().Add(time.Hour)})
		}
	}
	return out, nil
}

func (s *fakeObjectStore) DeleteExpired(_ context.Context, _ time.Time) (int, error) {
	return 0, nil
}

func (s *fakeObjectStore) PublicURL(key string) string {
	return "https://media.example/" + key
}

func testApp(verifier tokenVerifier, store objectStore) *App {
	return &App{
		batches: make(chan struct{}, 2), config: appConfig{MaxFiles: 30, MaxBytes: 150000000,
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
	session, err := app.sessions.Create(ownerID("", "sample"), time.Now())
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

func TestBrowserUploadReturnsCurrentInventory(t *testing.T) {
	store := newFakeObjectStore()
	app := testApp(&fakeVerifier{valid: true}, store)
	app.config.MaxFiles = 2
	session, err := app.sessions.Create(ownerID("", "sample"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var previous string
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest("POST", "https://tc.example/api/files", strings.NewReader("GIF89a"))
		req.Header.Set("Origin", "https://tc.example")
		req.Header.Set("X-CSRF-Token", session.CSRF)
		req.Header.Set("X-File-Extension", ".gif")
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
		res := httptest.NewRecorder()
		app.routes().ServeHTTP(res, req)
		var result struct {
			uploadRecord
			Items []uploadRecord `json:"items"`
		}
		if res.Code != 201 || json.Unmarshal(res.Body.Bytes(), &result) != nil ||
			len(result.Items) != min(i+1, 2) || result.Items[0] != result.uploadRecord ||
			(i > 0 && result.Items[1].Key != previous) {
			t.Fatalf("unexpected inventory at upload %d: %s", i, res.Body)
		}
		previous = result.Key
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
			t.Error("unexpected verification request")
		}
		if r.Header.Get("New-Api-User") != "" || r.Header.Get("Content-Type") != "" {
			t.Errorf("verification request included administrator or body headers")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			t.Errorf("verification request must not have a body")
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

func TestKeyQuotaAndIsolation(t *testing.T) {
	store := newFakeObjectStore()
	a := testApp(&fakeVerifier{valid: true}, store)
	a.config.MaxFiles = 2
	a.config.MaxBytes = 12
	api := func(key string, n int) uploadRecord {
		req := httptest.NewRequest("POST", "https://tc.example/v1/files", strings.NewReader("GIF89a"+strings.Repeat("a", n-6)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-File-Extension", ".gif")
		res := httptest.NewRecorder()
		a.routes().ServeHTTP(res, req)
		var item uploadRecord
		if res.Code != 201 || json.Unmarshal(res.Body.Bytes(), &item) != nil || !uploadKey.MatchString(item.Key) {
			t.Fatal(res.Code, res.Body)
		}
		return item
	}
	first := api("sk-one", 6)
	second := api("one", 6)
	other := api("sk-two", 6)
	if len(store.objects) != 3 {
		t.Fatal("exact limit evicted early")
	}
	third := api("sk-one", 6)
	if store.objects[first.Key] != nil || store.objects[second.Key] == nil {
		t.Fatal("did not remove oldest file")
	}
	a = testApp(&fakeVerifier{valid: true}, store)
	a.config.MaxBytes = 12
	last := api("one", 7)
	if len(store.objects) != 2 || store.objects[last.Key] == nil || store.objects[other.Key] == nil || store.objects[third.Key] != nil {
		t.Fatal("wrong size eviction after restart")
	}
	session, err := a.sessions.Create(ownerID("", "sk-one"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, csrf string) int {
		req := httptest.NewRequest(method, "https://tc.example/api/"+path, strings.NewReader(fmt.Sprintf(`{"key":%q}`, other.Key)))
		req.Header.Set("Origin", "https://tc.example")
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
		res := httptest.NewRecorder()
		a.routes().ServeHTTP(res, req)
		if method == "GET" && res.Code == 200 && (!strings.Contains(res.Body.String(), last.Key) || strings.Contains(res.Body.String(), other.Key)) {
			t.Fatal("incorrect browser inventory")
		}
		return res.Code
	}
	if request("GET", "files", "") != 200 || request("DELETE", "files", session.CSRF) != 404 || request("POST", "logout", "") != 403 || request("POST", "logout", session.CSRF) != 200 || request("GET", "files", "") != 401 {
		t.Fatal("session or isolation failure")
	}
}

func TestMultipartBatch(t *testing.T) {
	store := newFakeObjectStore()
	a := testApp(&fakeVerifier{valid: true}, store)
	for _, n := range []int{10, 11} {
		var buf bytes.Buffer
		m := multipart.NewWriter(&buf)
		for range n {
			p, err := m.CreateFormFile("file", "sample.wav")
			if err != nil {
				t.Fatal(err)
			}
			io.WriteString(p, "RIFF0000WAVE")
		}
		m.Close()
		req := httptest.NewRequest("POST", "https://tc.example/v1/files", &buf)
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("Authorization", "Bearer sk-example")
		res := httptest.NewRecorder()
		a.routes().ServeHTTP(res, req)
		if (n == 10 && res.Code != 201) || (n == 11 && res.Code != 400) || len(store.objects) != 10 {
			t.Fatal(n, res.Code, len(store.objects))
		}
	}
}

func TestModelListAndExpiry(t *testing.T) {
	for _, body := range []string{`{"object":"list","data":null}`, `{"object":"list"}`, `{"error":"denied"}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
		valid, err := newNewAPIClient(server.URL).Verify(t.Context(), server.URL, "test")
		server.Close()
		if err == nil || valid {
			t.Fatal("accepted malformed model list")
		}
	}
	m := newSessionManager(time.Hour)
	now := time.Now()
	session, err := m.Create("owner", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Get(session.ID, now.Add(time.Hour)); ok {
		t.Fatal("expired session accepted")
	}
}
