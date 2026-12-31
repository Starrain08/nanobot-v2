package nb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// 按钮回调必须自动回应，否则客户端一直 loading。
func TestInteractionAutoAck(t *testing.T) {
	b, fp := newTestBot(t)

	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_INT1", "op": 0, "s": 1, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  "1b13d569-4610-4ab9-bc51-feecc5def6d4",
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        "G_INT",
			"group_member_openid": "U_INT",
			"timestamp":           "2026-11-29T20:00:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": "confirm:once", "button_id": "allow-once",
				},
			},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}

	select {
	case rec := <-fp.Acked:
		if !strings.Contains(rec.Path, "/interactions/1b13d569-4610-4ab9-bc51-feecc5def6d4") {
			t.Fatalf("回应路径不对: %s", rec.Path)
		}
		// 官方 SDK 要求携带 X-Callback-AppID，否则客户端会报“请求第三方失败”。
		if got := rec.Header.Get("X-Callback-AppID"); got != "7000" {
			t.Fatalf("X-Callback-AppID = %q, want %q", got, "7000")
		}
		var body struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(rec.Body, &body); err != nil {
			t.Fatalf("body: %v (%s)", err, rec.Body)
		}
		if body.Code != InteractionOK {
			t.Fatalf("code = %d, want 0", body.Code)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("没有自动回应按钮回调；已捕获请求: %v", fp.Paths())
	}

	// 同一个 id 再回应一次不应真的发请求（平台只接受一次）
	if err := b.RespondInteraction(context.Background(), "1b13d569-4610-4ab9-bc51-feecc5def6d4", InteractionNoPerm); err != nil {
		t.Fatalf("second ack: %v", err)
	}
	select {
	case <-fp.Acked:
		t.Fatal("重复回应不该再发请求")
	case <-time.After(300 * time.Millisecond):
	}
}

// markdown + keyboard 一起发：msg_type=2，keyboard 挂在顶层。
func TestSendMarkdownWithKeyboard(t *testing.T) {
	b, fp := newTestBot(t)

	kb := SimpleKeyboard([]string{"打卡"}, []string{"排行榜"})
	post := MessagePost{
		MsgType:  2,
		Markdown: &Markdown{Content: "# 标题\n正文"},
		Keyboard: &kb,
	}
	raw, _ := json.Marshal(post)

	// 直接用底层发送：走 /v2/groups/{oid}/messages
	if err := b.api.Do(context.Background(), "POST", "/v2/groups/G_KB/messages", post, nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	rec := fp.Requests()[len(fp.Requests())-1]
	if !strings.Contains(rec.Path, "/groups/G_KB/messages") {
		t.Fatalf("path=%s", rec.Path)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(rec.Body, &got); err != nil {
		t.Fatalf("body: %v", err)
	}
	if got["msg_type"].(float64) != 2 {
		t.Fatalf("msg_type=%v, want 2", got["msg_type"])
	}
	if _, ok := got["markdown"]; !ok {
		t.Fatalf("缺 markdown: %s", rec.Body)
	}
	kbField, ok := got["keyboard"].(map[string]interface{})
	if !ok {
		t.Fatalf("缺 keyboard: %s", rec.Body)
	}
	rows := kbField["content"].(map[string]interface{})["rows"].([]interface{})
	btn := rows[0].(map[string]interface{})["buttons"].([]interface{})[0].(map[string]interface{})
	render := btn["render_data"].(map[string]interface{})
	if render["label"] == "" || render["visited_label"] == "" {
		t.Fatalf("按钮缺 label/visited_label: %s", raw)
	}
	act := btn["action"].(map[string]interface{})
	if act["unsupport_tips"] == "" {
		t.Fatalf("按钮缺 unsupport_tips: %s", raw)
	}
	if act["permission"].(map[string]interface{})["type"].(float64) != 2 {
		t.Fatalf("permission.type 应为 2: %s", raw)
	}
}

// 群里的按钮回调只带 group_member_openid：user_id 必须是这个成员的 IID，
// 不能是 0（之前正是 0，导致入群验证按 (群,用户) 找不到会话，点击毫无反应）。
func TestInteractionGroupMemberOpenID(t *testing.T) {
	b, _ := newTestBot(t)

	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_INT2", "op": 0, "s": 2, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  "06915133-7aef-46ed-94f7-c50939e285ae",
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        "G_INT2",
			"group_member_openid": "M_INT2",
			"timestamp":           "2026-11-30T10:05:21+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": "cell:B1", "button_id": "cell:B1",
				},
			},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}

	gid := b.IDs().IID("group", "G_INT2")
	hit, ok := b.LastInteraction(gid)
	if !ok {
		t.Fatal("没有记录按钮回调")
	}
	if hit.UID == 0 {
		t.Fatal("user_id 为 0：群回调没读 group_member_openid")
	}
	want := b.IDs().IID("member", "M_INT2")
	if hit.UID != want {
		t.Fatalf("UID=%d, want member IID %d", hit.UID, want)
	}
	if hit.Data != "cell:B1" || hit.ButtonID != "cell:B1" {
		t.Fatalf("按钮数据不对: %+v", hit)
	}
}

