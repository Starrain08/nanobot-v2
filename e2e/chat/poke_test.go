package chat_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func boolPtr(v bool) *bool { return &v }

// feedNudge 构造官方群/单聊消息事件（message_type=104 + nudge）。
func feedNudge(t *testing.T, h *harness, evtType, group, from, to string, toIsYou *bool, fromIsYou, fromBot bool) {
	t.Helper()
	h.n++
	fromObj := map[string]interface{}{
		"id": from, "member_openid": from, "user_openid": from,
		"username": "戳友", "member_nickname": "戳友", "is_you": fromIsYou, "bot": fromBot,
	}
	toObj := map[string]interface{}{"id": to, "member_openid": to, "user_openid": to, "bot": true}
	if toIsYou != nil {
		toObj["is_you"] = *toIsYou
	}
	d := map[string]interface{}{
		"id": fmt.Sprintf("POKE_MSG_%d", h.n), "content": "",
		"timestamp": "2026-12-25T22:00:00+08:00", "message_type": 104,
		"nudge": map[string]interface{}{"from": fromObj, "to": toObj, "action": "戳一戳"},
	}
	if evtType == "C2C_MESSAGE_CREATE" {
		d["author"] = map[string]interface{}{"id": from, "user_openid": from, "username": "戳友"}
	} else {
		d["group_openid"] = group
		d["author"] = map[string]interface{}{"id": from, "member_openid": from, "username": "戳友", "member_nickname": "戳友", "member_role": "member"}
	}
	raw, _ := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_POKE_%d", h.n), "op": 0, "s": h.n, "t": evtType, "d": d,
	})
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed nudge: %v", err)
	}
}

func waitSentText(t *testing.T, h *harness, wait time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		select {
		case r := <-h.fp.Sent:
			var body struct {
				Content  string `json:"content"`
				Markdown *struct {
					Content string `json:"content"`
				} `json:"markdown"`
			}
			_ = json.Unmarshal(r.Body, &body)
			if body.Content != "" {
				return body.Content
			}
			if body.Markdown != nil && body.Markdown.Content != "" {
				return body.Markdown.Content
			}
		case <-time.After(40 * time.Millisecond):
		}
	}
	return ""
}

// 其他群友戳机器人：基座把官方 message_type=104/nudge 转成 notice/notify/poke，
// chat 恢复上游反应；即使群未允许主动消息，也通过 poke 事件的 msg_id 票据被动回复。
func TestChatPokeByGroupMemberTargetingBot(t *testing.T) {
	h := newHarness(t)
	h.fp.DenyProactive = true
	group := fmt.Sprintf("G_POKE_OK_%d", time.Now().UnixNano())
	h.say(t, group, "U_PRE", "打个招呼", false, 300*time.Millisecond) // 让基座/插件控制层认识该群
	feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_POKER", "BOT_OPENID", boolPtr(true), false, false)
	got := waitSentText(t, h, 2*time.Second)
	if !strings.Contains(got, "请不要戳nanobot") && !strings.Contains(got, "戳nanobot干嘛") {
		t.Fatalf("群友戳机器人应触发 chat 戳一戳反应，实际: %q", got)
	}
}

// GROUP_AT_MESSAGE_CREATE 下平台可能不填 to.is_you；按事件语义仍视为目标为机器人。
func TestChatPokeAtMessageWithoutIsYou(t *testing.T) {
	h := newHarness(t)
	h.fp.DenyProactive = true
	group := fmt.Sprintf("G_POKE_AT_%d", time.Now().UnixNano())
	h.say(t, group, "U_PRE", "打个招呼", false, 300*time.Millisecond)
	feedNudge(t, h, "GROUP_AT_MESSAGE_CREATE", group, "U_POKER_AT", "BOT_OPENID", nil, false, false)
	got := waitSentText(t, h, 2*time.Second)
	if !strings.Contains(got, "请不要戳nanobot") && !strings.Contains(got, "戳nanobot干嘛") {
		t.Fatalf("GROUP_AT_MESSAGE_CREATE 的戳一戳应触发 chat 反应，实际: %q", got)
	}
	if strings.Contains(got, "在此，有何贵干") {
		t.Fatalf("戳一戳不应被当成普通 @ 空正文消息: %q", got)
	}
}

// 仅其他群友戳机器人才触发：自己戳自己、戳别人、机器人自己的戳、C2C 戳、普通消息里空 nudge 都不应误触发。
func TestChatPokeNegativeCases(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_POKE_NEG_%d", time.Now().UnixNano())

	// 自己戳自己（from==to）
	feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_SELF", "U_SELF", boolPtr(true), false, false)
	// 戳别人（不是机器人）
	feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_A", "U_B", boolPtr(false), false, false)
	// 机器人自己作为来源（from.bot=true）
	feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "BOT_OPENID", "BOT_OPENID", boolPtr(true), false, true)
	// C2C 戳一戳不在本适配范围
	feedNudge(t, h, "C2C_MESSAGE_CREATE", "", "U_FRIEND", "BOT_OPENID", boolPtr(true), false, false)
	if got := waitSentText(t, h, 500*time.Millisecond); got != "" {
		t.Fatalf("非“其他群友戳机器人”不应触发 chat 回复，实际: %q", got)
	}

	// 普通消息即使携带空 nudge:{} 也不能被当成戳一戳（仍按空调指令处理）。
	h.n++
	raw, _ := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_NUDGE_EMPTY_%d", h.n), "op": 0, "s": h.n, "t": "GROUP_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id": fmt.Sprintf("MSG_NUDGE_EMPTY_%d", h.n), "content": "空调开", "group_openid": group,
			"timestamp": "2026-12-25T22:00:00+08:00", "message_type": 0, "nudge": map[string]interface{}{},
			"author": map[string]interface{}{"id": "U_AC", "member_openid": "U_AC", "username": "空调用户", "member_role": "member"},
		},
	})
	if err := h.bot.Feed(raw); err != nil {
		t.Fatal(err)
	}
	if got := waitSentText(t, h, 2*time.Second); !strings.Contains(got, "哔") {
		t.Fatalf("空 nudge 的普通消息不应被当成戳一戳，空调开应正常回复，实际: %q", got)
	}
}
