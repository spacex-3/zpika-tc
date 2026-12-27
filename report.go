package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"strconv"
	"strings"
	"time"
)

type cloudStats struct {
	Updated               time.Time
	Sample                time.Time
	Buckets               int
	Objects               int64
	BucketBytes           int64
	AllBytes              int64
	Peaks                 []int64
	Dates                 []string
	ClassA, ClassB, Other int64
	Details               []bucketStats
}

type bucketStats struct {
	Label          string
	Sample         time.Time
	Bytes, Objects int64
	Peaks          []*int64
}

type event struct {
	Owner, Kind string
	Size        int64
}

func (c *adminConsole) identify(owner string, uid int64) error {
	id := []byte(strconv.FormatInt(uid, 10))
	var known bool
	err := c.db.View(func(tx *bolt.Tx) error {
		known = bytes.Equal(tx.Bucket([]byte("owners")).Get([]byte(owner)), id)
		return nil
	})
	if err != nil || known {
		return err
	}
	return c.db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("owners")).Put([]byte(owner), id) })
}

func (c *adminConsole) record(items []uploadRecord) error {
	return c.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("uploads"))
		for _, item := range items {
			match := uploadKey.FindStringSubmatch(item.Key)
			if match == nil {
				continue
			}
			stamp := strings.TrimPrefix(item.Key, rootPrefix+match[1]+"/")[:19]
			hash := sha256.Sum256([]byte(item.Key))
			key := append([]byte(stamp), hash[:]...)
			if b.Get(key) != nil {
				continue
			}
			kind, _, _ := strings.Cut(item.ContentType, "/")
			value, err := json.Marshal(event{match[1], kind, item.Size})
			if err != nil {
				return err
			}
			if err := b.Put(key, value); err != nil {
				return err
			}
		}
		return nil
	})
}

type usageRow struct {
	ID                           string
	Username                     string
	Images, Videos, Audio, Files int
	Bytes, Current               int64
	Last                         int64
}

func (a *App) report(ctx context.Context, from, to time.Time, uid int64, kind string) (map[string]any, error) {
	c := a.admin
	rows := map[string]*usageRow{}
	q := &a.quota
	q.Lock()
	now := time.Now()
	current := make([]uploadRecord, 0, len(q.items))
	for _, item := range q.items {
		if now.Before(item.ExpiresAt) {
			current = append(current, item)
		}
	}
	used, reserved := q.used, q.reserved
	q.Unlock()
	var since string
	err := c.db.View(func(tx *bolt.Tx) error {
		since = string(tx.Bucket([]byte("meta")).Get([]byte("start")))
		owners := tx.Bucket([]byte("owners"))
		rowFor := func(owner string) *usageRow {
			id := string(owners.Get([]byte(owner)))
			if uid != 0 && id != strconv.FormatInt(uid, 10) {
				return nil
			}
			if rows[id] == nil {
				rows[id] = &usageRow{ID: id}
			}
			return rows[id]
		}
		for _, v := range current {
			if kind != "" && !strings.HasPrefix(v.ContentType, kind+"/") {
				continue
			}
			if row := rowFor(v.Key[len(rootPrefix) : len(rootPrefix)+64]); row != nil {
				row.Current += v.Size
				row.Files++
			}
		}
		cursor := tx.Bucket([]byte("uploads")).Cursor()
		end := fmt.Appendf(nil, "%019d", to.UnixNano())
		for k, v := cursor.Seek(fmt.Appendf(nil, "%019d", from.UnixNano())); k != nil && bytes.Compare(k, end) < 0; k, v = cursor.Next() {
			var e event
			if err := json.Unmarshal(v, &e); err != nil {
				return err
			}
			if kind != "" && kind != e.Kind {
				continue
			}
			row := rowFor(e.Owner)
			if row == nil {
				continue
			}
			switch e.Kind {
			case "image":
				row.Images++
			case "video":
				row.Videos++
			case "audio":
				row.Audio++
			}
			stamp, err := strconv.ParseInt(string(k[:19]), 10, 64)
			if err != nil {
				return err
			}
			row.Last = stamp / 1e6
			row.Bytes += e.Size
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	report := map[string]any{"rows": rows, "used": used, "reserved": reserved, "capacity": a.config.SiteBytes, "since": since, "incomplete": c.incomplete.Load(), "now": now}
	// Resolve only visible accounts, after releasing the statistics read transaction.
	ids := make([]int64, 0, len(rows))
	for key := range rows {
		if id, err := strconv.ParseInt(key, 10, 64); err == nil && id > 0 && strconv.FormatInt(id, 10) == key {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		names, err := a.usernames(ctx, ids)
		if err != nil {
			report["usernames_unavailable"] = true
		} else {
			for _, id := range ids {
				rows[strconv.FormatInt(id, 10)].Username = names[id]
			}
		}
	}
	return report, nil
}
