package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
)

const adminCookie = "__Host-tc-admin"

type adminConsole struct {
	db         *bolt.DB
	secret     [32]byte
	sessions   *sessionManager
	limiter    *rateLimiter
	incomplete atomic.Bool
}

func openAdmin(a *App) (*adminConsole, error) {
	key, err := readRequiredSecret("ADMIN_SECRET_FILE")
	if err != nil || len(key) < 32 {
		return nil, errors.New("invalid admin secret")
	}
	db, err := bolt.Open(filepath.Join(a.config.BindingDir, "usage.db"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	c := &adminConsole{db: db, secret: sha256.Sum256([]byte(key)), sessions: newSessionManager(time.Hour), limiter: newRateLimiter()}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{"uploads", "owners", "meta"} {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return err
			}
		}
		meta := tx.Bucket([]byte("meta"))
		if meta.Get([]byte("start")) == nil {
			return meta.Put([]byte("start"), []byte(time.Now().UTC().Format(time.RFC3339)))
		}
		return nil
	})
	if err == nil {
		items := make([]uploadRecord, 0, len(a.quota.items))
		for _, v := range a.quota.items {
			items = append(items, v)
		}
		err = c.record(items)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return c, nil
}

var adminPage = sync.OnceValues(func() (string, error) { return versionPage("admin.html", "admin.js", "admin.css") })

func (a *App) adminRoutes(m *http.ServeMux) {
	m.Handle("GET /admin/{$}", http.RedirectHandler("/admin", http.StatusFound))
	m.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		page, err := adminPage()
		if err != nil {
			http.Error(w, "unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, page)
	})
	c := a.admin
	m.HandleFunc("POST /admin/login", func(w http.ResponseWriter, r *http.Request) {
		if !a.validOrigin(r) {
			writeJSON(w, 403, nil)
			return
		}
		ip := a.clientIP(r)
		if !c.limiter.Allow(ip, 6, 15*time.Minute, time.Now()) {
			writeJSON(w, 429, nil)
			return
		}
		var body struct {
			Password string `json:"password"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		h := sha256.Sum256([]byte(body.Password))
		if subtle.ConstantTimeCompare(h[:], c.secret[:]) != 1 {
			writeJSON(w, 401, nil)
			return
		}
		s, err := c.sessions.Create("", "", time.Now())
		if err != nil {
			writeJSON(w, 500, nil)
			return
		}
		if old, err := r.Cookie(adminCookie); err == nil {
			c.sessions.Delete(old.Value)
		}
		c.limiter.Reset(ip)
		setAdminCookie(w, s.ID, 3600)
		writeJSON(w, 200, true)
	})
	m.HandleFunc("POST /admin/logout", func(w http.ResponseWriter, r *http.Request) {
		if !a.validOrigin(r) || r.Header.Get("X-TC-Admin") != "1" {
			writeJSON(w, 403, nil)
			return
		}
		if old, err := r.Cookie(adminCookie); err == nil {
			c.sessions.Delete(old.Value)
		}
		setAdminCookie(w, "", -1)
		writeJSON(w, 200, true)
	})
	m.HandleFunc("GET /admin/usage", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(adminCookie)
		if err != nil {
			writeJSON(w, 401, nil)
			return
		}
		if _, ok := c.sessions.Get(cookie.Value, time.Now()); !ok {
			writeJSON(w, 401, nil)
			return
		}
		query := r.URL.Query()
		start, e1 := time.Parse(time.RFC3339, query.Get("from"))
		end, e2 := time.Parse(time.RFC3339, query.Get("to"))
		id := query.Get("uid")
		uid, e3 := strconv.ParseInt(id, 10, 64)
		kind := query.Get("kind")
		if e1 != nil || e2 != nil || !end.After(start) || end.Sub(start) > 91*24*time.Hour || (id != "" && (e3 != nil || uid <= 0)) || (kind != "" && kind != "image" && kind != "video" && kind != "audio") {
			writeJSON(w, 400, nil)
			return
		}
		report, err := a.report(r.Context(), start, end, uid, kind)
		if err != nil {
			writeJSON(w, 503, nil)
			return
		}
		cloud := a.cloudSnapshot()
		if cloud != nil {
			report["cloud"] = cloud
		}
		a.quota.Lock()
		report["guard"] = a.guardLocked(cloud, time.Now())
		a.quota.Unlock()
		writeJSON(w, 200, report)
	})
}

func (a *App) cloudSnapshot() *cloudStats {
	var cloud cloudStats
	b, err := os.ReadFile(filepath.Join(a.config.BindingDir, "r2.json"))
	if err != nil || json.Unmarshal(b, &cloud) != nil || cloud.Updated.IsZero() || len(cloud.Peaks) != 30 || len(cloud.Dates) != 30 {
		return nil
	}
	return &cloud
}

func setAdminCookie(w http.ResponseWriter, v string, age int) {
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: v, Path: "/", MaxAge: age, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}
