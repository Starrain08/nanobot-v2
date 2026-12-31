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

// clickMenu 模拟「菜单触发者本人」点击按钮（button_data = manage:<action>:<ownerUID>）。
func (h *harness) clickMenu(t *testing.T, group, member, action string) map[string]interface{} {
	t.Helper()
	return h.clickMenuAs(t, group, member, member, action)
}

// clickMenuAs 模拟 owner 触发的菜单被 clicker 点击。
func (h *harness) clickMenuAs(t *testing.T, group, owner, clicker, action string) map[string]interface{} {
	t.Helper()
	ownerUID := h.bot.IDs().IID("member", h.uid(owner))
	data := fmt.Sprintf("manage:%s:%d", action, ownerUID)
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_MNU%d", h.n), "op": 0, "s": h.n, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  fmt.Sprintf("INT_MNU%d", h.n),
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        h.gid(group),
			"group_member_openid": h.uid(clicker),
			"timestamp":           "2026-12-04T23:50:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": data, "button_id": data,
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
		if !strings.Contains(string(r.Body), `"type":0`) || !strings.Contains(string(r.Body), `"specify_user_ids"`) {
			t.Fatalf("管理菜单按钮应限制为指令触发者本人可点: %s", string(r.Body))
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

// 普通群员：功能/插件菜单上的只读按钮可点；管理类按钮（本群响应/测试模式）不可点。
func TestMenuPublicButtons(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	// 先让基座缓存该成员的角色（member）
	h.sayC2C("U_MEMBER", "/我的ID")
	h.drain()

	body := h.clickMenu(t, "G_MNU", "U_MEMBER", "list")
	if text := bodyText(body); !strings.Contains(text, "插件") || !strings.Contains(text, "> 1. ") || !strings.Contains(text, "## 插件列表") || strings.Contains(text, "```") {
		t.Fatalf("普通群员应能点只读按钮 插件列表（markdown 块引用列表）: %q body=%#v", text, body)
	}
	body = h.clickMenu(t, "G_MNU", "U_MEMBER", "services")
	if bodyText(body) == "" {
		t.Fatal("普通群员应能点只读按钮 服务列表")
	}
	body = h.clickMenu(t, "G_MNU", "U_MEMBER", "myid")
	if text := bodyText(body); !strings.Contains(text, "openid") && !strings.Contains(text, "数字") {
		t.Fatalf("普通群员应能点只读按钮 我的ID: %q", text)
	}
	for _, action := range []string{"on", "off", "testmode"} {
		body := h.clickMenu(t, "G_MNU", "U_MEMBER", action)
		text := bodyText(body)
		if !strings.Contains(text, "仅本群管理员可用") {
			t.Fatalf("普通群员不该能触发管理按钮 %s: %q", action, text)
		}
	}
	// 普通成员 A 触发功能菜单生成的按钮，普通成员 B（甚至管理员）也不能代点。
	body = h.clickMenuAs(t, "G_MNU", "U_MEMBER", "U_OTHER", "list")
	if text := bodyText(body); !strings.Contains(text, "仅菜单指令触发者本人可点击") {
		t.Fatalf("非触发者 B 不应能点 A 菜单的按钮: %q", text)
	}
	body = h.clickMenuAs(t, "G_MNU", "U_MEMBER", "U_ADM", "list")
	if text := bodyText(body); !strings.Contains(text, "仅菜单指令触发者本人可点击") {
		t.Fatalf("管理员也不应能代点普通成员菜单的按钮: %q", text)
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

// /插件菜单、/功能菜单 所有群员可用，但只返回只读按钮；不暴露管理按钮。
func TestPublicMenuCommand(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for _, cmd := range []string{"/插件菜单", "/功能菜单"} {
		body := h.sayBody("G_PM", "U_PM", "member", cmd)
		raw, _ := json.Marshal(body)
		if !strings.Contains(string(raw), "插件列表") || !strings.Contains(string(raw), "keyboard") {
			t.Fatalf("普通群员 %s 没有给出只读按钮菜单: %s", cmd, raw)
		}
		if strings.Contains(string(raw), "本群响应") || strings.Contains(string(raw), "测试模式") {
			t.Fatalf("普通群员 %s 的只读菜单泄漏了管理按钮: %s", cmd, raw)
		}
		if !strings.Contains(string(raw), `"type":0`) || !strings.Contains(string(raw), `"specify_user_ids"`) {
			t.Fatalf("普通群员的只读菜单按钮应限制为触发者本人可点: %s", raw)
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
