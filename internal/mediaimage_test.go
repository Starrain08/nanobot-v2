package nb

// 素材管理 (media-images) and Markdown template tests.

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func pngBytes(n int) []byte {
	// A minimal PNG signature followed by filler; the fake platform does not
	// validate the body, only the declared metadata.
	out := make([]byte, 0, n+8)
	out = append(out, 0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n')
	for len(out) < n+8 {
		out = append(out, byte(len(out)%251))
	}
	return out
}

// TestUploadMediaImage runs prepare → PUT → complete and returns the reference.
func TestUploadMediaImage(t *testing.T) {
	b, fp := newTestBot(t)
	data := pngBytes(64)

	ref, err := b.ResolveMediaImage(context.Background(), "chart.png", data)
	if err != nil {
		t.Fatalf("ResolveMediaImage: %v", err)
	}
	if ref != fakeplatform.MediaImageURL {
		t.Fatalf("ref = %q", ref)
	}

	var prepares, puts, completes int
	for _, r := range fp.Requests() {
		switch {
		case strings.HasSuffix(r.Path, "/media-images/prepare"):
			prepares++
			var body map[string]interface{}
			_ = json.Unmarshal(r.Body, &body)
			if body["content_type"] != "image/png" {
				t.Fatalf("content_type = %v", body["content_type"])
			}
			sum := md5.Sum(data)
			if body["md5"] != hex.EncodeToString(sum[:]) {
				t.Fatalf("md5 = %v, want %s", body["md5"], hex.EncodeToString(sum[:]))
			}
			if int(body["file_size"].(float64)) != len(data) {
				t.Fatalf("file_size = %v", body["file_size"])
			}
		case strings.HasPrefix(r.Path, "/presigned-media/"):
			puts++
		case strings.HasSuffix(r.Path, "/media-images/complete"):
			completes++
		}
	}
	if prepares != 1 || puts != 1 || completes != 1 {
		t.Fatalf("prepare/put/complete = %d/%d/%d, want 1/1/1", prepares, puts, completes)
	}
}

// TestMediaImageCacheSkipsReupload protects the 100-image quota.
func TestMediaImageCacheSkipsReupload(t *testing.T) {
	b, fp := newTestBot(t)
	data := pngBytes(32)
	ctx := context.Background()
	if _, err := b.ResolveMediaImage(ctx, "a.png", data); err != nil {
		t.Fatal(err)
	}
	before := fp.Count(func(r fakeplatform.Request) bool {
		return strings.HasSuffix(r.Path, "/media-images/prepare")
	})
	if _, err := b.ResolveMediaImage(ctx, "a.png", data); err != nil {
		t.Fatal(err)
	}
	after := fp.Count(func(r fakeplatform.Request) bool {
		return strings.HasSuffix(r.Path, "/media-images/prepare")
	})
	if after != before {
		t.Fatalf("second upload re-prepared: %d -> %d", before, after)
	}
}

// TestMediaImageRejectsOversizeAndBadType mirrors the documented limits.
func TestMediaImageRejectsOversizeAndBadType(t *testing.T) {
	b, _ := newTestBot(t)
	if _, err := b.ResolveMediaImage(context.Background(), "big.png", make([]byte, mediaImageLimit+1)); err == nil {
		t.Fatal("oversize image should be rejected")
	}
	if _, err := b.ResolveMediaImage(context.Background(), "note.txt", []byte("plain text")); err == nil {
		t.Fatal("non-image should be rejected")
	}
}

// TestMarkdownTemplateSegment covers the template message shape.
func TestMarkdownTemplateSegment(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	_, err := b.SendGroup(context.Background(), "G1", message.Message{
		MarkdownTemplate("101993071_1658748972",
			MarkdownParamKV("title", "标题"),
			MarkdownParamKV("image", "https://example.com/a.png"),
		),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	body := sendBodyAt(t, fp, 0)
	if int(body["msg_type"].(float64)) != 2 {
		t.Fatalf("msg_type = %v", body["msg_type"])
	}
	md := body["markdown"].(map[string]interface{})
	if md["custom_template_id"] != "101993071_1658748972" {
		t.Fatalf("template id = %v", md["custom_template_id"])
	}
	params, _ := md["params"].([]interface{})
	if len(params) != 2 {
		t.Fatalf("params = %v", md["params"])
	}
	first := params[0].(map[string]interface{})
	if first["key"] != "title" {
		t.Fatalf("param[0] = %v", first)
	}
	if _, has := md["content"]; has {
		t.Fatalf("template markdown must not carry content: %v", md)
	}
}

// TestMarkdownRejectsContentAndTemplate enforces platform error 50057.
func TestMarkdownRejectsContentAndTemplate(t *testing.T) {
	b, _ := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	seg := MarkdownTemplate("tpl")
	seg.Data["content"] = "native content"
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{seg}); err == nil {
		t.Fatal("content + template should be rejected")
	} else if !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("error = %v", err)
	}
}

// TestMarkdownEmptyIsRejected catches a markdown segment with no payload.
func TestMarkdownEmptyIsRejected(t *testing.T) {
	b, _ := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{MarkdownSegment("")}); err == nil {
		t.Fatal("empty markdown should be rejected")
	}
}

