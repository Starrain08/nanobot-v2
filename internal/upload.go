package nb

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// directUploadLimit is the max size for the one-shot base64 upload path; the
// platform rejects anything bigger, so larger payloads must use chunking.
const directUploadLimit = 5 << 20

// md510mLimit is the prefix length the platform wants an extra MD5 for.
const md510mLimit = 10002432

// UploadPart is one presigned chunk returned by upload_prepare.
type UploadPart struct {
	Index        int    `json:"index"`
	PresignedURL string `json:"presigned_url"`
	BlockSize    string `json:"block_size"`
}

// UploadConfig is the server-side throttle/retry advice.
type UploadConfig struct {
	Concurrency  int `json:"concurrency"`
	RetryTimeout int `json:"retry_timeout"`
	RetryDelay   int `json:"retry_delay"`
}

// UploadPrepareResponse is the body of upload_prepare.
type UploadPrepareResponse struct {
	UploadID     string       `json:"upload_id"`
	BlockSize    string       `json:"block_size"`
	Parts        []UploadPart `json:"parts"`
	UploadConfig UploadConfig `json:"upload_config"`
}

// FileUploadResponse is the body of POST .../files.
type FileUploadResponse struct {
	FileUUID string `json:"file_uuid"`
	FileInfo string `json:"file_info"`
	TTL      int    `json:"ttl"`
	ID       string `json:"id"`
	RawURL   string `json:"raw_url"`
}

// DefaultUploader resolves media references the way plugins write them:
// http(s):// (platform download), base64:// (inline), file:// or a plain path.
type DefaultUploader struct{ Bot *Bot }

// Resolve implements Uploader.
func (u *DefaultUploader) Resolve(ctx context.Context, scene Scene, target, ref string, fileType int) (string, error) {
	switch {
	case strings.HasPrefix(ref, "http://"), strings.HasPrefix(ref, "https://"):
		return u.Bot.UploadByURL(ctx, scene, target, ref, fileType)

	case strings.HasPrefix(ref, "base64://"):
		raw, err := base64.StdEncoding.DecodeString(ref[len("base64://"):])
		if err != nil {
			return "", fmt.Errorf("decode base64 media: %w", err)
		}
		return u.Bot.UploadBytes(ctx, scene, target, "media.bin", raw, fileType)

	case strings.HasPrefix(ref, "file:///"):
		path := ref[len("file:///"):]
		raw, err := os.ReadFile(filepath.FromSlash(path))
		if err != nil {
			return "", fmt.Errorf("read media %s: %w", path, err)
		}
		return u.Bot.UploadBytes(ctx, scene, target, filepath.Base(path), raw, fileType)

	case ref != "" && (strings.HasPrefix(ref, "/") || strings.Contains(ref, ":\\")):
		raw, err := os.ReadFile(filepath.FromSlash(ref))
		if err != nil {
			return "", fmt.Errorf("read media %s: %w", ref, err)
		}
		return u.Bot.UploadBytes(ctx, scene, target, filepath.Base(ref), raw, fileType)
	}
	return "", fmt.Errorf("%w: cannot resolve media %q", ErrUnsupported, ref)
}

// UploadBytes uploads raw bytes, choosing direct or chunked upload by size.
func (b *Bot) UploadBytes(ctx context.Context, scene Scene, target, fileName string, data []byte, fileType int) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("empty media")
	}
	if fi, ok := b.cachedMedia(fileName, data); ok {
		return fi, nil
	}
	if len(data) <= directUploadLimit {
		return b.uploadDirect(ctx, scene, target, fileName, data, fileType)
	}
	return b.uploadChunked(ctx, scene, target, fileName, data, fileType)
}

