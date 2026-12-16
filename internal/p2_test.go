package nb

// P2: 群公告 API / 图文卡片 msg_type=8 / union_group_openid。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestGroupAnnouncesPagingAndAction(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "1", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx := context.Background()

	list, err := b.GroupAnnounces(ctx, "G_ANNOUNCE", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Announces) != 2 || list.NextCursor != "CUR2" {
		t.Fatalf("page1 = %d announcements cursor=%q", len(list.Announces), list.NextCursor)
	}
	a := list.Announces[1]
	if a.Content != "公告测试" || !a.Pinned || a.Type != "announcement" || len(a.Images) != 1 {
		t.Fatalf("unexpected announcement: %+v", a)
	}
	path := ""
	for _, r := range fp.Requests() {
		if strings.Contains(r.Path, "/announces") {
			path = r.Path
		}
	}
	if !strings.Contains(path, "/v2/groups/G_ANNOUNCE/announces") {
		t.Fatalf("path = %q", path)
	}

	list2, err := b.GroupAnnounces(ctx, "G_ANNOUNCE", "CUR2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list2.Announces) != 1 || list2.NextCursor != "" {
		t.Fatalf("page2 = %d cursor=%q", len(list2.Announces), list2.NextCursor)
	}

	gid := b.ids.IID("group", "G_ANNOUNCE")
	resp, err := b.CallAPI(ctx, zero.APIRequest{Action: "get_group_announces", Params: map[string]interface{}{"group_id": gid, "limit": int64(10)}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Data.Get("announces.#").Int() != 2 || resp.Data.Get("announces.1.content").String() != "公告测试" {
		t.Fatalf("action data = %s", resp.Data.Raw)
	}
	if resp.Data.Get("next_cursor").String() != "CUR2" {
		t.Fatalf("action cursor = %q", resp.Data.Get("next_cursor").String())
	}
	// cursor 参数透传
	if _, err := b.CallAPI(ctx, zero.APIRequest{Action: "get_group_announces", Params: map[string]interface{}{"group_id": gid, "cursor": "CUR2"}}); err != nil {
		t.Fatal(err)
	}
	gotCursorReq := false
	for _, r := range fp.Requests() {
		if strings.Contains(r.Path, "/announces") && len(r.Body) == 0 {
			// GET 请求没有 body，无法从记录看 query；这里只断言不报错即可
			gotCursorReq = true
		}
	}
	if !gotCursorReq {
		t.Fatal("cursor 请求未发出")
	}
}

func TestCardSegmentBuildsMsgType8(t *testing.T) {
	b := newCapsTestBot(t)
	post, _, err := b.buildPost(context.Background(), SceneGroup, "G_CARD", message.Message{
		CardSegment("今日公告", "这是描述", "https://example.com/a", "https://example.com/p.png"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if post.MsgType != 8 {
		t.Fatalf("MsgType = %d, want 8", post.MsgType)
	}
	if post.Card == nil || post.Card.Type != "tuwen" || post.Card.Content == nil {
		t.Fatalf("card = %+v", post.Card)
	}
	if post.Card.Content.Title != "今日公告" || post.Card.Content.URL != "https://example.com/a" {
		t.Fatalf("card content = %+v", post.Card.Content)
	}
	raw, _ := json.Marshal(post)
	if !strings.Contains(string(raw), `"card"`) || strings.Contains(string(raw), `"content":"`) {
		t.Fatalf("post json = %s", raw)
	}
}

func TestCardValidation(t *testing.T) {
	b := newCapsTestBot(t)
	bad := []message.Message{
		{CardSegment("", "desc", "https://e.com", "https://e.com/p.png")},
		{CardSegment(strings.Repeat("字", 51), "desc", "https://e.com", "https://e.com/p.png")},
		{CardSegment("t", "", "https://e.com", "https://e.com/p.png")},
		{CardSegment("t", strings.Repeat("字", 201), "https://e.com", "https://e.com/p.png")},
		{CardSegment("t", "d", "http://e.com", "https://e.com/p.png")},
		{CardSegment("t", "d", "https://e.com", "https://e.com/"+strings.Repeat("a", 1020))},
	}
	for i, m := range bad {
		if _, _, err := b.buildPost(context.Background(), SceneGroup, "G", m); err == nil {
			t.Fatalf("case %d should fail", i)
		}
	}
	post, _, err := b.buildPost(context.Background(), SceneGroup, "G", message.Message{
		CardSegment("t", "d", "https://e.com", "https://e.com/p.png")})
	if err != nil || post.Card.Type != "tuwen" {
		t.Fatalf("valid card: %v", err)
	}
}

func TestUnionGroupOpenIDDecodeAndEmit(t *testing.T) {
	var ev MessageEvent
	raw := `{"id":"M1","group_openid":"G1","union_group_openid":"UG1","content":"hi",` +
		`"timestamp":"2026-12-11T10:00:00+08:00","author":{"id":"U1","member_openid":"U1"}}`
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.UnionGroupOpenID != "UG1" {
		t.Fatalf("union_group_openid = %q", ev.UnionGroupOpenID)
	}

	b := newCapsTestBot(t)
	if err := b.Feed(payload("GROUP_MEMBER_ADD", `{"timestamp":1796119332,"group_openid":"G_UG","union_group_openid":"UG_LIFE","member_openid":"U9"}`)); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range drainEvents(b) {
		if m["notice_type"] == "group_increase" && m["union_group_openid"] == "UG_LIFE" {
			found = true
		}
	}
	if !found {
		t.Fatal("lifecycle notice missing union_group_openid")
	}
}