// TestMarkdownImageSnippet checks the helper renders the documented syntax.
func TestMarkdownImageSnippet(t *testing.T) {
	got := MarkdownImage("图表", "https://example.com/a.png", 800, 400)
	want := "![图表 #800px #400px](https://example.com/a.png)"
	if got != want {
		t.Fatalf("snippet = %q, want %q", got, want)
	}
	if got := MarkdownImage("x", fakeplatform.MediaImageURL, 0, 0); got != "![x](qqbot-media://image/v1/fake_token)" {
		t.Fatalf("snippet without size = %q", got)
	}
}

// TestMarkdownReferencesUploadedMaterial is the end-to-end story: upload local
// bytes, embed the qqbot-media reference in markdown, send it.
func TestMarkdownReferencesUploadedMaterial(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	ref, err := b.ResolveMediaImage(context.Background(), "chart.png", pngBytes(48))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	md := "## 报表\n\n" + MarkdownImage("图表", ref, 800, 400)
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{MarkdownSegment(md)}); err != nil {
		t.Fatalf("send: %v", err)
	}
	body := sendBodyAt(t, fp, 0)
	content := body["markdown"].(map[string]interface{})["content"].(string)
	if !strings.Contains(content, "qqbot-media://image/v1/") {
		t.Fatalf("markdown does not reference the material: %q", content)
	}
	if !bytes.Contains([]byte(content), []byte("![图表 #800px #400px]")) {
		t.Fatalf("snippet malformed: %q", content)
	}
}

// TestListAndDeleteMediaImages covers the two management calls.
func TestListAndDeleteMediaImages(t *testing.T) {
	b, fp := newTestBot(t)
	ctx := context.Background()

	// fake 平台的素材库是空的，先上传一张
	if _, err := b.ResolveMediaImage(ctx, "chart.png", pngBytes(64)); err != nil {
		t.Fatalf("seed upload: %v", err)
	}

	list, err := b.ListMediaImages(ctx, "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list.Images) != 1 || list.Images[0].ImageID != "img_1" {
		t.Fatalf("list = %+v", list)
	}
	if err := b.DeleteMediaImage(ctx, "img_1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := fp.Count(func(r fakeplatform.Request) bool {
		return r.Method == "DELETE" && strings.Contains(r.Path, "/media-images/")
	}); n != 1 {
		t.Fatalf("delete calls = %d", n)
	}
}

// TestMarkdownImageRejectsBase64 documents the finding: markdown 图片只认公网 URL
// 或 qqbot-media://，base64 的 data URI 不在支持范围内。本地图片必须先上传。
func TestMarkdownImageUsesMediaReference(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7300", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	data := []byte("\x89PNG\r\n\x1a\n fake png bytes")
	snippet, err := b.MarkdownImageFromBytes(context.Background(), data, "cat.png", "猫", 320, 240)
	if err != nil {
		t.Fatalf("MarkdownImageFromBytes: %v", err)
	}
	if !strings.HasPrefix(snippet, "![猫 #320px #240px](qqbot-media://") {
		t.Fatalf("snippet = %q, want a qqbot-media reference", snippet)
	}
	if strings.Contains(snippet, "base64") || strings.Contains(snippet, "data:") {
		t.Fatalf("snippet must not embed base64: %q", snippet)
	}
}