// uploadDirect sends base64 file_data in one request (≤5MB).
func (b *Bot) uploadDirect(ctx context.Context, scene Scene, target, fileName string, data []byte, fileType int) (string, error) {
	body := map[string]interface{}{
		"file_type":    fileType,
		"file_name":    fileName,
		"file_data":    base64.StdEncoding.EncodeToString(data),
		"srv_send_msg": false,
	}
	var out FileUploadResponse
	if err := b.api.Do(ctx, "POST", filesPath(scene, target), body, &out); err != nil {
		return "", err
	}
	b.rememberMedia(fileName, data, out.FileInfo, out.TTL)
	return out.FileInfo, nil
}

// uploadChunked runs the documented four-step flow:
// upload_prepare → PUT each part → upload_part_finish → files{upload_id}.
func (b *Bot) uploadChunked(ctx context.Context, scene Scene, target, fileName string, data []byte, fileType int) (string, error) {
	sum := md5.Sum(data)
	sum10 := md5.Sum(data[:min(len(data), md510mLimit)])
	s1 := sha1.Sum(data)

	prepare := map[string]interface{}{
		"file_type": fileType,
		"file_size": itoa64(int64(len(data))),
		"file_name": fileName,
		"md5":       hex.EncodeToString(sum[:]),
		"sha1":      hex.EncodeToString(s1[:]),
		"md5_10m":   hex.EncodeToString(sum10[:]),
	}
	var pre UploadPrepareResponse
	if err := b.api.Do(ctx, "POST", uploadPreparePath(scene, target), prepare, &pre); err != nil {
		return "", fmt.Errorf("upload_prepare: %w", err)
	}
	if pre.UploadID == "" || len(pre.Parts) == 0 {
		return "", fmt.Errorf("upload_prepare returned no parts")
	}

	// 线上实测 upload_prepare 返回的分片 index 可能是 1 起始（单个 7.2MB 文件返回
	// parts=[{index:1, block_size:<整个文件>}]，与文档“从 0 开始”不一致）。
	// 不能再用 index*block_size 直接切 data——那样 index=1 时 start 已越过文件末尾，
	// 分片会被全部跳过，最后合并报 40093006 请求参数错误。
	// 这里按 index 排序后顺序消费 data：每个分片优先用平台给的 block_size，最后一片
	// 吃掉剩余字节；回传给 upload_part_finish 的 part_index 仍用平台原始 index。
	parts := append([]UploadPart(nil), pre.Parts...)
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].Index < parts[j].Index })
	fallbackBlock := int64(atoi64Safe(pre.BlockSize))
	if fallbackBlock <= 0 {
		fallbackBlock = int64(len(data))/int64(len(parts)) + 1
	}
	if fallbackBlock <= 0 {
		return "", fmt.Errorf("upload_prepare returned invalid block size")
	}

	client := &http.Client{Timeout: 60 * time.Second}
	attempts := 3 // upload_config only advises; 3 attempts is a safe default
	offset := int64(0)
	for i, part := range parts {
		remaining := int64(len(data)) - offset
		if remaining <= 0 {
			break
		}
		chunkSize := int64(atoi64Safe(part.BlockSize))
		if chunkSize <= 0 {
			chunkSize = fallbackBlock
		}
		if i == len(parts)-1 || chunkSize > remaining {
			chunkSize = remaining
		}
		if chunkSize <= 0 {
			return "", fmt.Errorf("upload part %d: invalid chunk size", part.Index)
		}
		chunk := data[offset : offset+chunkSize]
		offset += chunkSize
		if err := retry(attempts, pre.UploadConfig.RetryDelay, func() error {
			return putPart(ctx, client, part.PresignedURL, chunk)
		}); err != nil {
			return "", fmt.Errorf("put part %d: %w", part.Index, err)
		}
		cm := md5.Sum(chunk)
		finish := map[string]interface{}{
			"upload_id":  pre.UploadID,
			"part_index": part.Index,
			"block_size": itoa64(int64(len(chunk))),
			"md5":        hex.EncodeToString(cm[:]),
		}
		if err := retry(attempts, pre.UploadConfig.RetryDelay, func() error {
			return b.api.Do(ctx, "POST", uploadPartFinishPath(scene, target), finish, nil)
		}); err != nil {
			return "", fmt.Errorf("upload_part_finish %d: %w", part.Index, err)
		}
	}
	if offset != int64(len(data)) {
		return "", fmt.Errorf("upload incomplete: uploaded %d/%d bytes", offset, len(data))
	}

	body := map[string]interface{}{
		"file_type":    fileType,
		"file_name":    fileName,
		"upload_id":    pre.UploadID,
		"srv_send_msg": false,
	}
	var out FileUploadResponse
	if err := b.api.Do(ctx, "POST", filesPath(scene, target), body, &out); err != nil {
		return "", fmt.Errorf("upload merge: %w", err)
	}
	if out.FileInfo == "" {
		return "", fmt.Errorf("upload merge returned empty file_info")
	}
	b.rememberMedia(fileName, data, out.FileInfo, out.TTL)
	return out.FileInfo, nil
}

