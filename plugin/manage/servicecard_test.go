package manage

// Unit tests for the upstream asset loading chain.

import (
	"strings"
	"testing"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
)

func TestFindAssetWalksUp(t *testing.T) {
	if _, ok := findAsset(relLogo); !ok {
		t.Fatalf("logo not found from cwd (tried data, ../data, ../../data): %s", relLogo)
	}
	if _, ok := findAsset(relGlow); !ok {
		t.Fatalf("font not found: %s", relGlow)
	}
}

func TestRenderTextList(t *testing.T) {
	rows := []string{" 1. choose — 选择", " 2. chrev — 翻转"}
	got := renderTextList(rows, 2)
	if !strings.Contains(got, "服务列表（2）") || !strings.Contains(got, "choose") {
		t.Fatalf("bad text list: %q", got)
	}
	// Overflow is truncated with a pointer to 插件状态.
	many := make([]string, 200)
	for i := range many {
		many[i] = " 1. verylongservicename — 一段足够长的简介"
	}
	if got := renderTextList(many, len(many)); !strings.Contains(got, "列表过长") {
		t.Fatal("long list should be truncated")
	}
}

// TestServiceCardEmptyList is a guard: rendercard would panic here.
func TestServiceCardEmptyList(t *testing.T) {
	if _, err := serviceCard(nil, 1); err == nil {
		t.Fatal("empty plugin list should return an error, not panic")
	}
}

func TestLoadAssets(t *testing.T) {
	a := loadAssets()
	if a.err != nil {
		t.Fatalf("assets unavailable: %v", a.err)
	}
	if a.logo == nil {
		t.Fatal("logo not rendered")
	}
	if len(a.torus) == 0 || len(a.glow) == 0 {
		t.Fatal("fonts empty")
	}
}

// TestUseUpstreamLayout: 只有能排满整页（12 格，3 的倍数）才交给 rendercard，
// 否则它会画出空白 + 禁用的空格子（就是"服务列表图里两个空白格"的来源）。
func TestUseUpstreamLayout(t *testing.T) {
	cases := map[int]bool{
		0: false, 1: false, 9: false,
		10: false, // 10 = 3+3+3+1，第 4 行会剩两个空格
		11: false,
		12: true,
		13: false, 14: false,
		15: true,
		18: true,
	}
	for n, want := range cases {
		if got := useUpstreamLayout(n); got != want {
			t.Fatalf("useUpstreamLayout(%d) = %v, want %v", n, got, want)
		}
	}
}

// TestServiceCardHasBackground: 卡片不能是一片纯灰 —— 上游会把 ZeroBot 图
// 整页铺开再叠斜向色带，少了这步就是"服务列表的图没有背景"。
func TestServiceCardHasBackground(t *testing.T) {
	for _, n := range []string{"manager", "score", "wallet", "qqwife", "mcfish", "xiaotu", "cybercat", "choose", "chrev", "breakrepeat", "base16384"} {
		control.Register("probe-"+n, &ctrl.Options[*zero.Ctx]{Brief: n})
	}
	img, err := serviceCard(collect(), 0)
	if err != nil {
		t.Fatalf("card: %v", err)
	}
	// 左上角落在斜向色带上，不应该是 235,235,235 的底色
	r, g, b, _ := img.At(6, 6).RGBA()
	if r>>8 == 235 && g>>8 == 235 && b>>8 == 235 {
		t.Fatalf("左上角仍是纯灰底色，背景没画上")
	}
	// 中间区域也应当有底色之外的像素（背景图）
	r2, g2, b2, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()-12).RGBA()
	if r2>>8 == 235 && g2>>8 == 235 && b2>>8 == 235 {
		t.Fatalf("底部仍是纯灰底色")
	}
}

// 服务列表图片（以及文本/按钮回调的文本版）必须按插件英文名 A–Z 排序展示，
// 不能按插件注册优先级（例如 manager 永远排第一、base16384/cybercat 排末尾）。
func TestOrderedServicesSortedByName(t *testing.T) {
	in := []*ctrl.Control[*zero.Ctx]{
		{Service: "manager"},
		{Service: "base16384"},
		{Service: "cybercat"},
		{Service: "aifalse"},
		{Service: "choose"},
		{Service: "chat"},
		{Service: "breakrepeat"},
	}
	got := orderedServices(in)
	want := []string{"aifalse", "base16384", "breakrepeat", "chat", "choose", "cybercat", "manager"}
	if len(got) != len(want) {
		t.Fatalf("orderedServices len=%d, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Service != w {
			t.Fatalf("orderedServices[%d]=%q, want %q (all=%v)", i, got[i].Service, w, serviceNames(got))
		}
	}
	// 不修改原切片（/插件列表仍使用优先级顺序）。
	if in[0].Service != "manager" {
		t.Fatalf("orderedServices mutated input slice: %v", serviceNames(in))
	}
}

func serviceNames(items []*ctrl.Control[*zero.Ctx]) []string {
	out := make([]string, len(items))
	for i, c := range items {
		out[i] = c.Service
	}
	return out
}
