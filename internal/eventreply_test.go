package nb

// 事件触发的消息分两类：
//   - INTERACTION_CREATE / GROUP_ADD_ROBOT / GROUP_MSG_RECEIVE —— 可以带 event_id 做被动回复；
//   - GROUP_MEMBER_ADD / GROUP_MEMBER_REMOVE 等 —— **不支持**（会 40034027），只能用主动消息。
//
// 这两条都要锁住，否则"入群欢迎"要么静默丢失、要么必然报错。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// 按钮回调这类事件：普通 SendGroup 会自动带上 event_id。
func TestInteractionSendUsesEventID(t *testing.T) {
	b, fp := newTestBot(t)
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_INT_1", "op": 0, "s": 3, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id": "INT_1", "type": 11, "scene": "group", "chat_type": 1,
			"group_openid": "G_INT", "group_member_openid": "U_INT",
			"timestamp": "2026-11-30T15:00:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": "cell:A1", "button_id": "cell:A1",
				},
			},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}

	if _, err := b.SendGroup(context.Background(), "G_INT", message.Message{
		message.Text("收到"),
	}); err != nil {
		t.Fatalf("按钮回调后的回复失败: %v", err)
	}
	rec := fp.Requests()[len(fp.Requests())-1]
	var body map[string]interface{}
	_ = json.Unmarshal(rec.Body, &body)
	if body["event_id"] != "EVT_INT_1" {
		t.Fatalf("没有用 event_id 做被动回复: %s", rec.Body)
	}
	if seq, _ := body["msg_seq"].(float64); seq < 1 {
		t.Fatalf("event 回复缺 msg_seq: %s", rec.Body)
	}
}

// 入群事件不支持 event_id 被动回复：没有主动消息权限时必须明确失败，
// 而不是硬塞 event_id 让平台回 40034027。
func TestMemberEventDoesNotUseEventID(t *testing.T) {
	b, _ := newTestBot(t)
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_MEMBER_9", "op": 0, "s": 4, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": "G_WELCOME", "member_openid": "U_NEW",
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}

	_, err := b.SendGroup(context.Background(), "G_WELCOME", message.Message{
		message.Text("欢迎~"),
	})
	if err == nil {
		t.Fatal("入群事件不该被当成可被动回复的事件")
	}
	if !errors.Is(err, ErrNoReplyWindow) {
		t.Fatalf("错误类型不对: %v", err)
	}
}

// 群被动回复窗口是 60 分钟（不是 5 分钟）。
func TestGroupPassiveTTLIs60Minutes(t *testing.T) {
	if groupPassiveTTL != 60*time.Minute {
		t.Fatalf("groupPassiveTTL = %v, want 60m", groupPassiveTTL)
	}
}

// 本地票据按官方上界 50 预留序号（不按 bot_state 的 admin 推断 5/50），
// 第 51 条本地拒绝。
func TestGroupTicketLocalUpperBound50(t *testing.T) {
	b, _ := newTestBot(t)
	gid := b.IDs().IID("group", "G_QUOTA")
	b.rememberGroup(gid, "G_QUOTA")
	b.caps.SetBotAdmin(SceneGroup, "G_QUOTA", true)

	raw, _ := json.Marshal(map[string]interface{}{
		"id": "MSG_QUOTA", "op": 0, "s": 5, "t": "GROUP_AT_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id": "MSG_QUOTA", "content": " hi", "group_openid": "G_QUOTA",
			"timestamp": "2026-11-30T16:00:00+08:00", "message_type": 0,
			"author": map[string]interface{}{
				"id": "U_Q", "member_openid": "U_Q", "username": "甲",
				"member_role": "admin",
			},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}

	for i := 0; i < 50; i++ {
		if _, err := b.SendGroup(context.Background(), "G_QUOTA", message.Message{
			message.Text("x"),
		}); err != nil {
			t.Fatalf("第 %d 条回复失败（本地上限应为 50）: %v", i+1, err)
		}
	}
	if _, err := b.SendGroup(context.Background(), "G_QUOTA", message.Message{message.Text("x")}); !errors.Is(err, ErrNoReplyWindow) {
		t.Fatalf("第 51 条应返回 ErrNoReplyWindow，得到 %v", err)
	}
}

// 平台返回 40034128（实际 5 次上限）时直接返回 ErrNoReplyWindow，
// 即使群允许主动消息也不能静默改发主动消息（实测：bot 为 admin 仍可能是 5 次）。
func TestQuotaExceededDoesNotFallBackToActive(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G_QEX", "U_Q", "hi", "MSG_QEX"))
	b.Caps().SetProactive(SceneGroup, "G_QEX", true)
	fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
		return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
			"err_code": 40034128, "message": "被动回复时间或者次数超过限制",
		}}
	}
	_, err := b.SendGroup(context.Background(), "G_QEX", message.Message{message.Text("x")})
	if !errors.Is(err, ErrNoReplyWindow) {
		t.Fatalf("err = %v, want ErrNoReplyWindow", err)
	}
	if n := len(sendBodies(t, fp)); n != 1 {
		t.Fatalf("requests = %d, want 1 (no active fallback)", n)
	}
}

// 网关重放同一个事件时不能重复执行插件。
func TestDuplicateEventIgnored(t *testing.T) {
	b, _ := newTestBot(t)
	var n int
	b.SetHook(func(raw []byte) {
		if strings.Contains(string(raw), "\"group_increase\"") {
			n++
		}
	})
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_DUP_1", "op": 0, "s": 7, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": "G_DUP", "member_openid": "U_DUP",
		},
	})
	for i := 0; i < 3; i++ {
		if err := b.Feed(raw); err != nil {
			t.Fatalf("feed: %v", err)
		}
	}
	if n != 1 {
		t.Fatalf("同一事件执行了 %d 次，want 1", n)
	}
}

// 头像清晰度：默认 640，事件里带的小图（/100）也要被升级。
func TestAvatarSizeUpgraded(t *testing.T) {
	if got := AvatarURL("123", "oid", 0); !strings.HasSuffix(got, "/640") {
		t.Fatalf("默认尺寸应为 640，得到 %s", got)
	}
	if got := upgradeAvatarSize("https://thirdqq.qlogo.cn/qqapp/123/abc/100"); !strings.HasSuffix(got, "/640") {
		t.Fatalf("小图应升级到 640，得到 %s", got)
	}
	// 非标准形状原样返回
	for _, u := range []string{"", "https://x/y.png", "https://thirdqq.qlogo.cn/qqapp/123/abc/"} {
		if got := upgradeAvatarSize(u); got != u {
			t.Fatalf("不应改动 %q，得到 %q", u, got)
		}
	}
}
