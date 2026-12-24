package cybercat_test

// Port validation for the cybercat plugin, with the database path as the
// interesting part: the plugin opens data/cybercat/catdata.db through
// FloatTech/sqlite on first use, exactly like it does under ZeroBot-Plugin.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin"
	_ "github.com/FloatTech/NanoBot/v2/plugin/cybercat"
)

func TestCybercatStatusOpensDatabase(t *testing.T) {
	// Drop only the database: the data directory itself is created by
	// control.Register when the package initializes, and SQLite cannot create it.
	dbPath := filepath.Join("data", "cybercat", "catdata.db")
	_ = os.Remove(dbPath)

	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9300", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = bot.Close() })

	zero.Run(&zero.Config{
		CommandPrefix:  "",
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 5 * time.Second,
	})
	time.Sleep(200 * time.Millisecond)

	if err := bot.Feed(fakeplatform.EventAs("G1", "U1", "member", "猫猫状态", "MSG_1")); err != nil {
		t.Fatalf("feed: %v", err)
	}

	select {
	case r := <-fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if strings.Contains(body.Content, "[ERROR]") {
			t.Fatalf("plugin reported an error: %q", body.Content)
		}
		if !strings.Contains(body.Content, "主子") {
			t.Fatalf("unexpected reply: %q", body.Content)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("cybercat did not reply")
	}

	// The plugin's own sqlite file must exist where ZeroBot-Plugin expects it.
	st, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("database not created at %s: %v", dbPath, err)
	}
	if st.Size() == 0 {
		t.Fatalf("database file is empty: %s", dbPath)
	}
	t.Logf("db = %s (%d bytes)", dbPath, st.Size())
}

// TestCatMarkdownInlineImage: 吸猫要回一条图文混排的 markdown（内嵌图片），
// 而不是"图片一条 + 文字一条"。
func TestCatMarkdownInlineImage(t *testing.T) {
	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9301", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = bot.Close() })

	zero.Run(&zero.Config{
		CommandPrefix:  "",
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 40 * time.Second,
	})
	time.Sleep(200 * time.Millisecond)

	if err := bot.Feed(fakeplatform.EventAs("G_CAT", "U_CAT", "member", "吸猫", "MSG_CAT")); err != nil {
		t.Fatalf("feed: %v", err)
	}
	select {
	case r := <-fp.Sent:
		var body struct {
			MsgType  int `json:"msg_type"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.MsgType != 2 {
			t.Fatalf("吸猫应当发 markdown（msg_type=2），实际 %d content=%q", body.MsgType, body.Content)
		}
		if !strings.Contains(body.Markdown.Content, "![") {
			t.Fatalf("markdown 里没有内嵌图片: %q", body.Markdown.Content)
		}
		if strings.Contains(body.Markdown.Content, "deadline exceeded") {
			t.Fatalf("把图源超时贴给用户了: %q", body.Markdown.Content)
		}
		t.Logf("markdown=%q", body.Markdown.Content)
	case <-time.After(45 * time.Second):
		t.Fatal("吸猫没有回复")
	}
}

// 喂猫/猫猫状态的图文必须混在同一条 markdown 消息里发送，不能拆成文字一条、图片一条。
func TestCatStatusMarkdownInlineImage(t *testing.T) {
	h := newCatHarness(t)
	groupOID, userOID := "G_MD", "U_MD"
	_ = h.say(t, groupOID, userOID, "猫猫状态")
	gid := h.bot.IDs().IID("group", groupOID)
	uid := h.bot.IDs().IID("member", userOID)
	insertCat(t, fmt.Sprintf("group%d", gid), fmt.Sprint(uid), "橘座")
	// 写一张真实的 PNG 到猫图缓存位置，避免测试依赖外网。
	cacheDir := filepath.Join("data", "cybercat", "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, fmt.Sprintf("%d_%d.png", uid, gid)), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(groupOID, userOID, "member", "猫猫状态", fmt.Sprintf("MSG_MD%d", h.n))); err != nil {
		t.Fatal(err)
	}
	var first map[string]interface{}
	select {
	case r := <-h.fp.Sent:
		_ = json.Unmarshal(r.Body, &first)
	case <-time.After(5 * time.Second):
		t.Fatal("猫猫状态没有回复")
	}
	md, _ := first["markdown"].(map[string]interface{})
	if md == nil {
		t.Fatalf("图文应当走 markdown 单条消息，实际 msg_type=%v content=%v", first["msg_type"], first["content"])
	}
	content, _ := md["content"].(string)
	if !strings.Contains(content, "橘座") || !strings.Contains(content, "品种:") {
		t.Fatalf("markdown 里缺猫猫信息: %q", content)
	}
	if !strings.Contains(content, "![") || !strings.Contains(content, "qqbot-media://") {
		t.Fatalf("markdown 里没有内嵌图片引用: %q", content)
	}
	// QQ Markdown 图片要求 alt 内带尺寸；测试图是 2x2 PNG。
	if !strings.Contains(content, "![橘座的猫猫 #2px #2px](qqbot-media://") {
		t.Fatalf("markdown 图片缺少真实宽高尺寸提示: %q", content)
	}
	// 对齐成功插件：图文单条 markdown 不附带 message_reference 引用段。
	if _, hasRef := first["message_reference"]; hasRef {
		t.Fatalf("图文 markdown 不应附带 message_reference: %v", first)
	}
	// 不应再拆出第二条图片消息。
	select {
	case r := <-h.fp.Sent:
		t.Fatalf("图文已经合并，却仍收到第二条消息: %s", string(r.Body))
	case <-time.After(400 * time.Millisecond):
	}
}
