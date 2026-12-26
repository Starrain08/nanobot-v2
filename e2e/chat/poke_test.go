package chat_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func boolPtr(v bool) *bool { return &v }

// feedNudge 构造官方群/单聊消息事件（message_type=104 + nudge）。
func feedNudge(t *testing.T, h *harness, evtType, group, from, to string, toIsYou *bool, fromIsYou, fromBot bool) string {
	t.Helper()
	h.n++
	pokeID := fmt.Sprintf("POKE_MSG_%d", h.n)
	fromObj := map[string]interface{}{
		"id": from, "member_openid": from, "user_openid": from,
		"username": "戳友", "member_nickname": "戳友", "is_you": fromIsYou, "bot": fromBot,
	}
	toObj := map[string]interface{}{"id": to, "member_openid": to, "user_openid": to, "bot": true}
	if toIsYou != nil {
		toObj["is_you"] = *toIsYou
	}
	d := map[string]interface{}{
		"id": pokeID, "content": "",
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
	return pokeID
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
// chat 用主动文本回复（不能走 poke 事件 msg_id 的被动回复，否则平台自动加 @）。
func TestChatPokeByGroupMemberTargetingBot(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_POKE_OK_%d", time.Now().UnixNano())
	h.say(t, group, "U_PRE", "打个招呼", false, 300*time.Millisecond) // 让基座/插件控制层认识该群
	feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_POKER", "BOT_OPENID", boolPtr(true), false, false)
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("decode sent body: %v (%s)", err, r.Body)
		}
		if !strings.Contains(body.Content, "请不要戳nanobot") && !strings.Contains(body.Content, "戳nanobot干嘛") {
			t.Fatalf("群友戳机器人应触发 chat 戳一戳反应，实际: %q", body.Content)
		}
		if strings.Contains(body.Content, "@") {
			t.Fatalf("戳一戳回复正文不应带 @: %q", body.Content)
		}
		if body.MsgID != "" || body.EventID != "" {
			t.Fatalf("戳一戳回复必须主动发送，不应携带 msg_id/event_id: msg_id=%q event_id=%q", body.MsgID, body.EventID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("群友戳机器人没有收到 chat 回复")
	}
}

// 未允许主动消息时，退回戳一戳事件的被动票据回复（保证功能不依赖主动消息；
// 平台客户端可能对被动回复自动加 @，但这里请求体正文仍是不带 @ 的纯文本）。
func TestChatPokeFallsBackToPassiveWithoutProactive(t *testing.T) {
	h := newHarness(t)
	h.fp.DenyProactive = true
	group := fmt.Sprintf("G_POKE_DENY_%d", time.Now().UnixNano())
	h.say(t, group, "U_PRE", "打个招呼", false, 300*time.Millisecond)
	pokeID := feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_POKER", "BOT_OPENID", boolPtr(true), false, false)
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("decode sent body: %v (%s)", err, r.Body)
		}
		if !strings.Contains(body.Content, "请不要戳nanobot") && !strings.Contains(body.Content, "戳nanobot干嘛") {
			t.Fatalf("未允许主动消息时戳一戳应走被动兜底回复，实际: %q", body.Content)
		}
		if strings.Contains(body.Content, "@") {
			t.Fatalf("被动兜底请求体本身也不应拼接 @: %q", body.Content)
		}
		if body.MsgID != pokeID {
			t.Fatalf("被动兜底必须精确使用戳一戳票据 msg_id=%q，实际 %q (body=%s)", pokeID, body.MsgID, r.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未允许主动消息时戳一戳没有走被动兜底回复")
	}
}

// 未允许主动消息时，首次查询 bot_state 得到 false 后应冷却：连续戳不应每次都打 bot_state，
// 后续直接走被动兜底，避免非白名单/未授权群每次戳一戳都等待甚至超时。
func TestChatPokeProactiveNegativeCache(t *testing.T) {
	h := newHarness(t)
	h.fp.DenyProactive = true
	group := fmt.Sprintf("G_POKE_CACHE_%d", time.Now().UnixNano())
	h.say(t, group, "U_PRE", "打个招呼", false, 300*time.Millisecond)
	countState := func() int {
		return h.fp.Count(func(r fakeplatform.Request) bool {
			return r.Method == "GET" && r.Path == "/v2/groups/"+group+"/bot_state"
		})
	}
	poke1 := feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_POKER", "BOT_OPENID", boolPtr(true), false, false)
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.MsgID != poke1 {
			t.Fatalf("第 1 次戳一戳应走被动票据 %q，实际 %q", poke1, body.MsgID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("第 1 次戳一戳没有被动兜底回复")
	}
	if got := countState(); got != 1 {
		t.Fatalf("第 1 次戳一戳应只查询一次 bot_state，实际 %d", got)
	}
	poke2 := feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_POKER", "BOT_OPENID", boolPtr(true), false, false)
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.MsgID != poke2 {
			t.Fatalf("第 2 次戳一戳应走被动票据 %q，实际 %q", poke2, body.MsgID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("第 2 次戳一戳没有被动兜底回复")
	}
	if got := countState(); got != 1 {
		t.Fatalf("冷却期内第 2 次戳一戳不应重复查询 bot_state，实际共 %d 次", got)
	}
}

// 主动消息权限看似存在但平台发送被拒（如 40034105）：本条应立即回退精确的被动票据，
// 且后续戳一戳进入冷却期，不再每次都先撞一次主动接口。
func TestChatPokeFallsBackWhenProactiveSendRejected(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_POKE_REJECT_%d", time.Now().UnixNano())
	h.say(t, group, "U_PRE", "打个招呼", false, 300*time.Millisecond)
	h.fp.SendInterceptor = func(attempts int, r fakeplatform.Request) *fakeplatform.SendResult {
		var body struct {
			MsgID   string `json:"msg_id"`
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.MsgID == "" && body.EventID == "" {
			return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
				"err_code": 40034105, "message": "主动消息未授权",
			}}
		}
		return nil
	}
	countState := func() int {
		return h.fp.Count(func(r fakeplatform.Request) bool {
			return r.Method == "GET" && r.Path == "/v2/groups/"+group+"/bot_state"
		})
	}
	poke1 := feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_POKER", "BOT_OPENID", boolPtr(true), false, false)
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("decode sent body: %v (%s)", err, r.Body)
		}
		if body.MsgID != poke1 {
			t.Fatalf("主动被拒后应精确回退戳一戳票据 %q，实际 %q", poke1, body.MsgID)
		}
		if strings.Contains(body.Content, "@") {
			t.Fatalf("被动兜底正文不应含 @: %q", body.Content)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("主动消息被拒后没有回退被动回复")
	}
	if got := countState(); got != 1 {
		t.Fatalf("首次戳一戳应查询一次 bot_state，实际 %d", got)
	}
	if h.fp.Count(func(r fakeplatform.Request) bool {
		var b struct {
			MsgID   string `json:"msg_id"`
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(r.Body, &b)
		return r.Method == "POST" && strings.HasSuffix(r.Path, "/messages") && b.MsgID == "" && b.EventID == ""
	}) != 1 {
		t.Fatalf("首次戳一戳应只尝试一次主动发送")
	}
	poke2 := feedNudge(t, h, "GROUP_MESSAGE_CREATE", group, "U_POKER", "BOT_OPENID", boolPtr(true), false, false)
	select {
	case r := <-h.fp.Sent:
		var body struct {
			MsgID string `json:"msg_id"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.MsgID != poke2 {
			t.Fatalf("冷却期内第 2 次戳一戳应直接走被动票据 %q，实际 %q", poke2, body.MsgID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("第 2 次戳一戳没有被动兜底回复")
	}
	if got := countState(); got != 1 {
		t.Fatalf("冷却期内不应重复查询 bot_state，实际共 %d 次", got)
	}
	if n := h.fp.Count(func(r fakeplatform.Request) bool {
		var b struct {
			MsgID   string `json:"msg_id"`
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(r.Body, &b)
		return r.Method == "POST" && strings.HasSuffix(r.Path, "/messages") && b.MsgID == "" && b.EventID == ""
	}); n != 1 {
		t.Fatalf("冷却期内不应重复尝试主动发送，实际主动 POST 共 %d 次", n)
	}
}

// GROUP_AT_MESSAGE_CREATE 下平台可能不填 to.is_you；按事件语义仍视为目标为机器人。
func TestChatPokeAtMessageWithoutIsYou(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_POKE_AT_%d", time.Now().UnixNano())
	h.say(t, group, "U_PRE", "打个招呼", false, 300*time.Millisecond)
	feedNudge(t, h, "GROUP_AT_MESSAGE_CREATE", group, "U_POKER_AT", "BOT_OPENID", nil, false, false)
	got := waitSentText(t, h, 2*time.Second)
	if !strings.Contains(got, "请不要戳nanobot") && !strings.Contains(got, "戳nanobot干嘛") {
		t.Fatalf("GROUP_AT_MESSAGE_CREATE 的戳一戳应触发 chat 反应，实际: %q", got)
	}
	if strings.Contains(got, "@") {
		t.Fatalf("戳一戳回复不应带 @: %q", got)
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
