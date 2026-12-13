package main

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errSiteFull = errors.New("site capacity reached")
var errAccountPaused = errors.New("storage account paused")

// One writer replica. R2 holds the inventory, the private volume only retains
// opaque owner -> account bindings. Old v2 URLs remain valid.
type quotaIndex struct {
	sync.Mutex
	accounts       map[string]string
	items          map[string]uploadRecord
	used, reserved int64
}

func (a *App) rebuild(ctx context.Context) error {
	items, err := a.objects.List(ctx, "")
	if err != nil {
		return err
	}
	q := &a.quota
	q.items = make(map[string]uploadRecord)
	q.accounts = make(map[string]string)
	for _, item := range items {
		parts := uploadKey.FindStringSubmatch(item.Key)
		if parts == nil {
			continue
		}
		owner := parts[1]
		q.items[item.Key] = item
		q.used += item.Size
		if _, ok := q.accounts[owner]; ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(a.config.BindingDir, owner))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := hex.DecodeString(string(data)); err != nil || len(data) != 64 {
			return errors.New("invalid account binding")
		}
		q.accounts[owner] = string(data)
	}
	return nil
}

func (a *App) bind(s *mediaSession) error {
	defer a.lockOwner(s.Account)()
	q := &a.quota
	q.Lock()
	defer q.Unlock()
	if account, ok := q.accounts[s.Owner]; ok {
		if account != s.Account {
			return errors.New("account mismatch")
		}
		return nil
	}
	if dir := a.config.BindingDir; dir != "" {
		name := filepath.Join(dir, s.Owner)
		if err := os.WriteFile(name+".tmp", []byte(s.Account), 0600); err != nil {
			return err
		}
		if err := os.Rename(name+".tmp", name); err != nil {
			return err
		}
	}
	q.accounts[s.Owner] = s.Account
	return nil
}

func (q *quotaIndex) inventory(s *mediaSession) ([]uploadRecord, int64) {
	q.Lock()
	defer q.Unlock()
	now := time.Now()
	var items []uploadRecord
	var total int64
	for key, item := range q.items {
		owner := key[len(rootPrefix) : len(rootPrefix)+64]
		if (owner == s.Owner || q.accounts[owner] == s.Account) && now.Before(item.ExpiresAt) {
			items = append(items, item)
			total += item.Size
		}
	}
	slices.SortFunc(items, func(i, j uploadRecord) int {
		return strings.Compare(i.Key[len(rootPrefix)+65:], j.Key[len(rootPrefix)+65:])
	})
	return items, total
}

func visible(items []uploadRecord, owner string) []uploadRecord {
	out := make([]uploadRecord, 0, len(items))
	for _, item := range items {
		if strings.HasPrefix(item.Key, rootPrefix+owner+"/") {
			out = append(out, item)
		}
	}
	slices.Reverse(out)
	return out
}

type uploadGuard struct {
	Limit, Estimate int64
	State           string
}

// The shared bucket sample already includes older TC files. Count in-flight
// writes and newer objects, without assuming recent deletes have propagated.
func (a *App) guardLocked(c *cloudStats, now time.Time) uploadGuard {
	g := uploadGuard{Limit: a.config.AccountBytes, State: "off"}
	if g.Limit == 0 {
		return g
	}
	g.State = "unknown"
	fresh := func(t time.Time) bool { return !t.After(now.Add(5*time.Minute)) && now.Sub(t) <= 3*time.Hour }
	if c == nil || c.Buckets < 1 || len(c.Details) != c.Buckets || !fresh(c.Sample) || !fresh(c.Updated) {
		return g
	}
	for _, b := range c.Details {
		if !fresh(b.Sample) || b.Bytes < 0 || b.Bytes > c.AllBytes-g.Estimate {
			return g
		}
		g.Estimate += b.Bytes
	}
	if g.Estimate != c.AllBytes {
		return g
	}
	if g.Estimate >= g.Limit {
		g.State = "paused"
		return g
	}
	g.Estimate += a.quota.reserved
	for key, item := range a.quota.items {
		start := len(rootPrefix) + 65
		stamp, err := strconv.ParseInt(key[start:start+19], 10, 64)
		if err != nil || stamp >= c.Sample.UnixNano() {
			g.Estimate += item.Size
		}
	}
	g.State = "open"
	if g.Estimate >= g.Limit {
		g.State = "paused"
	}
	return g
}

func (a *App) reserve(size int64) error {
	var cloud *cloudStats
	if a.config.AccountBytes > 0 {
		cloud = a.cloudSnapshot()
	}
	q := &a.quota
	q.Lock()
	defer q.Unlock()
	g := a.guardLocked(cloud, time.Now())
	if g.State != "off" && (g.State != "open" || size > g.Limit-g.Estimate) {
		return errAccountPaused
	}
	if q.used+q.reserved+size > a.config.SiteBytes {
		return errSiteFull
	}
	q.reserved += size
	return nil
}

func (q *quotaIndex) commit(size int64, items []uploadRecord) {
	q.Lock()
	defer q.Unlock()
	q.reserved -= size
	for _, item := range items {
		q.items[item.Key] = item
		q.used += item.Size
	}
}

func (a *App) removeObject(ctx context.Context, key string) error {
	if err := a.objects.Delete(ctx, key); err != nil {
		return err
	}
	q := &a.quota
	q.Lock()
	defer q.Unlock()
	q.used -= q.items[key].Size
	delete(q.items, key)
	return nil
}

func (a *App) deleteExpired(ctx context.Context, now time.Time) (int, error) {
	q := &a.quota
	q.Lock()
	var keys []string
	for key, item := range q.items {
		if !now.Before(item.ExpiresAt) {
			keys = append(keys, key)
		}
	}
	q.Unlock()
	var failed error
	deleted := 0
	for _, key := range keys {
		if err := a.removeObject(ctx, key); err != nil {
			failed = err
			continue
		}
		deleted++
	}
	return deleted, failed
}
