package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func (a *App) limits() map[string]any {
	return map[string]any{"max_files": a.config.MaxFiles, "max_bytes": a.config.MaxBytes, "batch": batchLimit, "max_upload_bytes": a.config.MaxUploadBytes, "retention_hours": int(a.config.Retention.Hours())}
}

// Writes and reads for an owner share a lock in the single service replica.
func (a *App) lockOwner(owner string) func() {
	lock := &a.locks[owner[0]^owner[1]<<4]
	lock.Lock()
	return lock.Unlock
}

func storageError(w http.ResponseWriter) {
	slog.Error("storage operation failed")
	writeJSON(w, 502, map[string]string{"error": "存储服务暂时不可用，请刷新文件列表后重试"})
}

func (a *App) listFiles(w http.ResponseWriter, r *http.Request, s *mediaSession) {
	defer a.lockOwner(s.Account)()
	items, total := a.quota.inventory(s)
	writeJSON(w, 200, map[string]any{"items": visible(items, s.Owner), "used_bytes": total, "used_files": len(items), "limits": a.limits()})
}

func (a *App) deleteFile(w http.ResponseWriter, r *http.Request, s *mediaSession) {
	var req deleteRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	parts := uploadKey.FindStringSubmatch(req.Key)
	if parts == nil || parts[1] != s.Owner {
		writeJSON(w, 404, map[string]string{"error": "文件不存在"})
		return
	}
	defer a.lockOwner(s.Account)()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := a.removeObject(ctx, req.Key); err != nil {
		storageError(w)
		return
	}
	items, total := a.quota.inventory(s)
	writeJSON(w, 200, map[string]any{"ok": true, "used_files": len(items), "used_bytes": total})
}

type incomingFile struct {
	ext, kind string
	size      int64
	body      io.Reader
}

func prepareFile(w http.ResponseWriter, body io.Reader, size int64, ext, kind string) (incomingFile, bool) {
	prefix := make([]byte, min(512, size))
	if _, err := io.ReadFull(body, prefix); err != nil {
		writeJSON(w, 400, map[string]string{"error": "无法读取文件"})
		return incomingFile{}, false
	}
	ext = strings.ToLower(ext)
	detected, err := validateMedia(ext, kind, prefix)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return incomingFile{}, false
	}
	return incomingFile{ext, detected, size, io.MultiReader(bytes.NewReader(prefix), body)}, true
}

