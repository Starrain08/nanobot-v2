package ported_test

// 新移植的四个插件：httpcat / runcode / wife / tarot。
//
// 这里只覆盖**不需要外网**的路径（命中规则、参数校验、乱入消息不被劫持）。
// 真正下载数据/图片的部分由服务器实测覆盖。

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// httpcat: 只认 "http <三位状态码>"，普通聊天里的 http 字样不能被劫持。
func TestPortedHTTPCatRule(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for _, text := range []string{"https://example.com 打不开了", "http 请求失败了", "我在学 http 协议"} {
		if got, ok := h.say(text); ok {
			t.Fatalf("%q 不该触发 httpcat，却回了 %q", text, got.Content)
		}
	}
}

// runcode: 不支持的语种要明确提示，而不是静默。
func TestPortedRunCodeUnsupportedLang(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got, ok := h.say("runcode brainfuck ++++.")
	if !ok {
		t.Fatal("runcode: no reply")
	}
	if !strings.Contains(got.Content, "受支持的编程语种") {
		t.Fatalf("runcode reply = %q", got.Content)
	}
}

// tarot: 不存在的牌/牌阵要给出"没有找到"，这条不需要下载数据。
// 注意：首次调用会触发懒加载下载，测试里用不匹配的消息避免触发。
func TestPortedTarotNoHijack(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for _, text := range []string{"抽一张塔罗牌看看", "塔罗牌是什么"} {
		if got, ok := h.say(text); ok {
			t.Fatalf("%q 不该触发 tarot，却回了 %q", text, got.Content)
		}
	}
}

// wife: 只有精确的"抽老婆"才触发，带别的内容不抢。
func TestPortedWifeRule(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if got, ok := h.say("抽老婆吗"); ok {
		t.Fatalf("'抽老婆吗' 不该触发 wife，却回了 %q", got.Content)
	}
}

// 真实群消息里 @机器人 是独立段：基座会合成前置 at 段，
// 过去 httpcat/runcode/tarot 用锚定正则匹配 MessageString，带 @ 时全部失效。
func TestPortsMatchWithLeadingAt(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for _, c := range []struct{ text, want string }{
		{"http 404", ""}, // 只验证不崩，能否出图取决于网络
		{"runcode brainfuck ++++.", "受支持的编程语种"},
	} {
		h.n++
		raw := fmt.Sprintf(`{"id":"EVT_AT%d","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{`+
			`"id":"MSG_AT%d","group_openid":"G_AT","timestamp":"2026-12-06T16:00:00+08:00",`+
			`"content":"<@U_SELF> %s","message_type":0,`+
			`"author":{"id":"U_AT","member_openid":"U_AT","username":"测试","member_role":"member"}}}`, h.n, h.n, c.text)
		if err := h.bot.Feed([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-h.fp.Sent:
			if c.want != "" && !strings.Contains(string(r.Body), c.want) {
				t.Fatalf("%q 带 @ 时回复不对: %.200s", c.text, string(r.Body))
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%q 带 @机器人 时完全没有反应（说明规则没匹配上）", c.text)
		}
	}
}
