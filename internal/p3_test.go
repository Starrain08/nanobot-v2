package nb

// P3：群消息 msg_id → 私聊回复 + 群内/私聊共享被动配额（依据 2026-12-16 真机实测）。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func feedP3GroupMessage(t *testing.T, b *Bot) int64 {
	t.Helper()
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_P3", "op": 0, "s": 1, "t": "GROUP_AT_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id": "MSG_P3", "content": "hi", "group_openid": "G_P3",
			"timestamp": "2026-12-16T20:00:00+08:00", "message_type": 0,
			"author": map[string]interface{}{
				"id": "USER_OID_A", "member_openid": "MEM_OID_A",
				"username": "测试用户", "member_role": "member",
			},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	return b.IDs().PutMsg("MSG_P3")
}

func TestSendC2CByGroupMsgSharedQuota(t *testing.T) {
	b, fp := newTestBot(t)
	mid := feedP3GroupMessage(t, b)
	ctx := context.Background()

	// 服务端对同一 msg_id 的总次数限制为 5（群内+私聊共用）。
	fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
		if n >= 6 {
			return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
				"err_code": 40034128, "message": "被动回复时间或者次数超过限制",
			}}
		}
		return nil
	}
	type step struct {
		c2c bool
	}
	steps := []step{{false}, {true}, {false}, {true}, {false}}
	for i, st := range steps {
		var err error
		if st.c2c {
			_, err = b.SendC2CByGroupMsg(ctx, mid, message.Message{message.Text("c2c")})
		} else {
			_, err = b.SendGroup(ctx, "G_P3", message.Message{message.Text("group")})
		}
		if err != nil {
			t.Fatalf("step %d: %v", i+1, err)
		}
	}
	if _, err := b.SendC2CByGroupMsg(ctx, mid, message.Message{message.Text("over")}); !errors.Is(err, ErrNoReplyWindow) {
		t.Fatalf("6th shared send err = %v, want ErrNoReplyWindow", err)
	}

	bodies := sendBodies(t, fp)
	var msgPaths []string
	for _, r := range fp.Requests() {
		if r.Method == "POST" && strings.HasSuffix(r.Path, "/messages") {
			msgPaths = append(msgPaths, r.Path)
		}
	}
	if len(bodies) != 6 {
		t.Fatalf("message requests = %d, want 6", len(bodies))
	}
	wantSeqs := []int{1, 2, 3, 4, 5, 6}
	wantPaths := []string{
		"/v2/groups/G_P3/messages", "/v2/users/USER_OID_A/messages",
		"/v2/groups/G_P3/messages", "/v2/users/USER_OID_A/messages",
		"/v2/groups/G_P3/messages", "/v2/users/USER_OID_A/messages",
	}
	for i, body := range bodies {
		if body["msg_id"] != "MSG_P3" {
			t.Fatalf("send %d msg_id = %v, want shared MSG_P3", i+1, body["msg_id"])
		}
		if int(body["msg_seq"].(float64)) != wantSeqs[i] {
			t.Fatalf("send %d msg_seq = %v, want %d", i+1, body["msg_seq"], wantSeqs[i])
		}
		if i < len(msgPaths) && msgPaths[i] != wantPaths[i] {
			t.Fatalf("send %d path = %s, want %s", i+1, msgPaths[i], wantPaths[i])
		}
	}
}

func TestSendC2CByGroupMsgErrors(t *testing.T) {
	cases := []struct {
		name string
		code int
		want error
	}{
		{"not friend", 40054004, ErrNotFriend},
		{"friend verify failed", 40054006, ErrNotFriend},
		{"invalid target", 40034024, ErrInvalidC2CTarget},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, fp := newTestBot(t)
			mid := feedP3GroupMessage(t, b)
			fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
				return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
					"err_code": tc.code, "message": "x",
				}}
			}
			_, err := b.SendC2CByGroupMsg(context.Background(), mid, message.Message{message.Text("x")})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSendC2CByGroupMsgRejectsNonGroup(t *testing.T) {
	b, _ := newTestBot(t)
	ctx := context.Background()
	if _, err := b.SendC2CByGroupMsg(ctx, 123456789, message.Message{message.Text("x")}); !errors.Is(err, ErrNotGroupMessage) {
		t.Fatalf("unknown mid err = %v, want ErrNotGroupMessage", err)
	}
	// C2C 消息的票据不能拿来走「群 msg_id 私聊回复」。
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_C2C", "op": 0, "s": 2, "t": "C2C_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id": "MSG_C2C", "content": "hi", "timestamp": "2026-12-16T20:00:00+08:00",
			"author": map[string]interface{}{"user_openid": "U_C2C", "id": "U_C2C"},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	mid := b.IDs().PutMsg("MSG_C2C")
	if _, err := b.SendC2CByGroupMsg(ctx, mid, message.Message{message.Text("x")}); !errors.Is(err, ErrNotGroupMessage) {
		t.Fatalf("c2c mid err = %v, want ErrNotGroupMessage", err)
	}
}

func TestWindowTicketLevelOps(t *testing.T) {
	w := NewWindow()
	const self = int64(42)
	w.Touch(self, SceneGroup, "G", "M", 50, time.Minute, "U_SENDER")
	tk, ok := w.TicketFor("M")
	if !ok || tk.SenderOID != "U_SENDER" || tk.OriginScene != SceneGroup || tk.OriginTarget != "G" {
		t.Fatalf("ticket = %+v ok=%v", tk, ok)
	}
	a, _ := w.NextTicket("M")
	b2, _ := w.NextTicket("M")
	if a.Seq != 1 || b2.Seq != 2 {
		t.Fatalf("seqs = %d,%d want 1,2", a.Seq, b2.Seq)
	}
	w.BumpTicket("M", 5)
	c, _ := w.NextTicket("M")
	if c.Seq != 6 {
		t.Fatalf("after bump seq = %d, want 6", c.Seq)
	}
	w.InvalidateTicket("M")
	if _, ok := w.TicketFor("M"); ok {
		t.Fatal("ticket should be invalidated")
	}
	if _, ok := w.Next(self, SceneGroup, "G"); ok {
		t.Fatal("latest conversation ticket should be removed too")
	}
}

func TestFriendErrorKeepsGroupTicket(t *testing.T) {
	b, fp := newTestBot(t)
	mid := feedP3GroupMessage(t, b)
	ctx := context.Background()
	fp.SendInterceptor = func(n int, r fakeplatform.Request) *fakeplatform.SendResult {
		if strings.HasPrefix(r.Path, "/v2/users/") {
			return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
				"err_code": 40054004, "message": "无好友关系",
			}}
		}
		return nil
	}
	if _, err := b.SendC2CByGroupMsg(ctx, mid, message.Message{message.Text("c2c")}); !errors.Is(err, ErrNotFriend) {
		t.Fatalf("c2c err = %v, want ErrNotFriend", err)
	}
	// 私聊失败后，同一群消息的票据仍可用于群内回复。
	if _, err := b.SendGroup(ctx, "G_P3", message.Message{message.Text("group")}); err != nil {
		t.Fatalf("group reply after private failure: %v", err)
	}
}

func TestReplyC2CFromGroupHelper(t *testing.T) {
	b, _ := newTestBot(t)
	mid := feedP3GroupMessage(t, b)
	zctx := &zero.Ctx{Event: &zero.Event{SelfID: b.SelfID(), MessageID: mid}}
	if _, err := ReplyC2CFromGroup(zctx, message.Message{message.Text("hi")}); err != nil {
		t.Fatalf("helper: %v", err)
	}
}
