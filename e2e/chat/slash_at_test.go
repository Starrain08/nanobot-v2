package chat_test

// 回归：带 "/" 的指令 + @ 前缀都要能命中，日志里 raw_message 也要保留 @ 记录。
//
// 曾经的坏改动：把 raw_message 换成"消息段摘要"（带图片直链），
// 结果 manage 的 "/" 判定（读 RawMessage）失效 → 所有 /指令 都不响应。

import (
	// manage 提供 "/管理菜单"，用它的 slash 规则验证"/"判定是否还正常
	_ "github.com/FloatTech/NanoBot/v2/plugin/manage"

	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSlashCommandWithAtPrefix(t *testing.T) {
	h := newHarness(t)

	// 1) 纯斜杠指令（不带 @）
	if got := h.sayAs(t, "G_SL", "U_SL", "admin", "/管理菜单", 10*time.Second); got == "" {
		t.Fatal("纯 /指令 没有响应")
	}

	// 2) @某人 + /指令：也要能命中
	// 先让 U_SOMEONE 说句话，基座的 openid→IID 映射里才会有这个人
	h.sayAs(t, "G_SL", "U_SOMEONE", "member", "路过", 2*time.Second)
	h.n++
	raw, _ := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_SL%d", h.n), "op": 0, "s": h.n, "t": "GROUP_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id":           fmt.Sprintf("MSG_SL%d", h.n),
			"group_openid": "G_SL",
			"timestamp":    "2026-12-04T09:00:00+08:00",
			"content":      "<@U_SOMEONE> /管理菜单",
			"message_type": 0,
			"author": map[string]interface{}{
				"id": "U_SL", "member_openid": "U_SL", "username": "测试用户", "member_role": "admin",
			},
		},
	})
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	got := ""
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		got, _ = body["content"].(string)
		if got == "" {
			if md, ok := body["markdown"].(map[string]interface{}); ok {
				got, _ = md["content"].(string)
			}
		}
	case <-time.After(8 * time.Second):
	}
	if got == "" {
		t.Fatal("@某人 + /指令 没有命中")
	}
	if strings.Contains(got, "忘记加 /") || strings.Contains(got, "用法：/") {
		t.Fatalf("@某人 + /指令 被当成没敲斜杠: %q", got)
	}
}
