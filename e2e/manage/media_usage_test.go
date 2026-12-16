package manage_test

// /素材用量 必须主动向平台校准，而不是永远显示"尚未校准"。

import (
	"strings"
	"testing"
)

func TestMediaUsageQueriesPlatform(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	// fakeplatform 的素材库是空的，但"已用 0 / 100"是真实查询结果，
	// 不能再出现"尚未校准"。
	got := h.say("G_MEDIA", "U_MEDIA", "admin", "/素材用量")
	if strings.Contains(got, "尚未校准") {
		t.Fatalf("仍显示未校准: %q", got)
	}
	if !strings.Contains(got, "0 / 100") {
		t.Fatalf("没有显示真实用量: %q", got)
	}
}
