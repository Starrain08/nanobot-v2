package nb

import (
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"
)

// TestMarkdownReplyToUsesNewAtFormat 守住 markdown @ 的标签格式。
//
// 文本消息里的 <@openid> 会被客户端原样显示（官方标注即将弃用、渲染不稳定），
// 群聊里要真正 @ 人只能走 markdown 的 <qqbot-at-user id="..." />。
func TestMarkdownReplyToUsesNewAtFormat(t *testing.T) {
	b, err := New(Config{
		AppID: "1", Secret: "s", BaseURL: "http://127.0.0.1:1",
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	uid := b.IDs().IID("member", "U_TEST_OPENID")
	ctx := &zero.Ctx{Event: &zero.Event{SelfID: b.SelfID(), UserID: uid, IsToMe: true}}

	seg := MarkdownReplyTo(ctx, uid, "hello")
	if seg.Type != "markdown" {
		t.Fatalf("segment type = %q, want markdown", seg.Type)
	}
	want := `<qqbot-at-user id="U_TEST_OPENID" />` + "\nhello"
	if got := seg.Data["content"]; got != want {
		t.Fatalf("markdown content = %q, want %q", got, want)
	}
}
