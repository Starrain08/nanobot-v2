package nb

// Regression tests for the lifecycle-event timestamp bug:
//
//	json: cannot unmarshal number into Go struct field .timestamp of type string
//
// The platform encodes `timestamp` as an integer (Unix seconds) on every
// lifecycle event while message events use an RFC3339 string. Declaring it as
// `string` made the whole event fail to decode and get dropped.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func drainEvents(b *Bot) []map[string]interface{} {
	var out []map[string]interface{}
	for {
		select {
		case raw := <-b.Events():
			var m map[string]interface{}
			if err := json.Unmarshal(raw, &m); err != nil {
				continue
			}
			out = append(out, m)
		default:
			return out
		}
	}
}

func payload(t, body string) []byte {
	return []byte(`{"op":0,"s":1,"t":"` + t + `","d":` + body + `}`)
}

// TestEventTimeEncodings covers every shape the platform uses for `timestamp`.
func TestEventTimeEncodings(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{`1784570534`, 1784570534},                  // integer seconds
		{`"1784570534"`, 1784570534},                // numeric string
		{`1784570534000`, 1784570534},               // milliseconds
		{`1784570534000000`, 1784570534},            // microseconds
		{`"2026-07-21T10:00:00+08:00"`, 1784599200}, // RFC3339
		{`null`, 0},
		{`""`, 0},
	}
	for _, c := range cases {
		var et EventTime
		if err := json.Unmarshal([]byte(c.in), &et); err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if et.Unix() != c.want {
			t.Fatalf("%s => %d, want %d", c.in, et.Unix(), c.want)
		}
	}
	var bad EventTime
	if err := json.Unmarshal([]byte(`"not-a-time"`), &bad); err == nil {
		t.Fatal("garbage timestamp should error")
	}
}

// TestLifecycleEventsWithNumericTimestamp feeds every lifecycle event with the
// documented integer timestamp and asserts it reaches the kernel.
func TestLifecycleEventsWithNumericTimestamp(t *testing.T) {
	const ts = 1784570534
	cases := []struct {
		event    string
		body     string
		notice   string
		hasGroup bool
	}{
		{"GROUP_ADD_ROBOT", `{"group_openid":"G1","op_member_openid":"U1","timestamp":1784570534}`, "group_increase", true},
		{"GROUP_DEL_ROBOT", `{"group_openid":"G1","op_member_openid":"U1","timestamp":1784570534}`, "group_decrease", true},
		{"GROUP_MEMBER_ADD", `{"group_openid":"G1","member_openid":"U2","timestamp":1784570534}`, "group_increase", true},
		{"GROUP_MEMBER_REMOVE", `{"group_openid":"G1","member_openid":"U2","timestamp":1784570534}`, "group_decrease", true},
		{"GROUP_MSG_RECEIVE", `{"group_openid":"G1","timestamp":1784570534}`, "group_msg_toggle", true},
		{"GROUP_MSG_REJECT", `{"group_openid":"G1","timestamp":1784570534}`, "group_msg_toggle", true},
		{"FRIEND_ADD", `{"openid":"U3","timestamp":1784570534}`, "friend_add", false},
		{"FRIEND_DEL", `{"openid":"U3","timestamp":1784570534}`, "friend_recall", false},
	}
	for _, c := range cases {
		t.Run(c.event, func(t *testing.T) {
			b, _ := newTestBot(t)
			if err := b.Feed(payload(c.event, c.body)); err != nil {
				t.Fatalf("feed: %v", err)
			}
			evs := drainEvents(b)
			if len(evs) != 1 {
				t.Fatalf("%s produced %d events, want 1 (event was dropped)", c.event, len(evs))
			}
			ev := evs[0]
			if ev["notice_type"] != c.notice {
				t.Fatalf("notice_type = %v, want %s", ev["notice_type"], c.notice)
			}
			if int64(ev["time"].(float64)) != ts {
				t.Fatalf("time = %v, want %d", ev["time"], ts)
			}
			if c.hasGroup && ev["group_id"] == nil {
				t.Fatalf("group_id missing: %v", ev)
			}
			// group_msg_toggle is a group-level switch: no user attached.
			if ev["notice_type"] != "group_msg_toggle" {
				if ev["user_id"] == nil || ev["user_id"].(float64) == 0 {
					t.Fatalf("user_id missing: %v", ev)
				}
			}
		})
	}
}

