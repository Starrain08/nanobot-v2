package nb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// 真实载荷（2026-12-26 真机）：GROUP_MESSAGE_CREATE + message_type=104/nudge，
// 只有 author / nudge.from / nudge.to，没有 member_role。检查基座输出与票据标记：
//   - 转成 notice/notify/poke，target_id=self_id，并携带可供 Reply 的内部 message_id；
//   - 按该 id 建立带 PreferProactive 标记的被动票据；
//   - 戳一戳不会被误记为「群开启全量消息」。
func TestPokeEventNoticeTicketAndNoRecvAllPollution(t *testing.T) {
	b, fp := newTestBot(t)
	defer fp.Close()
	raw := []byte(`{
		"id":"GROUP_MESSAGE_CREATE:evt1","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE",
		"d":{
			"author":{"id":"U_POKER","member_openid":"U_POKER","username":"星雨","member_nickname":"星雨","union_openid":""},
			"content":"星雨戳了戳你","group_id":"G_POKE_CHAIN","group_openid":"G_POKE_CHAIN",
			"id":"ROBOT1.0_POKE_CHAIN","message_type":104,
			"nudge":{"action":"戳一戳",
				"from":{"id":"U_POKER","member_openid":"U_POKER","username":"星雨","member_nickname":"星雨","union_openid":""},
				"to":{"bot":true,"id":"BOT_OPENID","is_you":true,"member_openid":"BOT_OPENID","username":"星雨","member_nickname":"星雨","union_openid":""}},
			"timestamp":"2026-12-26T12:05:54+08:00"
		}
	}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed poke: %v", err)
	}
	var evs []map[string]interface{}
	for {
		select {
		case raw := <-b.Events():
			var m map[string]interface{}
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("bad event json: %v", err)
			}
			evs = append(evs, m)
		default:
			goto drained
		}
	}
drained:
	if len(evs) != 1 {
		t.Fatalf("want 1 event, got %d: %v", len(evs), evs)
	}
	ev := evs[0]
	for k, want := range map[string]interface{}{
		"post_type": "notice", "notice_type": "notify", "sub_type": "poke",
		"target_id": float64(b.selfID), "self_id": float64(b.selfID),
	} {
		if ev[k] != want {
			t.Fatalf("event[%s]=%v, want %v (event=%v)", k, ev[k], want, ev)
		}
	}
	if ev["group_id"].(float64) == 0 || ev["user_id"].(float64) == 0 {
		t.Fatalf("group/user ids missing: %v", ev)
	}
	mid, ok := ev["message_id"].(float64)
	if !ok || mid == 0 {
		t.Fatalf("戳一戳通知应携带内部 message_id 供 Reply 精确绑定票据: %v", ev["message_id"])
	}
	tk, ok := b.win.TicketFor("ROBOT1.0_POKE_CHAIN")
	if !ok || !tk.PreferProactive {
		t.Fatalf("poke 事件应建立带 PreferProactive 的被动兜底票据: ok=%v tk=%+v", ok, tk)
	}
	if all, known := b.Caps().RecvAllState(SceneGroup, "G_POKE_CHAIN"); all || known {
		t.Fatalf("戳一戳不应把群误记为接收全量消息: all=%v known=%v", all, known)
	}
}

// 普通发送通道对戳一戳票据的行为：即使处理期间又来了普通消息覆盖了「会话最新
// 票据」，通过标准的 Reply(ctx.Event.MessageID) 仍精确绑定原戳一戳票据；主动允许时
// 优先无 msg_id 主动发送，未允许时自动回退为该票据的被动回复。
func TestPokeTicketPrefersProactiveAndFallsBackViaReply(t *testing.T) {
	b, fp := newTestBot(t)
	defer fp.Close()
	group := "G_POKE_NORMAL_CHANNEL"
	mid := b.ids.PutMsg("ROBOT1.0_POKE_OLD")
	tk := b.win.Touch(b.selfID, SceneGroup, group, "ROBOT1.0_POKE_OLD", groupTicketLimit, groupPassiveTTL, "U_POKER")
	tk.PreferProactive = true
	// 新普通消息抢占「会话最新票据」
	b.win.Touch(b.selfID, SceneGroup, group, "MSG_LATER", groupTicketLimit, groupPassiveTTL, "U_OTHER")

	readBody := func() (content, msgID, eventID string, seq int, hasRef bool) {
		t.Helper()
		select {
		case r := <-fp.Sent:
			var body struct {
				Content          string          `json:"content"`
				MsgID            string          `json:"msg_id"`
				MsgSeq           int             `json:"msg_seq"`
				EventID          string          `json:"event_id"`
				MessageReference json.RawMessage `json:"message_reference"`
			}
			if err := json.Unmarshal(r.Body, &body); err != nil {
				t.Fatalf("decode sent body: %v (%s)", err, r.Body)
			}
			return body.Content, body.MsgID, body.EventID, body.MsgSeq, len(body.MessageReference) > 0 && string(body.MessageReference) != "null"
		case <-time.After(2 * time.Second):
			t.Fatal("fakeplatform 没有收到发送")
			return
		}
	}
	msg := message.Message{message.Reply(mid), message.Text("请不要戳星雨 >_<")}

	// 1) 群允许主动消息：优先主动发送，不带 msg_id/event_id/message_reference，正文无 @；
	//    主动发送未消耗被动配额，票据本地序号应归还为 0。
	b.Caps().SetProactive(SceneGroup, group, true)
	if _, err := b.SendGroup(context.Background(), group, msg); err != nil {
		t.Fatalf("active SendGroup: %v", err)
	}
	content, msgID, eventID, _, hasRef := readBody()
	if content != "请不要戳星雨 >_<" || strings.Contains(content, "@") {
		t.Fatalf("主动回复正文错误: %q", content)
	}
	if msgID != "" || eventID != "" || hasRef {
		t.Fatalf("主动回复不应带 msg_id/event_id/message_reference: msg_id=%q event_id=%q ref=%v", msgID, eventID, hasRef)
	}
	if got, ok := b.win.TicketFor("ROBOT1.0_POKE_OLD"); !ok || got.Seq != 0 || !got.PreferProactive {
		t.Fatalf("主动成功不应消耗被动票据本地序号/标记: ok=%v seq=%d prefer=%v", ok, got.Seq, got.PreferProactive)
	}

	// 2) 群未允许主动消息：正常通道自动回退为原戳一戳票据的被动回复（不是后到的 MSG_LATER）。
	b.Caps().SetProactive(SceneGroup, group, false)
	if _, err := b.SendGroup(context.Background(), group, msg); err != nil {
		t.Fatalf("passive fallback SendGroup: %v", err)
	}
	content, msgID, eventID, seq, hasRef := readBody()
	if !strings.Contains(content, "请不要戳星雨") || strings.Contains(content, "@") {
		t.Fatalf("被动兜底请求体正文错误: %q", content)
	}
	if msgID != "ROBOT1.0_POKE_OLD" || seq != 1 || eventID != "" || hasRef {
		t.Fatalf("被动兜底应精确使用 poke 票据 seq=1 且无引用/event_id: msg_id=%q seq=%d event_id=%q ref=%v", msgID, seq, eventID, hasRef)
	}
}

// 群看似允许主动消息但平台拒绝 40034105：普通发送通道自动回退到戳一戳被动票据，
// 同时撤销主动权限缓存，后续由插件冷却后直接走被动。
func TestPokeTicketActiveRejectedFallsBackPassive(t *testing.T) {
	b, fp := newTestBot(t)
	defer fp.Close()
	group := "G_POKE_REJECT"
	mid := b.ids.PutMsg("ROBOT1.0_POKE_REJECT")
	tk := b.win.Touch(b.selfID, SceneGroup, group, "ROBOT1.0_POKE_REJECT", groupTicketLimit, groupPassiveTTL, "U_POKER")
	tk.PreferProactive = true
	b.Caps().SetProactive(SceneGroup, group, true)
	fp.SendInterceptor = func(attempts int, r fakeplatform.Request) *fakeplatform.SendResult {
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
	id, err := b.SendGroup(context.Background(), group, message.Message{message.Reply(mid), message.Text("请不要戳星雨 >_<")})
	if err != nil || id == 0 {
		t.Fatalf("主动被拒后应被动兜底成功: id=%d err=%v", id, err)
	}
	select {
	case r := <-fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
			MsgSeq  int    `json:"msg_seq"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.MsgID != "ROBOT1.0_POKE_REJECT" || body.MsgSeq != 1 || strings.Contains(body.Content, "@") {
			t.Fatalf("回退应使用 poke 票据 seq=1 且正文无 @: %+v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fakeplatform 没有收到被动兜底发送")
	}
	if b.Caps().Proactive(SceneGroup, group) {
		t.Fatal("40034105 后应撤销主动权限缓存")
	}
}
