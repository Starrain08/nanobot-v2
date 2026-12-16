package nb

// 群成员头像：事件字段 + AppID/openid 拼接两条路径。
//
// 交叉验证依据：
//   - botpy（官方 SDK）message.py 的 _User 解析了 data["avatar"]
//   - Satori 的 User 接口把 avatar 作为必填字段
//   - 第三方文档（11/14 更新）给出 thirdqq.qlogo.cn/qqapp/{appid}/{openid}/{size}
//   - 官方 wiki 的事件字段表里漏了这个字段（已实测 URL 可访问）

import (
	"context"
	"strconv"
	"strings"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestAvatarFromEvent(t *testing.T) {
	b, _ := newTestBot(t)
	const oid = "U_AVATAR"
	const url = "https://thirdqq.qlogo.cn/bqqthird?key=abc&kti=xyz&s=640"

	raw := []byte(`{"id":"EVT_AV1","op":0,"s":1,"t":"GROUP_AT_MESSAGE_CREATE","d":{
		"id":"MSG_AV1","content":"hi","group_openid":"G_AV",
		"timestamp":"2026-11-16T18:00:00+08:00",
		"author":{"id":"` + oid + `","member_openid":"` + oid + `","username":"头像君",
		"member_role":"member","avatar":"` + url + `"}}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	events := drainEvents(b)
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	sender, _ := events[0]["sender"].(map[string]interface{})
	if sender == nil {
		t.Fatal("sender missing")
	}
	if got, _ := sender["avatar"].(string); got != url {
		t.Fatalf("sender.avatar = %q, want the event url", got)
	}

	uid := int64(b.IDs().IID("member", oid))
	if got := b.AvatarOf(uid); got != url {
		t.Fatalf("AvatarOf = %q, want the event url", got)
	}
}

// TestAvatarFallsBackToAppIDURL: 事件里没带 avatar 时按 AppID+openid 拼。
func TestAvatarFallsBackToAppIDURL(t *testing.T) {
	b, _ := newTestBot(t)
	uid := int64(b.IDs().IID("member", "U_NOAV"))
	got := b.AvatarOf(uid)
	if !strings.HasPrefix(got, "https://thirdqq.qlogo.cn/qqapp/7000/U_NOAV/"+strconv.Itoa(avatarSize)) {
		t.Fatalf("AvatarOf = %q", got)
	}

	// OneBot 风格的动作也能取到
	resp, err := b.CallAPI(context.Background(), zero.APIRequest{
		Action: "get_user_avatar",
		Params: zero.Params{"user_id": uid},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Data.Get("url").String() != got {
		t.Fatalf("get_user_avatar = %q, want %q", resp.Data.Get("url").String(), got)
	}
}

// TestAvatarURLFormat 锁定官方约定的地址格式。
func TestAvatarURLFormat(t *testing.T) {
	got := AvatarURL("102345678", "A0107612525E36DE67D7ABC31E462132", 640)
	want := "https://thirdqq.qlogo.cn/qqapp/102345678/A0107612525E36DE67D7ABC31E462132/640"
	if got != want {
		t.Fatalf("AvatarURL = %q, want %q", got, want)
	}
	if AvatarURL("", "x", 100) != "" || AvatarURL("1", "", 100) != "" {
		t.Fatal("empty inputs must yield an empty url")
	}
}

// TestMentionAvatarIsCached: 被 @ 的人也带 avatar，插件用 @ 段的 uid 就能查。
func TestMentionAvatarIsCached(t *testing.T) {
	b, _ := newTestBot(t)
	const mentioned = "U_MENTIONED"
	const murl = "https://thirdqq.qlogo.cn/bqqthird?key=mention&s=640"

	raw := []byte(`{"id":"EVT_MN1","op":0,"s":1,"t":"GROUP_AT_MESSAGE_CREATE","d":{
		"id":"MSG_MN1","content":"<@` + mentioned + `> hi","group_openid":"G_MN",
		"timestamp":"2026-11-16T18:00:00+08:00",
		"author":{"id":"U_SENDER","member_openid":"U_SENDER","username":"发送者","member_role":"member"},
		"mentions":[{"id":"` + mentioned + `","member_openid":"` + mentioned + `","username":"被艾特的人","avatar":"` + murl + `"}]}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)

	uid := int64(b.IDs().IID("member", mentioned))
	if got := b.AvatarOf(uid); got != murl {
		t.Fatalf("mention avatar = %q, want %q", got, murl)
	}
}

// TestGroupMembersCarryAvatar: 成员列表接口的返回补齐头像。
func TestGroupMembersCarryAvatar(t *testing.T) {
	b, _ := newTestBot(t)
	list, err := b.GroupMembers(context.Background(), "G_ML")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		t.Fatal("empty member list")
	}
	for _, m := range list {
		want := "https://thirdqq.qlogo.cn/qqapp/7000/" + m.MemberOpenID + "/" + strconv.Itoa(avatarSize)
		if m.Avatar != want {
			t.Fatalf("member %s avatar = %q, want %q", m.MemberOpenID, m.Avatar, want)
		}
	}
}

// TestMarkdownReplyAtOnlyWhenMentioned: 只有用户 @ 了机器人才在 markdown 里补 @ 标签。
func TestMarkdownReplyAtOnlyWhenMentioned(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7302", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	uid := b.IDs().IID("member", "U_TARGET")

	at := &zero.Ctx{Event: &zero.Event{SelfID: b.SelfID(), IsToMe: true}, State: make(map[string]interface{})}
	plain := &zero.Ctx{Event: &zero.Event{SelfID: b.SelfID(), IsToMe: false}, State: make(map[string]interface{})}

	seg := MarkdownReply(at, uid, "正文")
	if !strings.Contains(seg.Data["content"], "<qqbot-at-user id=") {
		t.Fatalf("@ 触发时应当补 at 标签: %q", seg.Data["content"])
	}
	seg = MarkdownReply(plain, uid, "正文")
	if strings.Contains(seg.Data["content"], "qqbot-at-user") {
		t.Fatalf("全量消息模式不该补 at 标签: %q", seg.Data["content"])
	}
	if MarkdownReply(nil, uid, "正文").Type != "markdown" {
		t.Fatal("nil ctx should still produce a markdown segment")
	}
}

// 成员昵称回退：缓存命中直接返回；没缓存且平台查询失败时返回空（不 panic）。
func TestMemberNicknameFallback(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	gid := b.IDs().IID("group", "G1")
	uid := b.IDs().IID("member", "U1")
	b.rememberPerson(gid, uid, "小明", "", "member", "")

	if got := b.MemberNickname(context.Background(), gid, uid); got != "小明" {
		t.Fatalf("缓存昵称 = %q, want 小明", got)
	}
	// 没缓存 + 平台没有该接口 → 空串，不能 panic
	unknown := b.IDs().IID("member", "U_UNKNOWN")
	if got := b.MemberNickname(context.Background(), gid, unknown); got != "" {
		t.Fatalf("未知成员应返回空，得到 %q", got)
	}
	if got := b.MemberNickname(context.Background(), gid, 0); got != "" {
		t.Fatalf("uid=0 应返回空，得到 %q", got)
	}
}

// 入群申请事件自带昵称：缓存后，没发过言的人退群也有名字。
func TestJoinRequestCachesNickname(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	raw := []byte(`{"id":"EVT_JR","op":0,"s":1,"t":"GROUP_JOIN_REQUEST","d":{` +
		`"group_openid":"G_JR","member_openid":"U_SILENT","username":"沉默的人",` +
		`"join_request_id":"J9","apply_at":"2026-12-02T10:00:00+08:00","apply_source":"self_apply"}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed join request: %v", err)
	}

	gid := b.IDs().IID("group", "G_JR")
	uid := b.IDs().IID("member", "U_SILENT")
	if got := b.MemberNickname(context.Background(), gid, uid); got != "沉默的人" {
		t.Fatalf("入群申请里的昵称没存下来: %q", got)
	}
}

// 成员接口无权限时，退一步从入群申请列表里找昵称。
func TestMemberNicknameFromJoinRequestList(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	gid := b.IDs().IID("group", "G_LIST")
	uid := b.IDs().IID("member", "U9") // fake 平台入群申请列表里的成员
	if got := b.MemberNickname(context.Background(), gid, uid); got != "丙" {
		t.Fatalf("没有走申请列表兜底: %q", got)
	}
}

// 群内昵称（member_nickname）：群里说话的人要优先用群名片。
func TestMemberNicknamePrefersGroupCard(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	raw := []byte(`{"id":"EVT_NK","op":0,"s":1,"t":"GROUP_AT_MESSAGE_CREATE","d":{` +
		`"id":"MSG_NK","group_openid":"G_NK","timestamp":"2026-12-02T10:00:00+08:00",` +
		`"content":"你好",` +
		`"author":{"id":"U_NK","member_openid":"U_NK","username":"QQ昵称","member_nickname":"群名片","member_role":"member"},` +
		`"mentions":[{"id":"U_MENTION","member_openid":"U_MENTION","username":"路人","member_nickname":"被@的群名片"}]}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}

	gid := b.IDs().IID("group", "G_NK")
	author := b.IDs().IID("member", "U_NK")
	if got := b.MemberNickname(context.Background(), gid, author); got != "群名片" {
		t.Fatalf("应优先群名片，得到 %q", got)
	}
	// 从没发过言、但被别人 @ 过的人：mentions 里的昵称也要缓存
	mentioned := b.IDs().IID("member", "U_MENTION")
	if got := b.MemberNickname(context.Background(), gid, mentioned); got != "被@的群名片" {
		t.Fatalf("被 @ 的人昵称没缓存: %q", got)
	}
}

// 好友信息接口兜底：不认识的人也能从 /v2/users/{openid}/info 拿到昵称。
func TestMemberNicknameFromUserInfo(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	gid := b.IDs().IID("group", "G_FRIEND")
	uid := b.IDs().IID("member", "U_FRIEND")
	b.rememberUserOpenID(uid, "U_FRIEND") // 单聊 openid（机器人好友）

	if got := b.MemberNickname(context.Background(), gid, uid); got != "好友U_FRIEND" {
		t.Fatalf("好友信息兜底没生效: %q", got)
	}
}