// 素材库被配额清理/删除后，本地内存缓存必须失效，否则仍会发出已删除的
// qqbot-media:// 引用，客户端表现为图片裂图。
func TestMediaImageReuploadsAfterDelete(t *testing.T) {
	b, fp := newTestBot(t)
	ctx := context.Background()
	data := pngBytes(40)
	if _, err := b.ResolveMediaImage(ctx, "chart.png", data); err != nil {
		t.Fatal(err)
	}
	list, err := b.ListMediaImages(ctx, "")
	if err != nil || len(list.Images) == 0 {
		t.Fatalf("list: %v %+v", err, list)
	}
	if err := b.DeleteMediaImage(ctx, list.Images[0].ImageID); err != nil {
		t.Fatal(err)
	}
	before := fp.Count(func(r fakeplatform.Request) bool {
		return strings.HasSuffix(r.Path, "/media-images/prepare")
	})
	if _, err := b.ResolveMediaImage(ctx, "chart.png", data); err != nil {
		t.Fatal(err)
	}
	after := fp.Count(func(r fakeplatform.Request) bool {
		return strings.HasSuffix(r.Path, "/media-images/prepare")
	})
	if after != before+1 {
		t.Fatalf("删除后仍复用了旧缓存: prepares %d -> %d", before, after)
	}
}

// 平台侧已经不存在（40035008）时删除接口会返错，但本地缓存也必须清掉。
func TestMediaImageGoneInvalidatesCache(t *testing.T) {
	b, fp := newTestBot(t)
	fp.FailDeletes = true
	ctx := context.Background()
	data := pngBytes(48)
	if _, err := b.ResolveMediaImage(ctx, "chart.png", data); err != nil {
		t.Fatal(err)
	}
	list, err := b.ListMediaImages(ctx, "")
	if err != nil || len(list.Images) == 0 {
		t.Fatalf("list: %v %+v", err, list)
	}
	if err := b.DeleteMediaImage(ctx, list.Images[0].ImageID); err == nil {
		t.Fatal("expected 40035008 error")
	}
	before := fp.Count(func(r fakeplatform.Request) bool {
		return strings.HasSuffix(r.Path, "/media-images/prepare")
	})
	if _, err := b.ResolveMediaImage(ctx, "chart.png", data); err != nil {
		t.Fatal(err)
	}
	after := fp.Count(func(r fakeplatform.Request) bool {
		return strings.HasSuffix(r.Path, "/media-images/prepare")
	})
	if after != before+1 {
		t.Fatalf("40035008 后仍复用了旧缓存: prepares %d -> %d", before, after)
	}
}

// 同一张图被并发解析时只应上传一次，避免重复占用素材库配额。
func TestConcurrentResolveSameImageUploadsOnce(t *testing.T) {
	b, fp := newTestBot(t)
	data := pngBytes(48)
	ctx := context.Background()
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.ResolveMediaImage(ctx, "same.png", data); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("resolve: %v", err)
	}
	prepares := fp.Count(func(r fakeplatform.Request) bool {
		return strings.HasSuffix(r.Path, "/media-images/prepare")
	})
	if prepares != 1 {
		t.Fatalf("同一张图并发上传了 %d 次，want 1", prepares)
	}
}

// 刷新用量时顺带清理本地缓存中平台已不存在的引用。
func TestRefreshMediaUsagePrunesStaleCache(t *testing.T) {
	b, _ := newTestBot(t)
	ctx := context.Background()
	data := pngBytes(40)
	if _, err := b.ResolveMediaImage(ctx, "chart.png", data); err != nil {
		t.Fatal(err)
	}
	b.mediaImgMu.Lock()
	b.mediaImages["stale-key"] = mediaImageEntry{
		URL: "qqbot-media://image/v1/gone", ID: "img_gone",
		Expire: time.Now().Add(time.Hour), TTL: time.Hour,
		Created: time.Now().Add(-time.Hour),
	}
	b.mediaImgMu.Unlock()
	if _, err := b.RefreshMediaUsage(ctx); err != nil {
		t.Fatal(err)
	}
	b.mediaImgMu.RLock()
	_, stale := b.mediaImages["stale-key"]
	size := len(b.mediaImages)
	b.mediaImgMu.RUnlock()
	if stale || size != 1 {
		t.Fatalf("stale cache not pruned: stale=%v size=%d", stale, size)
	}
}

