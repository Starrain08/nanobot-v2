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

// 普通群员：能看插件列表/服务列表/我的ID，但点"本群响应"要被挡回去。
func TestMenuPublicButtons(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	// 先让基座缓存该成员的角色（member）
	h.sayC2C("U_MEMBER", "/我的ID")
	h.drain()

	body := h.clickMenu(t, "G_MNU", "U_MEMBER", "list")
	text := bodyText(body)
	if !strings.Contains(text, "插件") {
		t.Fatalf("普通群员点插件列表失败: %q", text)
	}

	body = h.clickMenu(t, "G_MNU", "U_MEMBER", "services")
	if text := bodyText(body); text == "" {
		t.Fatalf("普通群员点服务列表没有回复")
	}

	body = h.clickMenu(t, "G_MNU", "U_MEMBER", "on")
	if text := bodyText(body); !strings.Contains(text, "仅本群管理员可用") {
		t.Fatalf("普通群员不该能改响应状态: %q", text)
	}
}

// 普通群员的 /管理菜单 只给只读按钮。
func TestMenuPublicKeyboard(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.n++
	ev := fmt.Sprintf(`{"id":"EVT_MENU2","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{`+
		`"id":"MSG_MENU2","group_openid":%q,"timestamp":"2026-12-06T09:00:00+08:00",`+
		`"content":"/管理菜单","message_type":0,`+
		`"author":{"id":%q,"member_openid":%q,"username":"群员","member_role":"member"}}}`, h.gid("G_MENU2"), h.uid("U_M2"), h.uid("U_M2"))
	if err := h.bot.Feed([]byte(ev)); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		raw := string(r.Body)
		if !strings.Contains(raw, "插件列表") {
			t.Fatalf("普通群员的菜单里没有插件列表: %s", raw)
		}
		if strings.Contains(raw, "本群响应") {
			t.Fatalf("普通群员的菜单里不该出现管理按钮: %s", raw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("普通群员发 /管理菜单 没有回复")
	}
}

// 面向普通群员的独立入口：/插件菜单 只给只读按钮；/管理菜单 也回落到它。
func TestPublicMenuCommand(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for _, cmd := range []string{"/插件菜单", "/功能菜单"} {
		h.n++
		ev := fmt.Sprintf(`{"id":"EVT_PM%d","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{`+
			`"id":"MSG_PM%d","group_openid":%q,"timestamp":"2026-12-06T14:00:00+08:00",`+
			`"content":%q,"message_type":0,`+
			`"author":{"id":%q,"member_openid":%q,"username":"群员","member_role":"member"}}}`, h.n, h.n, h.gid("G_PM"), cmd, h.uid("U_PM"), h.uid("U_PM"))
		if err := h.bot.Feed([]byte(ev)); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-h.fp.Sent:
			raw := string(r.Body)
			if !strings.Contains(raw, "插件列表") || !strings.Contains(raw, "keyboard") {
				t.Fatalf("%s 没有给出只读按钮菜单: %s", cmd, raw)
			}
			if strings.Contains(raw, "本群响应") || strings.Contains(raw, "事件诊断") {
				t.Fatalf("%s 泄漏了管理按钮: %s", cmd, raw)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s 没有回复", cmd)
		}
	}
}

// 普通群员发 /管理菜单 也要拿到只读菜单（不能"没反应"）。
func TestMemberManageMenuFallsBackToPublic(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	h.n++
	ev := fmt.Sprintf(`{"id":"EVT_MM","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{`+
		`"id":"MSG_MM","group_openid":%q,"timestamp":"2026-12-06T14:01:00+08:00",`+
		`"content":"/管理菜单","message_type":0,`+
		`"author":{"id":%q,"member_openid":%q,"username":"群员","member_role":"member"}}}`, h.gid("G_MM"), h.uid("U_MM"), h.uid("U_MM"))
	if err := h.bot.Feed([]byte(ev)); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		raw := string(r.Body)
		if !strings.Contains(raw, "插件列表") {
			t.Fatalf("普通群员的 /管理菜单 没有回只读菜单: %s", raw)
		}
		if strings.Contains(raw, "本群响应") {
			t.Fatalf("普通群员的 /管理菜单 泄漏了管理按钮: %s", raw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("普通群员发 /管理菜单 没有回复")
	}
}
