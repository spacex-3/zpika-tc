package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

type lookupDB struct{ *sql.DB }

func openLookup() (*lookupDB, error) {
	dsn, err := readRequiredSecret("LOOKUP_DSN_FILE")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(3)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(15 * time.Minute)
	l := &lookupDB{db}
	// Check function access and connectivity even on an empty installation.
	if _, err = l.lookup(context.Background(), [32]byte{}); err != nil {
		db.Close()
		return nil, err
	}
	return l, nil
}

func (l *lookupDB) lookup(ctx context.Context, digest [32]byte) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var id sql.NullInt64
	err := l.QueryRowContext(ctx, "SELECT tc_private.account_for($1::bytea)", digest[:]).Scan(&id)
	return id.Int64, err
}

func (l *lookupDB) usernames(ctx context.Context, ids []int64) (map[int64]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := l.QueryContext(ctx, "SELECT id, username FROM tc_private.usernames_for($1::bigint[])", pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[int64]string, len(ids))
	for rows.Next() {
		var id int64
		var username string
		if err := rows.Scan(&id, &username); err != nil {
			return nil, err
		}
		names[id] = username
	}
	return names, rows.Err()
}

func (a *App) authenticate(ctx context.Context, key string) (*mediaSession, error) {
	valid, err := a.verifier.Verify(ctx, a.config.SiteURL, key)
	if err != nil || !valid {
		return nil, err
	}
	raw, _, _ := strings.Cut(strings.TrimPrefix(key, "sk-"), "-")
	if raw == "" {
		return nil, nil
	}
	uid, err := a.lookup(ctx, sha256.Sum256([]byte(raw)))
	if err != nil || uid <= 0 {
		return nil, err
	}
	identity := &mediaSession{Owner: ownerID(a.config.OwnerSecret, key), Account: fingerprint(a.config.OwnerSecret, "account\x00"+strconv.FormatInt(uid, 10))}
	if err = a.bind(identity); err != nil {
		return nil, errors.New("account binding failed")
	}
	if a.admin != nil {
		if err := a.admin.identify(identity.Owner, uid); err != nil {
			return nil, errors.New("identity unavailable")
		}
	}
	return identity, nil
}