// putPart uploads one chunk to the presigned URL. The request must NOT carry the
// bot Authorization header.
func putPart(ctx context.Context, client *http.Client, url string, chunk []byte) error {
	return putBinary(ctx, client, url, "application/octet-stream", chunk)
}

func filesPath(scene Scene, target string) string {
	switch scene {
	case SceneGroup:
		return "/v2/groups/" + target + "/files"
	case SceneC2C:
		return "/v2/users/" + target + "/files"
	}
	return ""
}

func uploadPreparePath(scene Scene, target string) string {
	switch scene {
	case SceneGroup:
		return "/v2/groups/" + target + "/upload_prepare"
	case SceneC2C:
		return "/v2/users/" + target + "/upload_prepare"
	}
	return ""
}

func uploadPartFinishPath(scene Scene, target string) string {
	switch scene {
	case SceneGroup:
		return "/v2/groups/" + target + "/upload_part_finish"
	case SceneC2C:
		return "/v2/users/" + target + "/upload_part_finish"
	}
	return ""
}

// media cache ---------------------------------------------------------------

// mediaKey identifies an uploaded blob so repeated sends reuse the file_info
// until its TTL runs out (file_info is time limited by the platform).
func (b *Bot) rememberMedia(name string, data []byte, fileInfo string, ttl int) {
	if fileInfo == "" {
		return
	}
	if ttl <= 0 {
		ttl = 3600
	}
	h := md5.Sum(data)
	b.mediaMu.Lock()
	defer b.mediaMu.Unlock()
	if len(b.media) > 256 {
		now := time.Now()
		for k, v := range b.media {
			if now.After(v.Expire) {
				delete(b.media, k)
			}
		}
	}
	b.media[name+"\x00"+hex.EncodeToString(h[:])] = mediaEntry{FileInfo: fileInfo, Expire: time.Now().Add(time.Duration(ttl) * time.Second)}
}

// cachedMedia returns a still-valid file_info for the same bytes.
func (b *Bot) cachedMedia(name string, data []byte) (string, bool) {
	h := md5.Sum(data)
	b.mediaMu.RLock()
	defer b.mediaMu.RUnlock()
	v, ok := b.media[name+"\x00"+hex.EncodeToString(h[:])]
	if !ok || time.Now().After(v.Expire) {
		return "", false
	}
	return v.FileInfo, true
}

func atoi64Safe(s string) int64 {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

// retry runs fn up to n times, sleeping delay seconds between attempts.
// A non-positive delay means 1s; delay is capped so a bad config cannot hang
// the send path.
func retry(n, delaySeconds int, fn func() error) error {
	if n <= 0 {
		n = 1
	}
	d := time.Duration(delaySeconds) * time.Second
	if d <= 0 {
		d = time.Second
	}
	if d > 5*time.Second {
		d = 5 * time.Second
	}
	var err error
	for i := 0; i < n; i++ {
		if err = fn(); err == nil {
			return nil
		}
		if i < n-1 {
			time.Sleep(d)
		}
	}
	return err
}
