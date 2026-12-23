package manage_test

// /管理菜单 现在是 markdown + 内联按钮；点按钮走 INTERACTION_CREATE 回调，
// 用 event_id 被动回复内容。

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// clickMenu 模拟一次按钮回调（button_data = manage:<action>），返回平台收到的原始 body。
func (h *harness) clickMenu(t *testing.T, group, member, action string) map[string]interface{} {
	t.Helper()
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_MNU%d", h.n), "op": 0, "s": h.n, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  fmt.Sprintf("INT_MNU%d", h.n),
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        h.gid(group),
			"group_member_openid": h.uid(member),
			"timestamp":           "2026-12-04T23:50:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": "manage:" + action, "button_id": "manage:" + action,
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
	// 自动 ack 与插件回复都会发请求，取第一条带内容的
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case r := <-h.fp.Sent:
			var body map[string]interface{}
			_ = json.Unmarshal(r.Body, &body)
			if body["content"] != nil || body["markdown"] != nil {
				return body
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

func bodyText(body map[string]interface{}) string {
	if body == nil {
		return ""
	}
	if c, _ := body["content"].(string); c != "" {
		return c
	}
	if m, ok := body["markdown"].(map[string]interface{}); ok {
		c, _ := m["content"].(string)
		return c
	}
	return ""
}

func TestMenuIsButtons(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	h.n++
	ev := fmt.Sprintf(`{"id":"EVT_MENU","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{`+
		`"id":"MSG_MENU","group_openid":%q,"timestamp":"2026-12-04T23:49:00+08:00",`+
		`"content":"/管理菜单","message_type":0,`+
		`"author":{"id":%q,"member_openid":%q,"username":"管理员","member_role":"admin"}}}`, h.gid("G_MENU"), h.uid("U_ADM"), h.uid("U_ADM"))
	if err := h.bot.Feed([]byte(ev)); err != nil {
		t.Fatalf("feed: %v", err)
	}
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		if body["keyboard"] == nil {
			t.Fatalf("管理菜单没有带内联键盘: %s", string(r.Body))
		}
		md, _ := body["markdown"].(map[string]interface{})
		if md == nil || !strings.Contains(fmt.Sprint(md["content"]), "插件管理") {
			t.Fatalf("markdown 正文不对: %s", string(r.Body))
		}
		if !strings.Contains(string(r.Body), `"permission":{"type":1}`) {
			t.Fatalf("管理菜单按钮应限制为仅管理员可点: %s", string(r.Body))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("管理菜单没有回复")
	}
}

func TestMenuButtonReturnsContent(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	// 管理员先说句话，基座会缓存他的群角色（按钮权限要用）
	h.say("G_MNU", "U_ADM", "admin", "/我的ID")

	body := h.clickMenu(t, "G_MNU", "U_ADM", "list")
	// 关键回归：event_id 必须是网关 payload 最外层的 id（EVT_…），
	// 而不是 payload.d.id（INT_… = interaction_id，填进去平台回 40034025）。
	if id, _ := body["event_id"].(string); !strings.HasPrefix(id, "EVT_MNU") {
		t.Fatalf("event_id = %q，应使用外层事件 id（EVT_MNU…）", id)
	}
	text := bodyText(body)
	if text == "" {
		t.Fatal("点按钮没有任何回复")
	}
	if !strings.Contains(text, "插件") {
		t.Fatalf("按钮回复内容不对: %s", text)
	}
	// 必须是事件被动回复（带 event_id），而不是主动消息
	if id, ok := body["event_id"].(string); ok && id == "" {
		t.Fatal("event_id 为空")
	}
}

// drain 丢掉通道里残留的回复（前一条命令的响应），避免误判。
func (h *harness) drain() {
	for {
		select {
		case <-h.fp.Sent:
		case <-time.After(50 * time.Millisecond):
			return
		}
	}
}

// 普通群员：管理菜单上的所有按钮（包括只读按钮）都不可用，回调也必须被挡住。
func TestMenuPublicButtons(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	// 先让基座缓存该成员的角色（member）
	h.sayC2C("U_MEMBER", "/我的ID")
	h.drain()

	for _, action := range []string{"list", "services", "myid", "on", "testmode"} {
		body := h.clickMenu(t, "G_MNU", "U_MEMBER", action)
		text := bodyText(body)
		if !strings.Contains(text, "仅本群管理员可用") {
			t.Fatalf("普通群员不该能触发管理菜单按钮 %s: %q", action, text)
		}
	}
}

// 普通群员发 /管理菜单 不应触发按钮菜单（菜单指令仅管理人员可用）。
func TestMenuPublicKeyboard(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	if body := h.sayBody("G_MENU2", "U_M2", "member", "/管理菜单"); body != nil {
		t.Fatalf("普通群员不应触发 /管理菜单: %v", body)
	}
}

// /插件菜单、/功能菜单 也仅管理员可用；管理员仍拿到完整管理菜单。
func TestPublicMenuCommand(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for _, cmd := range []string{"/插件菜单", "/功能菜单"} {
		if body := h.sayBody("G_PM", "U_PM", "member", cmd); body != nil {
			t.Fatalf("普通群员不应触发 %s: %v", cmd, body)
		}
		body := h.sayBody("G_PM_ADM", "U_PM_ADM", "admin", cmd)
		raw, _ := json.Marshal(body)
		if !strings.Contains(string(raw), "插件列表") || !strings.Contains(string(raw), "keyboard") {
			t.Fatalf("管理员 %s 没有给出管理菜单: %s", cmd, raw)
		}
		if !strings.Contains(string(raw), "本群响应") {
			t.Fatalf("管理员 %s 的菜单缺少管理按钮: %s", cmd, raw)
		}
	}
}

// 普通群员发 /管理菜单 不再回落只读菜单，也不能触发任何按钮。
func TestMemberManageMenuFallsBackToPublic(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	if body := h.sayBody("G_MM", "U_MM", "member", "/管理菜单"); body != nil {
		t.Fatalf("普通群员不应触发 /管理菜单: %v", body)
	}
}
