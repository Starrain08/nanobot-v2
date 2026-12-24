package cybercat_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// 旧版 cybercat 缓存把所有图片都保存成 <uid>_<gid>.png（里面可能是 JPEG）。
// 这种旧缓存 + 普通品种猫（如自定义的“孙笑川猫”）在图文一体发送时会素材上传失败，
// 之前又退回公网 Picurl，QQ 只显示 alt 文本“xxx的猫猫”而没有图片。
func TestCatStatusLegacyJPEGCacheStoredAsPNG(t *testing.T) {
	h := newCatHarness(t)
	groupOID, userOID := "G_LEGACY_JPG", "U_LEGACY_JPG"
	_ = h.say(t, groupOID, userOID, "猫猫状态")
	gid := h.bot.IDs().IID("group", groupOID)
	uid := h.bot.IDs().IID("member", userOID)
	table := fmt.Sprintf("group%d", gid)
	insertCat(t, table, fmt.Sprint(uid), "川建国")
	db, err := sql.Open("sqlite3", filepath.Join("data", "cybercat", "catdata.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE "`+table+`" SET Type=?, Picurl=? WHERE User=?`, "孙笑川猫", "https://cdn.example.invalid/cat.jpg", uid); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	// 生成真实 JPEG 字节，但故意以旧版的 .png 文件名写入缓存。
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("data", "cybercat", "cache")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(dir, fmt.Sprintf("%d_%d.png", uid, gid))
	clearCacheFiles(t, uid, gid)
	if err := os.WriteFile(oldPath, jb.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	time.Sleep(300 * time.Millisecond)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(groupOID, userOID, "member", "猫猫状态", fmt.Sprintf("MSG_LEGJ%d", h.n))); err != nil {
		t.Fatal(err)
	}
	var got string
	select {
	case r := <-h.fp.Sent:
		got = msgText(t, r)
	case <-time.After(8 * time.Second):
		t.Fatal("猫猫状态没有回复")
	}
	if !strings.Contains(got, "川建国") || !strings.Contains(got, "品种: 孙笑川猫") {
		t.Fatalf("状态回复异常: %q", got)
	}
	// JPEG 是 8x8：Markdown 图片必须带真实宽高，缺尺寸时 QQ 可能只显示 alt 文本。
	if !strings.Contains(got, "![川建国的猫猫 #8px #8px](qqbot-media://") {
		t.Fatalf("图文消息里没有带真实宽高的 qqbot-media 内嵌图片：%q", got)
	}
	if !strings.HasSuffix(got, "\n\n") {
		t.Fatalf("图文 markdown 应以空行结尾（对齐成功插件）：%q", got)
	}
	// 旧 .png 缓存应自愈为 .jpg，旧文件清理掉。
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("旧 misnamed 缓存仍然存在: %v", err)
	}
	jpgPath := filepath.Join(dir, fmt.Sprintf("%d_%d.jpg", uid, gid))
	if st, err := os.Stat(jpgPath); err != nil || st.Size() == 0 {
		t.Fatalf("缓存没有自愈为 %s: %v", jpgPath, err)
	}
	// 素材库 prepare 必须按真实 JPEG 字节传 .jpg/image/jpeg，否则真实平台拒绝。
	found := false
	for _, req := range h.fp.Requests() {
		if !strings.HasSuffix(req.Path, "/v2/media-images/prepare") {
			continue
		}
		found = true
		var body struct {
			FileName    string `json:"file_name"`
			ContentType string `json:"content_type"`
			MD5         string `json:"md5"`
			SHA1        string `json:"sha1"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(body.FileName, ".jpg") || body.ContentType != "image/jpeg" {
			t.Fatalf("素材 prepare 元数据不匹配真实 JPEG: %+v", body)
		}
		if body.MD5 == "" || body.SHA1 == "" {
			t.Fatalf("素材 prepare 缺少校验值: %+v", body)
		}
	}
	if !found {
		t.Fatal("没有发出素材库 prepare 请求")
	}
	// 第二条消息不应出现（已合并成单条 markdown 图文）。
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		t.Fatalf("图文已合并，却收到第二条消息: %v", body)
	case <-time.After(400 * time.Millisecond):
	}
}
