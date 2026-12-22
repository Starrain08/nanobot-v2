package nb

// 素材管理 (media-images): upload an image once, then reference it from any
// Markdown message with a qqbot-media:// link instead of a public URL.

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// mediaImageLimit is the documented per-image size cap.
const mediaImageLimit = 10 << 20

// mediaImageQuota is the documented per-bot image count cap.
const mediaImageQuota = 100

// MediaImage is one platform-hosted image.
type MediaImage struct {
	ImageID    string    `json:"image_id"`
	URL        string    `json:"url"`
	FileName   string    `json:"file_name"`
	PreviewURL string    `json:"preview_url"`
	CreatedAt  flexInt64 `json:"created_at"`
	ExpiresAt  flexInt64 `json:"expires_at"`
}

// flexUint64 兼容平台把 total 返回成数字或字符串两种形式
// （实测 /v2/media-images 返回 "total":"95"）。
type flexUint64 uint64

func (f *flexUint64) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return err
	}
	*f = flexUint64(v)
	return nil
}

// flexInt64 兼容平台把时间返回成数字、数字字符串或 RFC3339 三种形式。
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt64(v)
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		*f = flexInt64(t.Unix())
		return nil
	}
	return fmt.Errorf("invalid int64/time %q", s)
}

// MediaImageList is the paged list response.
type MediaImageList struct {
	Images     []MediaImage `json:"images"`
	NextCursor string       `json:"next_cursor"`
	Total      flexUint64   `json:"total"`
}

// mediaImageEntry caches a qqbot-media reference until its sliding TTL ends
// (90 days, refreshed each time a message references it).
type mediaImageEntry struct {
	URL    string
	ID     string
	Expire time.Time
}

// ResolveMediaImage returns the qqbot-media reference for data, uploading it on
// first use. Repeated calls with identical bytes hit the cache, which matters
// because the account has a 100-image quota.
func (b *Bot) ResolveMediaImage(ctx context.Context, fileName string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("nb: empty image")
	}
	if len(data) > mediaImageLimit {
		return "", fmt.Errorf("nb: image exceeds the 10MB material limit (%d bytes)", len(data))
	}
	sum := md5.Sum(data)
	key := hex.EncodeToString(sum[:])

	b.mediaImgMu.RLock()
	ent, ok := b.mediaImages[key]
	b.mediaImgMu.RUnlock()
	if ok && time.Now().Before(ent.Expire) {
		return ent.URL, nil
	}

	// P2：用量到水位先主动清理，给这次上传腾出空间。
	b.ensureMediaHeadroom(ctx)

	// P1：撞上 40035007 时强制清理并重试一次。
	url, id, ttl, err := b.uploadWithQuotaGuard(ctx, fileName, data, sum)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 90 * 24 * 3600
	}
	b.mediaImgMu.Lock()
	if len(b.mediaImages) > mediaImageQuota*2 {
		now := time.Now()
		for k, v := range b.mediaImages {
			if now.After(v.Expire) {
				delete(b.mediaImages, k)
			}
		}
	}
	b.mediaImages[key] = mediaImageEntry{URL: url, ID: id, Expire: time.Now().Add(time.Duration(ttl) * time.Second)}
	b.mediaImgMu.Unlock()
	return url, nil
}