// 事件被动回复（event_id）不该被当成"没有被动窗口"：
// 入群、按钮回调都没有 msg_id，全靠 event_id 回复。
func TestEventReplyNeedsNoMsgID(t *testing.T) {
	b, fp := newTestBot(t)

	// 群里没开主动消息，也没有任何 msg_id 票据
	if _, err := b.SendGroup(context.Background(), "G_EV", message.Message{
		nbEventReply("EVT_REPLY"),
		message.Text("验证通过"),
	}); err != nil {
		t.Fatalf("event_id 回复失败: %v", err)
	}

	rec := fp.Requests()[len(fp.Requests())-1]
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body, &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body["event_id"] != "EVT_REPLY" {
		t.Fatalf("请求里没有 event_id: %s", rec.Body)
	}
	if _, ok := body["msg_id"]; ok {
		t.Fatalf("不该带 msg_id: %s", rec.Body)
	}
	// 同一事件的多条回复靠 msg_seq 去重
	if seq, _ := body["msg_seq"].(float64); seq < 1 {
		t.Fatalf("event 回复应带递增 msg_seq: %s", rec.Body)
	}
}

// nbEventReply 是 EventReplySegment 的测试别名，避免和 message 包名冲突。
func nbEventReply(id string) message.Segment { return EventReplySegment(id) }

// 同步 ACK 钩子：插件在事件分发前决定非默认 code（如无权限）时，基座必须只发
// 该 code，且不再安排延迟 120ms 的自动 code=0（避免假“操作成功”）。
func TestInteractionAckHookOverridesAutoOK(t *testing.T) {
	b, fp := newTestBot(t)
	const prefix = "test-hook:"
	RegisterInteractionAckHook(func(info InteractionAckInfo) (int, bool) {
		if strings.HasPrefix(info.Data, prefix) {
			return InteractionAdminOnly, true
		}
		return 0, false
	})
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_INT_HOOK", "op": 0, "s": 1, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  "int-hook-custom-code",
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        "G_INT_HOOK",
			"group_member_openid": "U_INT_HOOK",
			"timestamp":           "2026-11-29T20:00:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": prefix + "deny", "button_id": "hook-btn",
				},
			},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	select {
	case rec := <-fp.Acked:
		var body struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(rec.Body, &body); err != nil {
			t.Fatalf("body: %v", err)
		}
		if body.Code != InteractionAdminOnly {
			t.Fatalf("hook ack code = %d, want %d (%s)", body.Code, InteractionAdminOnly, rec.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hook custom ack not sent")
	}
	// 等待超过默认自动 ACK 的 120ms，确认不会补发 code=0。
	select {
	case rec := <-fp.Acked:
		t.Fatalf("unexpected second ack after hook override: %s", rec.Body)
	case <-time.After(350 * time.Millisecond):
	}
}

// 同一群快速连点多枚按钮时，每个 notice 事件必须携带自己的回调数据；
// InteractionOf 只读当前事件 RawEvent，不受 LastInteraction 被后续点击覆盖影响。
func TestInteractionOfReturnsCurrentEventData(t *testing.T) {
	b, _ := newTestBot(t)
	mk := func(outer, iid, data string) []byte {
		raw, _ := json.Marshal(map[string]interface{}{
			"id": outer, "op": 0, "s": 1, "t": "INTERACTION_CREATE",
			"d": map[string]interface{}{
				"id": iid, "type": 11, "scene": "group", "chat_type": 1,
				"group_openid": "G_INT_RACE", "group_member_openid": "M_INT_RACE",
				"timestamp": "2026-12-28T23:30:00+08:00",
				"data": map[string]interface{}{"type": 11, "resolved": map[string]interface{}{
					"button_data": data, "button_id": data,
				}},
			},
		})
		return raw
	}
	// 两枚相邻格子的按钮背靠背到达（E2 先到，E3 后到）。
	if err := b.Feed(mk("EVT_RACE_E2", "INT_RACE_E2", "cell:E2")); err != nil {
		t.Fatal(err)
	}
	if err := b.Feed(mk("EVT_RACE_E3", "INT_RACE_E3", "cell:E3")); err != nil {
		t.Fatal(err)
	}
	raw1 := <-b.events
	raw2 := <-b.events
	for i, tc := range []struct {
		raw  []byte
		want string
	}{{raw1, "cell:E2"}, {raw2, "cell:E3"}} {
		ctx := &zero.Ctx{Event: &zero.Event{RawEvent: gjson.ParseBytes(tc.raw)}}
		hit, ok := InteractionOf(ctx)
		if !ok || hit.Data != tc.want {
			t.Fatalf("事件 %d InteractionOf data=%q ok=%v, want %q（raw=%s）", i, hit.Data, ok, tc.want, tc.raw)
		}
	}
	// LastInteraction 此时已被后一次点击覆盖为 E3；InteractionOf 仍应给出各事件自身数据。
	gid := b.IDs().IID("group", "G_INT_RACE")
	if hit, ok := b.LastInteraction(gid); !ok || hit.Data != "cell:E3" {
		t.Fatalf("LastInteraction=%+v ok=%v, want latest cell:E3", hit, ok)
	}
	first := &zero.Ctx{Event: &zero.Event{RawEvent: gjson.ParseBytes(raw1)}}
	if hit, ok := InteractionOf(first); !ok || hit.Data != "cell:E2" {
		t.Fatalf("最新回调覆盖后，先到的 E2 事件被读成 %q", hit.Data)
	}
}
