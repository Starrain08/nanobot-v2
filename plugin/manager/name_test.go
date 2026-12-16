package manager

// {nickname} 在"成员从没发过言"的情况下也不能是空串。

import (
	"strings"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"
)

func fakeCtx(uid int64, nick string) *zero.Ctx {
	ev := &zero.Event{SelfID: 999999999, GroupID: 1, UserID: uid}
	if nick != "" {
		ev.Sender = &zero.User{ID: uid, NickName: nick}
	}
	return &zero.Ctx{Event: ev, State: map[string]interface{}{}}
}

func TestDisplayNameNeverEmpty(t *testing.T) {
	// 没有机器人实例、没有 Sender：兜底
	if got := displayName(fakeCtx(42, ""), 42); got != "该成员" {
		t.Fatalf("兜底名 = %q, want 该成员", got)
	}
	// 有 Sender 昵称（自己）：用它
	if got := displayName(fakeCtx(42, "小明"), 42); got != "小明" {
		t.Fatalf("Sender 昵称 = %q", got)
	}
	// 别人的 id 且没有缓存：仍要兜底，不能空
	if got := displayName(fakeCtx(42, "小明"), 77); got != "该成员" {
		t.Fatalf("他人无缓存 = %q, want 该成员", got)
	}
}

func TestWelcomeMarkdownNicknameFilled(t *testing.T) {
	out := welcomeMarkdown(fakeCtx(42, ""), "{nickname} 离开了我们")
	if strings.Contains(out, "{nickname}") {
		t.Fatalf("占位符未替换: %q", out)
	}
	if !strings.HasPrefix(out, "该成员") {
		t.Fatalf("昵称为空: %q", out)
	}
}