// uploadMediaImage runs prepare -> PUT -> complete.
func (b *Bot) uploadMediaImage(ctx context.Context, fileName string, data []byte, sum [16]byte) (string, string, int, error) {
	ct, err := imageContentType(fileName, data)
	if err != nil {
		return "", "", 0, err
	}
	sha := sha1.Sum(data)
	prepare := map[string]interface{}{
		"file_name":    fileName,
		"file_size":    len(data),
		"content_type": ct,
		"md5":          hex.EncodeToString(sum[:]),
		"sha1":         hex.EncodeToString(sha[:]),
	}
	var pre struct {
		UploadID     string `json:"upload_id"`
		PresignedURL string `json:"presigned_url"`
		ExpiresIn    uint32 `json:"expires_in"`
	}
	if err := b.api.Do(ctx, "POST", "/v2/media-images/prepare", prepare, &pre); err != nil {
		return "", "", 0, fmt.Errorf("media-images prepare: %w", err)
	}
	if pre.UploadID == "" || pre.PresignedURL == "" {
		return "", "", 0, fmt.Errorf("media-images prepare returned no upload target")
	}

	client := &http.Client{Timeout: 60 * time.Second}
	if err := retry(3, 1, func() error {
		return putBinary(ctx, client, pre.PresignedURL, ct, data)
	}); err != nil {
		return "", "", 0, fmt.Errorf("media-images upload: %w", err)
	}

	complete := map[string]interface{}{
		"upload_id": pre.UploadID,
		"md5":       hex.EncodeToString(sum[:]),
	}
	var done struct {
		ImageID string `json:"image_id"`
		URL     string `json:"url"`
		TTL     int    `json:"ttl"`
	}
	if err := b.api.Do(ctx, "POST", "/v2/media-images/complete", complete, &done); err != nil {
		return "", "", 0, fmt.Errorf("media-images complete: %w", err)
	}
	if done.URL == "" {
		return "", "", 0, fmt.Errorf("media-images complete returned no url")
	}
	return done.URL, done.ImageID, done.TTL, nil
}

// ListMediaImages pages through the bot's valid materials.
func (b *Bot) ListMediaImages(ctx context.Context, cursor string) (*MediaImageList, error) {
	var out MediaImageList
	path := "/v2/media-images"
	if cursor != "" {
		path += "?cursor=" + cursor
	}
	if err := b.api.Do(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// forgetMediaID 只清理本地内存缓存，不发网络请求。
func (b *Bot) forgetMediaID(imageID string) {
	if imageID == "" {
		return
	}
	b.mediaImgMu.Lock()
	for k, v := range b.mediaImages {
		if v.ID == imageID {
			delete(b.mediaImages, k)
		}
	}
	b.mediaImgMu.Unlock()
}

// pruneMediaCache 在拿到平台素材库全量列表后，清掉本地缓存里平台已不存在的
// 引用（可能被配额清理、过期或从其他客户端删除），避免再发出失效的
// qqbot-media:// 引用导致 Markdown 图片裂图。
func (b *Bot) pruneMediaCache(valid map[string]struct{}) {
	b.mediaImgMu.Lock()
	for k, v := range b.mediaImages {
		if _, ok := valid[v.ID]; !ok {
			delete(b.mediaImages, k)
		}
	}
	b.mediaImgMu.Unlock()
}

// DeleteMediaImage frees one slot of the 100-image quota.
func (b *Bot) DeleteMediaImage(ctx context.Context, imageID string) error {
	if imageID == "" {
		return fmt.Errorf("nb: empty image_id")
	}
	if err := b.api.Do(ctx, "DELETE", "/v2/media-images/"+imageID+"/delete", nil, nil); err != nil {
		// 平台已返回 40035008（图片不存在）时，本地缓存里的同一张图也已经失效，
		// 必须一并清掉；否则 ResolveMediaImage 之后仍会命中缓存返回死链。
		if isMediaGoneErr(err) {
			b.forgetMediaID(imageID)
		}
		return err
	}
	b.bumpMediaTotal(-1)
	b.forgetMediaID(imageID)
	return nil
}

// imageContentType picks the MIME type the platform accepts (png/jpeg/gif/webp),
// preferring the extension and falling back to content sniffing.
func imageContentType(fileName string, data []byte) (string, error) {
	switch strings.ToLower(filepath.Ext(fileName)) {
	case ".png":
		return "image/png", nil
	case ".jpg", ".jpeg":
		return "image/jpeg", nil
	case ".gif":
		return "image/gif", nil
	case ".webp":
		return "image/webp", nil
	}
	switch ct := http.DetectContentType(data); ct {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return ct, nil
	}
	return "", fmt.Errorf("nb: unsupported image type %q (png/jpeg/gif/webp only)", fileName)
}

// putBinary uploads a body to a presigned URL with an explicit content type.
// The bot Authorization header must not be attached.
func putBinary(ctx context.Context, client *http.Client, url, contentType string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("presigned PUT status %d", resp.StatusCode)
	}
	return nil
}
