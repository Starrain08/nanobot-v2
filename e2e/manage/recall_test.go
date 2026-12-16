package manage_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func feedRecallEvent(t *testing.T, h *harness, eventType, evID string, d map[string]interface{}) {
	t.Helper()
	raw, _ := json.Marshal(map[string]interface{}{
		"id": evID, "op": 0, "s": 11, "t": eventType, "d": d,
	})
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed %s: %v", eventType, err)
	}
}

func hasDeleteRequest(h *harness, targetOID string) bool {
	for _, r := range h.fp.Requests() {
		if r.Method == "DELETE" && strings.HasSuffix(r.Path, "/messages/"+targetOID) {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cond()
}

// 上游行为：管理员回复消息 + 正文以「撤回」结尾 → 撤回被引用消息。
func TestRecallQuotedMessage(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	g := h.gid("GRECALL")
	u1, u2 := h.uid("U1"), h.uid("U2")
	now := time.Now().Format(time.RFC3339)

	feedRecallEvent(t, h, "GROUP_MESSAGE_CREATE", "EV_T1", map[string]interface{}{
		"id": "MSG_TARGET", "group_openid": g, "content": "要撤回的消息", "timestamp": now,
		"message_type": 0,
		"author":       map[string]interface{}{"member_openid": u1, "username": "甲", "member_role": "member"},
		"message_scene": map[string]interface{}{
			"source": "default", "ext": []string{"msg_idx=REFIDX_T1"},
		},
	})
	time.Sleep(150 * time.Millisecond)

	feedRecallEvent(t, h, "GROUP_MESSAGE_CREATE", "EV_Q1", map[string]interface{}{
		"id": "MSG_QUOTE", "group_openid": g, "content": "撤回", "timestamp": now,
		"message_type": 103,
		"author":       map[string]interface{}{"member_openid": u2, "username": "管理员", "member_role": "admin"},
		"message_scene": map[string]interface{}{
			"source": "default", "ext": []string{"ref_msg_idx=REFIDX_T1", "msg_idx=REFIDX_Q1"},
		},
		"msg_elements": []map[string]interface{}{
			{"msg_idx": "REFIDX_T1", "message_type": 0, "content": "要撤回的消息",
				"author": map[string]interface{}{"member_openid": u1, "username": "甲"}},
		},
	})
	if !waitFor(t, func() bool { return hasDeleteRequest(h, "MSG_TARGET") }) {
		t.Fatalf("没有对被引用消息发起撤回；requests=%v", pathsOf(h))
	}
}

func pathsOf(h *harness) []string {
	var out []string
	for _, r := range h.fp.Requests() {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

// 普通成员（非管理员）回复撤回 → 被 AdminPermission 拦住，不发起撤回。
func TestRecallRequiresAdmin(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	g := h.gid("GRECALL_M")
	u1, u2 := h.uid("U1"), h.uid("U2")
	now := time.Now().Format(time.RFC3339)
	feedRecallEvent(t, h, "GROUP_MESSAGE_CREATE", "EV_T2", map[string]interface{}{
		"id": "MSG_TARGET2", "group_openid": g, "content": "普通消息", "timestamp": now,
		"message_type": 0,
		"author":       map[string]interface{}{"member_openid": u1, "username": "甲", "member_role": "member"},
		"message_scene": map[string]interface{}{
			"source": "default", "ext": []string{"msg_idx=REFIDX_T2"},
		},
	})
	time.Sleep(150 * time.Millisecond)
	feedRecallEvent(t, h, "GROUP_MESSAGE_CREATE", "EV_Q2", map[string]interface{}{
		"id": "MSG_QUOTE2", "group_openid": g, "content": "撤回", "timestamp": now,
		"message_type": 103,
		"author":       map[string]interface{}{"member_openid": u2, "username": "普通成员", "member_role": "member"},
		"message_scene": map[string]interface{}{
			"source": "default", "ext": []string{"ref_msg_idx=REFIDX_T2"},
		},
		"msg_elements": []map[string]interface{}{
			{"msg_idx": "REFIDX_T2", "content": "普通消息",
				"author": map[string]interface{}{"member_openid": u1, "username": "甲"}},
		},
	})
	time.Sleep(400 * time.Millisecond)
	if hasDeleteRequest(h, "MSG_TARGET2") {
		t.Fatalf("普通成员不应触发撤回; requests=%v", pathsOf(h))
	}
}

// 未开启全量消息（only_mention）时，guard 前置检查拦截并给出提示，不执行撤回。
func TestRecallGuardBlocksWithoutRecvAll(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	g := h.gid("GRECALL_G")
	u2 := h.uid("U2")
	now := time.Now().Format(time.RFC3339)
	feedRecallEvent(t, h, "GROUP_BOT_RECV_SCOPE_CHANGE", "EV_SCOPE1", map[string]interface{}{
		"timestamp": time.Now().Unix(), "group_openid": g, "bot_openid": "BOT",
		"op_member_openid": u2, "recv_msg_setting": "only_mention", "previous_recv_msg_setting": "all",
	})
	time.Sleep(100 * time.Millisecond)
	feedRecallEvent(t, h, "GROUP_AT_MESSAGE_CREATE", "EV_Q3", map[string]interface{}{
		"id": "MSG_QUOTE3", "group_openid": g, "content": "撤回", "timestamp": now,
		"message_type": 103,
		"author":       map[string]interface{}{"member_openid": u2, "username": "管理员", "member_role": "admin"},
		"message_scene": map[string]interface{}{
			"source": "default", "ext": []string{"ref_msg_idx=REFIDX_NONE"},
		},
		"msg_elements": []map[string]interface{}{
			{"msg_idx": "REFIDX_NONE", "content": "某条消息",
				"author": map[string]interface{}{"member_openid": u2, "username": "甲"}},
		},
	})
	// 应收到 guard 提示，而不是执行撤回
	var got string
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		got, _ = body["content"].(string)
	case <-time.After(2 * time.Second):
		t.Fatal("guard 没有给出提示")
	}
	if !strings.Contains(got, "接收所有消息") {
		t.Fatalf("提示内容不对: %q", got)
	}
	if len(pathsOf(h)) > 0 {
		for _, p := range pathsOf(h) {
			if strings.HasPrefix(p, "DELETE ") {
				t.Fatalf("未开启全量消息时不应撤回: %v", pathsOf(h))
			}
		}
	}
}
