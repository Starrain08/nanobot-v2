package feedback

import (
	"strings"
	"testing"
)

func TestButtonPermissionFailsClosed(t *testing.T) {
	p := buttonPermission("U1")
	if p.Type != 0 || len(p.SpecifyUserIDs) != 1 || p.SpecifyUserIDs[0] != "U1" {
		t.Fatalf("owner permission = %+v", p)
	}
	for _, empty := range []string{"", "   "} {
		p = buttonPermission(empty)
		if p.Type != 1 {
			t.Fatalf("empty owner must fail closed (type=1), got %+v", p)
		}
	}
	if p := adminButtonPermission(nil); p.Type != 2 {
		t.Fatalf("nil bot fallback should keep type=2 server-guarded, got %+v", p)
	}
}

func TestFeedbackSummaryAndMasking(t *testing.T) {
	long := "第一行问题描述：签到图片加载失败\n第二行详细日志：重启无效、换网络无效、清缓存无效，这是不应该完整展示的正文尾段 TAIL_MARKER"
	got := feedbackSummary(long, 24)
	if strings.Contains(got, "TAIL_MARKER") || strings.Contains(got, "重启无效") || strings.Contains(got, "\n") {
		t.Fatalf("summary leaked full content or newline: %q", got)
	}
	if !strings.HasPrefix(got, "第一行问题描述：签到图片加载失败") || !strings.HasSuffix(got, "…") {
		t.Fatalf("summary = %q", got)
	}
	if n := len([]rune(strings.TrimSuffix(got, "…"))); n != 24 {
		t.Fatalf("summary runes = %d, want 24 (%q)", n, got)
	}
	if short := feedbackSummary("短问题", 24); short != "短问题" {
		t.Fatalf("short summary = %q", short)
	}
	if masked := maskOpenID("1475261539C093440A19C7D39181E5DB"); masked != "1475…E5DB" {
		t.Fatalf("maskOpenID = %q", masked)
	}
	if maskOpenID("") != "—" || maskOpenID("abc") != "****" {
		t.Fatalf("short mask unexpected: %q %q", maskOpenID(""), maskOpenID("abc"))
	}
}
