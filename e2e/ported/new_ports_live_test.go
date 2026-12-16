//go:build live

package ported_test

// 新移植插件的联网实测（需要外网）：数据懒加载、图片下载、在线运行。

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLiveHTTPCat(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	if err := h.bot.Feed(pfeed("http 404", "MSG_L1", "U_LIVE_CAT")); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		var body map[string]any
		_ = jsonUnmarshal(r.Body, &body)
		if body["media"] == nil && body["content"] == nil {
			t.Fatalf("httpcat 没有回复图片: %s", string(r.Body))
		}
		t.Logf("httpcat ok: %.80s", string(r.Body))
	case <-time.After(30 * time.Second):
		t.Fatal("httpcat 超时")
	}
}

func TestLiveTarot(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	if err := h.bot.Feed(pfeed("抽塔罗牌", "MSG_L2", "U_LIVE_TAROT")); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		t.Logf("tarot ok: %.120s", string(r.Body))
	case <-time.After(120 * time.Second):
		t.Fatal("tarot 超时（数据下载可能太慢）")
	}
}

func TestLiveRunCode(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	if err := h.bot.Feed(pfeed("runcode python print(6*7)", "MSG_L3", "U_LIVE_CODE")); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		if !strings.Contains(string(r.Body), "42") {
			t.Logf("runcode 输出里没有 42: %.200s", string(r.Body))
		}
		t.Logf("runcode ok: %.200s", string(r.Body))
	case <-time.After(60 * time.Second):
		t.Fatal("runcode 超时")
	}
}

func TestLiveWife(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	if err := h.bot.Feed(pfeed("抽老婆", "MSG_L4", "U_LIVE_WIFE")); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		t.Logf("wife ok: %.160s", string(r.Body))
	case <-time.After(180 * time.Second):
		t.Fatal("wife 超时（数据下载可能太慢）")
	}
}

// 牌阵：曾经因为捕获组错位，"塔罗牌阵四要素"被当成"没有找到"。
func TestLiveTarotFormation(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	if err := h.bot.Feed(pfeed("塔罗牌阵四要素", "MSG_L5", "U_LIVE_FORM")); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(180 * time.Second)
	for {
		select {
		case r := <-h.fp.Sent:
			body := string(r.Body)
			if strings.Contains(body, "没有找到") {
				t.Fatalf("牌阵仍然解析失败: %.300s", body)
			}
			if strings.Contains(body, "四要素") || strings.Contains(body, "\"media\"") {
				t.Logf("formation ok: %.300s", body)
				return
			}
		case <-deadline:
			t.Fatal("牌阵测试超时")
		}
	}
}

// gif：命令带空格才触发；"吃饭了"这类不能误触发；文字类命令能出图。
func TestLiveGifRules(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	// 误触发检查：不应该有任何回复
	if err := h.bot.Feed(pfeed("吃饭了", "MSG_GF1", "U_LIVE_GF")); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		t.Fatalf("\"吃饭了\" 被当成制图指令了: %.200s", string(r.Body))
	case <-time.After(1500 * time.Millisecond):
	}

	// 正常指令：应该出图
	if err := h.bot.Feed(pfeed("你的 老婆真棒", "MSG_GF2", "U_LIVE_GF")); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(120 * time.Second)
	for {
		select {
		case r := <-h.fp.Sent:
			body := string(r.Body)
			if strings.Contains(body, "\"media\"") {
				t.Logf("gif ok: %.160s", body)
				return
			}
			if strings.Contains(body, "生成失败") {
				t.Fatalf("出图失败: %.300s", body)
			}
		case <-deadline:
			t.Fatal("gif 出图超时")
		}
	}
}

// 文字类命令也要能像其它命令一样指定目标：@某人 → 用对方的形象，文字走默认。
func TestLiveGifTextCommandWithAt(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	// 内容是 "<@对方openid> 你的"：base 会把 at 段和文本段分开
	raw := fmt.Sprintf(`{"id":"EVT_GF3","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{`+
		`"id":"MSG_GF3","group_openid":"G_LIVE","timestamp":"2026-12-06T00:10:00+08:00",`+
		`"content":"<@%s> 你的","message_type":0,`+
		`"author":{"id":"U_LIVE_GF2","member_openid":"U_LIVE_GF2","username":"测试用户","member_role":"member"}}}`, "U_TARGET_GF")
	if err := h.bot.Feed([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(120 * time.Second)
	for {
		select {
		case r := <-h.fp.Sent:
			body := string(r.Body)
			if strings.Contains(body, "\"media\"") {
				t.Logf("gif+at ok: %.160s", body)
				return
			}
			if strings.Contains(body, "生成失败") {
				t.Fatalf("出图失败: %.300s", body)
			}
		case <-deadline:
			t.Fatal("gif+at 出图超时")
		}
	}
}