func TestImageContentTypeRejectsExtensionMismatch(t *testing.T) {
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	if _, err := imageContentType("wrong.png", jpeg); err == nil {
		t.Fatal("JPEG bytes with .png extension should be rejected")
	}
	if ct, err := imageContentType("ok.jpg", jpeg); err != nil || ct != "image/jpeg" {
		t.Fatalf("ct=%q err=%v", ct, err)
	}
}

// 线上/旧缓存可能出现 .png 文件名里装 JPEG/GIF/WebP 字节：ResolveMediaImage 必须按真实字节
// 自动纠正 file_name 扩展名，否则素材 prepare 会以 file_name/content_type 不一致拒绝
// （mcfish 固定 mcfish.png、cybercat 旧缓存都踩过这个坑）。
func TestResolveMediaImageCorrectsMismatchedExtension(t *testing.T) {
	b, fp := newTestBot(t)
	// 有效 JPEG 字节（最小 RGB 图）。
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, img, &jpeg.Options{Quality: 70}); err != nil {
		t.Fatal(err)
	}
	data := jb.Bytes()
	if _, err := b.ResolveMediaImage(context.Background(), "mcfish.png", data); err != nil {
		t.Fatalf("ResolveMediaImage with mislabeled .png: %v", err)
	}
	var prep struct {
		FileName    string `json:"file_name"`
		ContentType string `json:"content_type"`
	}
	found := false
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/v2/media-images/prepare") {
			found = true
			if err := json.Unmarshal(r.Body, &prep); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !found {
		t.Fatal("no media prepare request")
	}
	if prep.FileName != "mcfish.jpg" || prep.ContentType != "image/jpeg" {
		t.Fatalf("prepare metadata = %+v, want file_name=mcfish.jpg content_type=image/jpeg", prep)
	}
	// 已经是正确扩展名时保持原名。
	if got := MaterialFileName("chart.png", pngBytes(32)); got != "chart.png" {
		t.Fatalf("MaterialFileName(png) = %q", got)
	}
	if got := MaterialFileName("path/to/photo.jpeg", data); got != "path/to/photo.jpeg" {
		t.Fatalf("MaterialFileName(jpeg) = %q", got)
	}
	if got := MaterialFileName("note.txt", []byte("plain text")); got != "note.txt" {
		t.Fatalf("MaterialFileName(non-image) = %q", got)
	}
}

// MarkdownImageFromBytes 在调用方传 0,0 时自动补齐真实尺寸，避免 QQ 把无尺寸的
// ![alt](url) 当普通文本渲染；同时验证缩放上限与非法数据返回。
func TestMarkdownImageFromBytesAutoSize(t *testing.T) {
	b, _ := newTestBot(t)
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	var pb bytes.Buffer
	if err := png.Encode(&pb, img); err != nil {
		t.Fatal(err)
	}
	md, err := b.MarkdownImageFromBytes(context.Background(), pb.Bytes(), "cat.png", "猫猫", 0, 0)
	if err != nil {
		t.Fatalf("MarkdownImageFromBytes: %v", err)
	}
	if !strings.HasPrefix(md, "![猫猫 #4px #3px](qqbot-media://") {
		t.Fatalf("zero-size should auto-fill real dimensions, got %q", md)
	}
	big := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	var bb bytes.Buffer
	if err := png.Encode(&bb, big); err != nil {
		t.Fatal(err)
	}
	if w, h, ok := MarkdownImageSize(bb.Bytes(), 640); !ok || w != 640 || h != 360 {
		t.Fatalf("MarkdownImageSize scaled = (%d,%d,%v), want (640,360,true)", w, h, ok)
	}
	if _, _, ok := MarkdownImageSize([]byte("not an image"), 640); ok {
		t.Fatal("invalid bytes should report ok=false")
	}
}
