package manage_test

// 「测试模式」按钮回归：回调按钮 → InjectGroupCommand → 原 handler 执行。
//
// 历史问题：按钮曾用指令按钮（action.type=2），客户端点击后没有产生任何
// 机器人可处理的消息，表现为"点了没反应"；管理菜单一直用回调按钮，所以正常。

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTestModeButtonRunsCommand(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if b := h.sayBody("G_TM", "U_TM", "member", "测试模式"); b != nil {
		t.Fatalf("普通成员不应触发测试模式: %v", b)
	}
	b := h.sayBody("G_TM", "U_TM", "admin", "测试模式")
	if b == nil || b["keyboard"] == nil {
		t.Fatalf("测试模式没有返回按钮菜单: %v", b)
	}
	rawBody, _ := json.Marshal(b)
	if !strings.Contains(string(rawBody), `"specify_user_ids"`) || !strings.Contains(string(rawBody), `"type":0`) {
		t.Fatalf("测试模式按钮应限制为指令触发者本人可点: %s", rawBody)
	}

	ownerUID := h.bot.IDs().IID("member", h.uid("U_TM"))
	data := fmt.Sprintf("test:ping:%d", ownerUID)
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_TMB%d", h.n), "op": 0, "s": h.n, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  fmt.Sprintf("INT_TMB%d", h.n),
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        h.gid("G_TM"),
			"group_member_openid": h.uid("U_TM"),
			"timestamp":           "2026-12-10T09:20:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": data, "button_id": data,
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed interaction: %v", err)
	}

	var got []string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(got) < 2 {
		select {
		case r := <-h.fp.Sent:
			var body struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(r.Body, &body)
			if body.Content != "" {
				got = append(got, body.Content)
			}
		case <-time.After(150 * time.Millisecond):
		}
	}
	joined := strings.Join(got, " | ")
	if !strings.Contains(joined, "已执行：ping") || !strings.Contains(joined, "pong") {
		t.Fatalf("按钮没有执行 ping，收到: %q", joined)
	}
}
