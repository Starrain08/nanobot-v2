package cybercat_test

// Port validation for the cybercat plugin, with the database path as the
// interesting part: the plugin opens data/cybercat/catdata.db through
// FloatTech/sqlite on first use, exactly like it does under ZeroBot-Plugin.

import (
	"encoding/json"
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