func (a *App) uploadFile(w http.ResponseWriter, r *http.Request, s *mediaSession) {
	limit := min(a.config.MaxUploadBytes, a.config.MaxBytes)
	var files []incomingFile
	multi := mediaType(r.Header.Get("Content-Type")) == "multipart/form-data"
	if multi {
		select {
		case a.batches <- struct{}{}:
			defer func() { <-a.batches }()
		default:
			writeJSON(w, 429, map[string]string{"error": "批量上传繁忙，请稍后重试"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit+(256<<10))
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			writeJSON(w, 400, map[string]string{"error": "表单无效或请求超出大小限制"})
			return
		}
		defer r.MultipartForm.RemoveAll()
		parts := r.MultipartForm.File["file"]
		if len(r.MultipartForm.File) != 1 || len(parts) < 1 || len(parts) > min(batchLimit, a.config.MaxFiles) || len(r.MultipartForm.Value) != 0 {
			writeJSON(w, 400, map[string]string{"error": "请使用 file 字段，每批 1 至 10 个文件，且不能超过账号文件上限"})
			return
		}
		for _, p := range parts {
			if p.Size <= 0 || p.Size > limit {
				writeJSON(w, 413, map[string]string{"error": "文件为空或本批文件过大"})
				return
			}
			limit -= p.Size
			f, err := p.Open()
			if err != nil {
				storageError(w)
				return
			}
			defer f.Close()
			file, ok := prepareFile(w, f, p.Size, filepath.Ext(p.Filename), p.Header.Get("Content-Type"))
			if !ok {
				return
			}
			files = append(files, file)
		}
	} else {
		if r.ContentLength <= 0 || r.ContentLength > limit {
			writeJSON(w, 413, map[string]string{"error": "请提供有效的文件长度，且不能超过大小上限"})
			return
		}
		file, ok := prepareFile(w, http.MaxBytesReader(w, r.Body, limit), r.ContentLength, r.Header.Get("X-File-Extension"), r.Header.Get("Content-Type"))
		if !ok {
			return
		}
		files = append(files, file)
	}
	for range files {
		if !a.limiter.Allow("upload:"+s.Account, a.config.UploadLimit, a.config.UploadWindow, time.Now()) {
			writeJSON(w, 429, map[string]string{"error": "上传过于频繁，请稍后再试"})
			return
		}
	}
	defer a.lockOwner(s.Account)()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	result, err := a.storeFiles(ctx, s, files)
	if errors.Is(err, errAccountPaused) {
		writeJSON(w, 507, map[string]string{"error": "图床存储保护中，暂时无法上传这批文件，请稍后再试"})
		return
	}
	if errors.Is(err, errSiteFull) {
		writeJSON(w, 507, map[string]string{"error": "图床空间已满，请稍后再试"})
		return
	}
	if err != nil {
		storageError(w)
		return
	}
	if multi {
		writeJSON(w, 201, map[string]any{"items": result.created, "removed": result.removed})
		return
	}
	if r.URL.Path == "/api/files" {
		// Reuse the inventory under the owner lock, avoiding another R2 list request.
		items, total := a.quota.inventory(s)
		writeJSON(w, 201, struct {
			uploadRecord
			Items     []uploadRecord `json:"items"`
			UsedBytes int64          `json:"used_bytes"`
			UsedFiles int            `json:"used_files"`
		}{result.created[0], visible(items, s.Owner), total, len(items)})
		return
	}
	writeJSON(w, 201, result.created[0])
}

type uploadResult struct {
	created []uploadRecord
	removed int
}

// Commit the new objects before evicting older ones. The caller holds the owner lock.
func (a *App) storeFiles(ctx context.Context, s *mediaSession, files []incomingFile) (uploadResult, error) {
	old, total := a.quota.inventory(s)
	var size int64
	for _, file := range files {
		size += file.size
	}
	if err := a.reserve(size); err != nil {
		return uploadResult{}, err
	}
	created := make([]uploadRecord, 0, len(files))
	defer func() { a.quota.commit(size, created) }()
	committed := false
	defer func() {
		if committed || len(created) == 0 {
			return
		}
		rollback, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		created = slices.DeleteFunc(created, func(item uploadRecord) bool {
			if err := a.objects.Delete(rollback, item.Key); err != nil {
				slog.Error("upload rollback failed")
				return false
			}
			return true
		})
	}()
	var previous int64
	for _, file := range files {
		id, err := randomID(18)
		if err != nil {
			return uploadResult{}, err
		}
		now := time.Now().UTC()
		previous = max(previous+1, now.UnixNano())
		expiry := now.Add(a.config.Retention).Truncate(time.Second)
		key := fmt.Sprintf("%s%s/%019d-%d-%s%s", rootPrefix, s.Owner, previous, expiry.Unix(), id, file.ext)
		created = append(created, uploadRecord{Key: key, ContentType: file.kind, Size: file.size, URL: a.objects.PublicURL(key), ExpiresAt: expiry})
		// Include ambiguous writes in rollback, e.g. when the R2 response was lost.
		if err := a.objects.Put(ctx, key, file.kind, file.size, file.body, expiry); err != nil {
			return uploadResult{}, err
		}
		total += file.size
	}
	removed := 0
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	for len(old)+len(created) > a.config.MaxFiles || total > a.config.MaxBytes {
		if err := a.removeObject(cleanup, old[0].Key); err != nil {
			return uploadResult{}, err
		}
		total -= old[0].Size
		old = old[1:]
		removed++
	}
	committed = true
	if a.admin != nil {
		if err := a.admin.record(created); err != nil {
			slog.Error("upload statistics unavailable")
			a.admin.incomplete.Store(true)
		}
	}
	return uploadResult{created, removed}, nil
}
