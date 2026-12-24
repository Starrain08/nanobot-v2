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
	"net/url"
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
	URL     string
	ID      string
	Expire  time.Time
	TTL     time.Duration // 平台滑动 TTL，每次被引用后本地也顺延
	Created time.Time     // 写入本地缓存的时间，供清点时避免误删并发新条目
}

type mediaUploadCall struct {
	done chan struct{}
	url  string
	err  error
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
	// 按真实图片字节纠正扩展名：插件/旧缓存可能固定传 .png 而内容实际是 JPEG/GIF/WebP。
	// 素材接口要求 file_name 与 content_type 一致，否则会以参数错误拒绝。
	fileName = MaterialFileName(fileName, data)
	sum := md5.Sum(data)
	key := hex.EncodeToString(sum[:])

	for {
		now := time.Now()
		b.mediaImgMu.Lock()
		if ent, ok := b.mediaImages[key]; ok && now.Before(ent.Expire) {
			// 平台 TTL 会随消息引用滑动；本地也同步顺延，避免仍有效的图被重复上传。
			if ent.TTL > 0 {
				ent.Expire = now.Add(ent.TTL)
				b.mediaImages[key] = ent
			}
			url := ent.URL
			b.mediaImgMu.Unlock()
			return url, nil
		}
		if call, ok := b.mediaInflight[key]; ok {
			b.mediaImgMu.Unlock()
			select {
			case <-call.done:
				return call.url, call.err
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		// 同一张图并发解析时只允许一个 goroutine 真正上传，避免重复占用素材库配额。
		call := &mediaUploadCall{done: make(chan struct{})}
		b.mediaInflight[key] = call
		b.mediaImgMu.Unlock()

		url, err := b.resolveMediaUpload(ctx, fileName, data, sum, key)

		b.mediaImgMu.Lock()
		call.url, call.err = url, err
		delete(b.mediaInflight, key)
		close(call.done)
		b.mediaImgMu.Unlock()
		return url, err
	}
}

func (b *Bot) resolveMediaUpload(ctx context.Context, fileName string, data []byte, sum [16]byte, key string) (string, error) {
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
	ttlDur := time.Duration(ttl) * time.Second
	now := time.Now()
	b.mediaImgMu.Lock()
	if len(b.mediaImages) >= mediaImageQuota*2 {
		now0 := time.Now()
		for k, v := range b.mediaImages {
			if !v.Expire.IsZero() && now0.After(v.Expire) {
				delete(b.mediaImages, k)
			}
		}
		// 如果仍超过上限，淘汰过期时间最早（最久未用）的条目，防止 map 无限增长。
		for len(b.mediaImages) >= mediaImageQuota*2 {
			var oldestKey string
			var oldest time.Time
			for k, v := range b.mediaImages {
				if oldestKey == "" || v.Expire.Before(oldest) {
					oldestKey, oldest = k, v.Expire
				}
			}
			if oldestKey == "" {
				break
			}
			delete(b.mediaImages, oldestKey)
		}
	}
	b.mediaImages[key] = mediaImageEntry{URL: url, ID: id, Expire: now.Add(ttlDur), TTL: ttlDur, Created: now}
	b.mediaImgMu.Unlock()
	return url, nil
}

// MaterialFileName 返回与图片真实字节格式匹配的文件名（保留原主文件名）。
//
// 支持的图片格式：PNG→.png、JPEG→.jpg（.jpeg 保留）、GIF→.gif、WebP→.webp。
// 非图片/无法识别的字节原样返回。ResolveMediaImage 内部会自动调用本函数，
// 插件无需再担心缓存文件扩展名与实际格式不一致（如旧缓存/远程资源固定 .png
// 但内容是 JPEG）导致素材库拒绝上传。
func MaterialFileName(fileName string, data []byte) string {
	want := ""
	switch http.DetectContentType(data) {
	case "image/png":
		want = ".png"
	case "image/jpeg":
		want = ".jpg"
	case "image/gif":
		want = ".gif"
	case "image/webp":
		want = ".webp"
	}
	if want == "" {
		return fileName
	}
	curExt := filepath.Ext(fileName)
	lowerExt := strings.ToLower(curExt)
	if lowerExt == want || (want == ".jpg" && lowerExt == ".jpeg") {
		return fileName
	}
	base := strings.TrimSuffix(fileName, curExt)
	if base == "" {
		base = "image"
	}
	return base + want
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
		path += "?cursor=" + url.QueryEscape(cursor)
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
func (b *Bot) pruneMediaCache(valid map[string]struct{}, listStarted time.Time) {
	b.mediaImgMu.Lock()
	for k, v := range b.mediaImages {
		if _, ok := valid[v.ID]; ok {
			continue
		}
		// 清理列表返回前新上传的条目可能还不在列表里，不能误删。
		if !v.Created.IsZero() && !v.Created.Before(listStarted) {
			continue
		}
		delete(b.mediaImages, k)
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
	ext := strings.ToLower(filepath.Ext(fileName))
	byExt := ""
	switch ext {
	case ".png":
		byExt = "image/png"
	case ".jpg", ".jpeg":
		byExt = "image/jpeg"
	case ".gif":
		byExt = "image/gif"
	case ".webp":
		byExt = "image/webp"
	}
	// 以实际字节判断格式；filename 的扩展名必须与内容一致，否则 prepare 可能拒绝
	// 或把错误格式的字节按错误 content_type 存进素材库。
	sniffed := http.DetectContentType(data)
	switch sniffed {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		sniffed = ""
	}
	if byExt != "" {
		if sniffed != "" && sniffed != byExt {
			return "", fmt.Errorf("nb: image extension %q does not match content type %q", ext, sniffed)
		}
		return byExt, nil
	}
	if sniffed != "" {
		return sniffed, nil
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