// TestGroupJoinRequestEvent covers the request event that pairs with
// Bot.ApproveJoin.
func TestGroupJoinRequestEvent(t *testing.T) {
	b, _ := newTestBot(t)
	body := `{"group_openid":"G1","join_request_id":"JR1","member_openid":"U9",
	          "username":"申请人","apply_at":"2026-11-13T01:00:00+08:00",
	          "apply_source":"self_apply","risk_tips":"",
	          "verify_info":{"method":"verify_message","verify_message":"我是小王"}}`
	if err := b.Feed(payload("GROUP_JOIN_REQUEST", body)); err != nil {
		t.Fatalf("feed: %v", err)
	}
	evs := drainEvents(b)
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	ev := evs[0]
	if ev["post_type"] != "request" || ev["request_type"] != "group" {
		t.Fatalf("bad envelope: %v", ev)
	}
	if ev["flag"] != "JR1" {
		t.Fatalf("flag = %v", ev["flag"])
	}
	if ev["comment"] != "我是小王" {
		t.Fatalf("comment = %v", ev["comment"])
	}
	if ev["user_id"].(float64) == 0 || ev["group_id"].(float64) == 0 {
		t.Fatalf("ids not mapped: %v", ev)
	}
	if int64(ev["time"].(float64)) != 1794502800 { // 2026-11-13T01:00:00+08:00
		t.Fatalf("time = %v", ev["time"])
	}
}

// TestGroupAddRobotRemembersGroup proves get_group_list knows the group right
// after the bot is added, without waiting for a message.
func TestGroupAddRobotRemembersGroup(t *testing.T) {
	b, _ := newTestBot(t)
	if err := b.Feed(payload("GROUP_ADD_ROBOT",
		`{"group_openid":"G_NEW","op_member_openid":"U1","timestamp":1784570534}`)); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)

	resp, _ := b.CallAPI(context.Background(), zero.APIRequest{Action: "get_group_list"})
	if resp.RetCode != 0 {
		t.Fatalf("retcode = %d", resp.RetCode)
	}
	list, ok := resp.Data.Value().([]interface{})
	if !ok || len(list) == 0 {
		t.Fatalf("group list empty right after GROUP_ADD_ROBOT: %v", resp.Data.Raw)
	}
}

// TestMessageTimestampStillAcceptsRFC3339 keeps the message path working.
func TestMessageTimestampStillAcceptsRFC3339(t *testing.T) {
	b, _ := newTestBot(t)
	if err := b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A")); err != nil {
		t.Fatal(err)
	}
	evs := drainEvents(b)
	if len(evs) != 1 {
		t.Fatalf("events = %d", len(evs))
	}
	if got := int64(evs[0]["time"].(float64)); got != 1794477600 {
		t.Fatalf("time = %d", got)
	}
}

// 默认 intents 必须包含 GROUP_MEMBER_EVENT(1<<24)，否则入群/退群事件收不到。
func TestDefaultIntentsCoverGroupMember(t *testing.T) {
	b, _ := newTestBot(t)
	if b.cfg.Intents&IntentGroupMember == 0 {
		t.Fatalf("默认 intents %#x 缺 GROUP_MEMBER_EVENT", b.cfg.Intents)
	}
	if b.cfg.Intents&IntentGroupAndC2C == 0 {
		t.Fatalf("默认 intents %#x 缺 GROUP_AND_C2C_EVENT", b.cfg.Intents)
	}
	if b.cfg.Intents&IntentInteraction == 0 {
		t.Fatalf("默认 intents %#x 缺 INTERACTION", b.cfg.Intents)
	}
}

// 手写 intents 漏了群成员事件时，New 要自动补上。
func TestCustomIntentsGetsGroupMember(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{
		AppID: "1", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(),
		Transport: "none", Intents: IntentGroupAndC2C,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.cfg.Intents&IntentGroupMember == 0 {
		t.Fatalf("自定义 intents %#x 没有被补上 GROUP_MEMBER_EVENT", b.cfg.Intents)
	}
	if b.cfg.Intents&IntentGroupAndC2C == 0 {
		t.Fatalf("自定义 intents 丢了原有位: %#x", b.cfg.Intents)
	}
}

// 事件追踪：收到的事件类型要能查出来（/事件诊断 依赖它）。
func TestRecentEventsRecorded(t *testing.T) {
	b, _ := newTestBot(t)
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_M1", "op": 0, "s": 1, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": "G_TRACE", "member_openid": "U_TRACE",
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	evs := b.RecentEvents(10)
	if len(evs) == 0 {
		t.Fatal("没有记录到事件")
	}
	found := false
	for _, e := range evs {
		if e.Type == "GROUP_MEMBER_ADD" {
			found = true
		}
	}
	if !found {
		t.Fatalf("事件列表里没有 GROUP_MEMBER_ADD: %+v", evs)
	}
}

// 入群事件要真的转成 group_increase notice（并带 member uid）。
func TestGroupMemberAddEmitsIncrease(t *testing.T) {
	b, _ := newTestBot(t)
	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })

	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_M2", "op": 0, "s": 2, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": "G_ADD", "member_openid": "U_ADD",
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("没有 emit 事件")
	}
	s := string(got)
	if !strings.Contains(s, `"notice_type":"group_increase"`) {
		t.Fatalf("notice 不对: %s", s)
	}
	if strings.Contains(s, `"user_id":0`) {
		t.Fatalf("user_id 是 0: %s", s)
	}
}
