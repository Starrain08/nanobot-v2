package ported_test

// shindan：@机器人 指令 / 只发指令 都要用"触发指令的人"来做测定，不能报错。
// 用 NB_SHINDAN_OFFLINE=1 走离线结果，不碰网络和浏览器。

import (
	"strings"
	"testing"

	_ "github.com/FloatTech/NanoBot/v2/plugin/shindan"
)

func TestShindanUsesSenderWhenNoAt(t *testing.T) {
	t.Setenv("NB_SHINDAN_OFFLINE", "1")
	h := newHarness(t)
	defer h.close()

	got, ok := h.say("今天是什么少女")
	if !ok {
		t.Fatal("只发指令时没有任何回复")
	}
	// 第一条通常是"测定中…"回执，结果在后一条
	if !strings.Contains(got.Content, "OFFLINE") {
		second, ok2 := h.next()
		if !ok2 {
			t.Fatalf("只有回执没有结果: %q", got.Content)
		}
		t.Logf("回执: %q → 结果: %q", got.Content, second.Content)
		got = second
	}
	if strings.Contains(got.Content, "ERROR") || strings.Contains(got.Content, "失败") {
		t.Fatalf("只发指令时返回了错误: %q", got.Content)
	}
	if !strings.Contains(got.Content, "OFFLINE") {
		t.Fatalf("没有走到测定流程: %q", got.Content)
	}
	// 名字应该是发送者（fake 平台里是 U_PORTED 对应的昵称）
	t.Logf("回复: %q", got.Content)
	if strings.Contains(got.Content, "OFFLINE 测定结果： ") || strings.HasSuffix(got.Content, "：") {
		t.Fatalf("把空名字传给测定: %q", got.Content)
	}
}

// 指令后面直接跟名字：用这段名字做测定，而不是发送者昵称。
func TestShindanUsesArgumentName(t *testing.T) {
	t.Setenv("NB_SHINDAN_OFFLINE", "1")
	h := newHarness(t)
	defer h.close()

	got, ok := h.say("今天是什么少女 张三")
	if !ok {
		t.Fatal("没有回复")
	}
	if !strings.Contains(got.Content, "OFFLINE") {
		if second, ok2 := h.next(); ok2 {
			got = second
		}
	}
	if !strings.Contains(got.Content, "张三") {
		t.Fatalf("没有使用指令里的名字: %q", got.Content)
	}
}

// @别人时，结果要以 at 的形式指向对方。
func TestShindanAtSomeoneElse(t *testing.T) {
	t.Setenv("NB_SHINDAN_OFFLINE", "1")
	h := newHarness(t)
	defer h.close()

	got, ok := h.say("今天是什么少女 <@U_TARGET>")
	if !ok {
		t.Fatal("没有回复")
	}
	if !strings.Contains(got.Content, "OFFLINE") {
		if second, ok2 := h.next(); ok2 {
			got = second
		}
	}
	if !strings.Contains(got.Content, `<qqbot-at-user id="U_TARGET"`) {
		t.Fatalf("结果应以 markdown @ 指向被测定的人: %q", got.Content)
	}
	if strings.Contains(got.Content, "<@") {
		t.Fatalf("不应使用会原样显示的旧式 <@openid>: %q", got.Content)
	}
}
