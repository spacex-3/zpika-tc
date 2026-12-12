package main

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

var errSiteFull = errors.New("site capacity reached")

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

func (q *quotaIndex) reserve(size, limit int64) bool {
	q.Lock()
	defer q.Unlock()
	if q.used+q.reserved+size > limit {
		return false
	}
	q.reserved += size
	return true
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
