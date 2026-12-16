package nb

// 2026-12-11 新增的 4 个群事件 / bot_state.admin_permissions / 撤回错误码回归。

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func newCapsTestBot(t *testing.T) *Bot {
	t.Helper()
	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	b, err := New(Config{
		AppID: "1", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(),
		Transport: "none", Intents: IntentGroupAndC2C,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func TestGroupBotProactiveChangeEvent(t *testing.T) {
	b := newCapsTestBot(t)
	raw := []byte(`{"id":"EV_P1","op":0,"s":1,"t":"GROUP_BOT_PROACTIVE_MSG_CHANGE","d":{` +
		`"timestamp":1796119332,"group_openid":"G_CAPS1","bot_openid":"BOT","op_member_openid":"OP",` +
		`"allow_proactive_msg":true,"previous_allow_proactive_msg":false}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	if !b.caps.Proactive(SceneGroup, "G_CAPS1") {
		t.Fatal("allow_proactive_msg=true 未写入缓存")
	}
}

func TestGroupBotRecvScopeChangeEvent(t *testing.T) {
	b := newCapsTestBot(t)
	feed := func(id, setting string) {
		raw := []byte(`{"id":"` + id + `","op":0,"s":1,"t":"GROUP_BOT_RECV_SCOPE_CHANGE","d":{` +
			`"timestamp":1796119332,"group_openid":"G_CAPS2","bot_openid":"BOT","op_member_openid":"OP",` +
			`"recv_msg_setting":"` + setting + `","previous_recv_msg_setting":"all"}}`)
		if err := b.Feed(raw); err != nil {
			t.Fatal(err)
		}
	}
	feed("EV_R1", "only_mention")
	if s, known := b.caps.RecvScope(SceneGroup, "G_CAPS2"); !known || s != "only_mention" {
		t.Fatalf("scope = %q,%v, want only_mention,true", s, known)
	}
	if all, known := b.caps.RecvAllState(SceneGroup, "G_CAPS2"); !known || all {
		t.Fatalf("RecvAllState = %v,%v, want false,true", all, known)
	}
	feed("EV_R2", "all")
	if all, known := b.caps.RecvAllState(SceneGroup, "G_CAPS2"); !known || !all {
		t.Fatalf("RecvAllState after all = %v,%v", all, known)
	}
}

func TestGroupMemberRoleChangeEvent(t *testing.T) {
	b := newCapsTestBot(t)
	raw := []byte(`{"id":"EV_M1","op":0,"s":1,"t":"GROUP_MEMBER_ROLE_CHANGE","d":{` +
		`"timestamp":1796119332,"group_openid":"G_CAPS3","member_openid":"BOT","op_member_openid":"OP",` +
		`"member_role":"admin","previous_member_role":"member","admin_permissions":[` +
		`{"permission":"remove_member","group_authorized":true},` +
		`{"permission":"recall_others_message","group_authorized":true},` +
		`{"permission":"at_all_members","group_authorized":false}]}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	if !b.caps.BotAdmin(SceneGroup, "G_CAPS3") {
		t.Fatal("admin 角色未更新 BotAdmin")
	}
	for perm, want := range map[string]bool{"remove_member": true, "recall_others_message": true, "at_all_members": false} {
		got, known := b.caps.AdminPermission(SceneGroup, "G_CAPS3", perm)
		if !known || got != want {
			t.Fatalf("%s = %v,%v, want %v,true", perm, got, known, want)
		}
	}
}

func TestGroupBotPermissionChangeEvent(t *testing.T) {
	b := newCapsTestBot(t)
	raw := []byte(`{"id":"EV_PM1","op":0,"s":1,"t":"GROUP_BOT_PERMISSION_CHANGE","d":{` +
		`"timestamp":1796119332,"group_openid":"G_CAPS4","bot_openid":"BOT","op_member_openid":"OP",` +
		`"changes":[{"permission":"recall_others_message","enabled":true}]}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	if got, known := b.caps.AdminPermission(SceneGroup, "G_CAPS4", "recall_others_message"); !known || !got {
		t.Fatalf("permission = %v,%v, want true,true", got, known)
	}
}

func TestBotStateAdminPermissionsDecodeAndApply(t *testing.T) {
	body := `{"member_openid":"M","joined_at":"2025-06-15T14:30:00+08:00",` +
		`"allow_proactive_msg":false,"recv_msg_setting":"only_mention","member_role":"admin",` +
		`"admin_permissions":[{"permission":"remove_member","group_authorized":true},` +
		`{"permission":"recall_others_message","group_authorized":true},` +
		`{"permission":"at_all_members","group_authorized":false}]}`
	var st GroupBotState
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.AdminPermissions) != 3 {
		t.Fatalf("admin_permissions = %d, want 3", len(st.AdminPermissions))
	}
	b := newCapsTestBot(t)
	b.applyBotState("G_CAPS5", &st)
	if s, known := b.caps.RecvScope(SceneGroup, "G_CAPS5"); !known || s != "only_mention" {
		t.Fatalf("scope = %q,%v", s, known)
	}
	if got, known := b.caps.AdminPermission(SceneGroup, "G_CAPS5", "at_all_members"); !known || got {
		t.Fatalf("at_all_members = %v,%v", got, known)
	}
}

func TestGroupInfoOwnerFieldsDecode(t *testing.T) {
	body := `{"group_openid":"G","group_name":"测试群","group_member_num":256,` +
		`"union_group_openid":"UG","owner_openid":"OWNER","owner_union_openid":"UOWNER"}`
	var gi GroupInfo
	if err := json.Unmarshal([]byte(body), &gi); err != nil {
		t.Fatal(err)
	}
	if gi.OwnerOpenID != "OWNER" || gi.OwnerUnionOpenID != "UOWNER" || gi.UnionGroupOpenID != "UG" {
		t.Fatalf("owner fields not decoded: %+v", gi)
	}
}

func TestRecallErrText(t *testing.T) {
	cases := map[int]string{
		40064004: "已超出消息撤回时限（发送超过 2 分钟）",
		40064009: "消息已被其他成员撤回",
		40064010: "消息已被本机器人撤回，无法重复操作",
	}
	for code, want := range cases {
		if got := recallErrText(&EmbeddedError{ErrCode: code, Message: "x"}); got != want {
			t.Fatalf("code %d => %q, want %q", code, got, want)
		}
	}
	if got := recallErrText(&EmbeddedError{ErrCode: 50065001}); got == "" {
		t.Fatal("50065001 should map")
	}
}

func TestRecvScopeProbeFallback(t *testing.T) {
	b := newCapsTestBot(t)
	// 未映射的群：OID 查不到 → 直接返回未知，不误报。
	if s, known := b.RecvScope(context.Background(), 999999999); known || s != "" {
		t.Fatalf("unmapped group should be unknown, got %q,%v", s, known)
	}
}
