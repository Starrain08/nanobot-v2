package nb

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 真实载荷（2026-12-26 真机）：GROUP_MESSAGE_CREATE + message_type=104/nudge，
// 只有 author / nudge.from / nudge.to，没有 member_role。检查基座输出与兜底票据：
//   - 转成 notice/notify/poke，target_id=self_id；
//   - 携带 poke_msg_id，并按该 id 建立被动票据；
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
		"poke_msg_id": "ROBOT1.0_POKE_CHAIN", "target_id": float64(b.selfID), "self_id": float64(b.selfID),
	} {
		if ev[k] != want {
			t.Fatalf("event[%s]=%v, want %v (event=%v)", k, ev[k], want, ev)
		}
	}
	if ev["group_id"].(float64) == 0 || ev["user_id"].(float64) == 0 {
		t.Fatalf("group/user ids missing: %v", ev)
	}
	if _, ok := b.win.TicketFor("ROBOT1.0_POKE_CHAIN"); !ok {
		t.Fatal("poke 事件未建立被动兜底票据")
	}
	if all, known := b.Caps().RecvAllState(SceneGroup, "G_POKE_CHAIN"); all || known {
		t.Fatalf("戳一戳不应把群误记为接收全量消息: all=%v known=%v", all, known)
	}
}

// 被动兜底必须按 poke_msg_id 精确拿票据：即使处理期间又来了普通消息覆盖了
// 「会话最新票据」，也不能把戳一戳回复串到后一条消息的 msg_id 上。
func TestSendGroupPassiveTextUsesExplicitTicketAfterNewerMessage(t *testing.T) {
	b, fp := newTestBot(t)
	defer fp.Close()
	group := "G_EXPLICIT_TICKET"
	var logBuf bytes.Buffer
	b.log.SetOutput(&logBuf)
	b.win.Touch(b.selfID, SceneGroup, group, "ROBOT1.0_POKE_OLD", groupTicketLimit, groupPassiveTTL, "U_POKER")
	// 新普通消息抢占「会话最新票据」
	b.win.Touch(b.selfID, SceneGroup, group, "MSG_LATER", groupTicketLimit, groupPassiveTTL, "U_OTHER")
	if _, err := b.SendGroupPassiveText(context.Background(), group, "ROBOT1.0_POKE_OLD", "请不要戳星雨 >_<"); err != nil {
		t.Fatalf("SendGroupPassiveText: %v", err)
	}
	if logs := logBuf.String(); !strings.Contains(logs, "INFO [api] 发送群消息(") || !strings.Contains(logs, "请不要戳星雨 >_< (id=") || strings.Contains(logs, "(id=0)") {
		t.Fatalf("被动兜底发送成功后缺少后台发送日志: %q", logs)
	}
	logBuf.Reset()
	select {
	case r := <-fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
			MsgSeq  int    `json:"msg_seq"`
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("decode sent body: %v (%s)", err, r.Body)
		}
		if body.MsgID != "ROBOT1.0_POKE_OLD" || body.MsgSeq != 1 {
			t.Fatalf("应使用指定 poke 票据 msg_id=ROBOT1.0_POKE_OLD seq=1，实际 msg_id=%q seq=%d", body.MsgID, body.MsgSeq)
		}
		if body.EventID != "" || strings.Contains(body.Content, "@") {
			t.Fatalf("被动兜底不应带 event_id 或正文 @: event_id=%q content=%q", body.EventID, body.Content)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fakeplatform 没有收到指定票据的被动发送")
	}

	// 票据不存在时必须明确失败，不能偷偷拿会话最新票据（会把回复串到别人消息下）。
	if _, err := b.SendGroupPassiveText(context.Background(), group, "ROBOT1.0_NO_SUCH", "x"); err == nil {
		t.Fatal("missing ticket should fail")
	}
	select {
	case r := <-fp.Sent:
		t.Fatalf("missing ticket should not send anything, got %s", r.Body)
	default:
	}

	// 主动文本发送也不应携带 msg_id/event_id（无票据时也能走）。
	b.Caps().SetProactive(SceneGroup, group, true)
	if _, err := b.SendGroupProactiveText(context.Background(), group, "请不要戳星雨 >_<"); err != nil {
		t.Fatalf("SendGroupProactiveText: %v", err)
	}
	if logs := logBuf.String(); !strings.Contains(logs, "INFO [api] 发送群消息(") || !strings.Contains(logs, "请不要戳星雨 >_< (id=") || strings.Contains(logs, "(id=0)") {
		t.Fatalf("主动发送成功后缺少后台发送日志: %q", logs)
	}
	select {
	case r := <-fp.Sent:
		var body struct {
			Content string `json:"content"`
			MsgID   string `json:"msg_id"`
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("decode proactive body: %v (%s)", err, r.Body)
		}
		if body.MsgID != "" || body.EventID != "" || strings.Contains(body.Content, "@") {
			t.Fatalf("主动回复不应带 msg_id/event_id/@: %+v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fakeplatform 没有收到主动发送")
	}
}
