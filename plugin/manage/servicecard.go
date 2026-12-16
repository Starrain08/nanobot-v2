package manage

// The service-list card is rendered with the same rendercard entry point that
// ZeroBot-Plugin/zbputils use, so the output matches upstream pixel for pixel.
//
// Fonts and the logo live in data/Font and data/Control; zbputils downloads them
// on first run. If any is missing the caller falls back to the built-in renderer
// and then to text.

import (
	"fmt"
	"image"
	_ "image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/FloatTech/gg"
	"github.com/FloatTech/rendercard"
	ctrl "github.com/FloatTech/zbpctrl"
	zero "github.com/wdvxdr1123/ZeroBot"
)

// Relative paths under the data directory (zbputils/img/text constants).
const (
	relGlow   = "Font/GlowSansSC-Normal-ExtraBold.ttf"
	relTorus  = "Font/Torus-Regular.otf"
	relYuruka = "Font/FOT-Yuruka Std.ttf"
	relLogo   = "Control/zbpuwu.png"
	relImpact = "Font/Impact.ttf"
	relKanban = "Control/kanban.png"
)

// findAsset locates a data file. The working directory may be the repo root, a
// build directory, or (in tests) a package subdirectory, so walk up a few levels.
func findAsset(rel string) (string, bool) {
	bases := []string{"data", os.Getenv("NB_DATA_DIR")}
	bases = append(bases, filepath.Join("..", "data"), filepath.Join("..", "..", "data"))
	for _, base := range bases {
		if base == "" {
			continue
		}
		p := filepath.Join(base, filepath.FromSlash(rel))
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

type assets struct {
	torus      []byte
	glow       []byte
	impact     []byte
	logo       image.Image
	logoPath   string
	kanbanPath string
	err        error
}

var (
	assetsOnce sync.Once
	cached     assets
)

// loadAssets reads the four upstream resources once.
func loadAssets() assets {
	assetsOnce.Do(func() {
		read := func(rel string) []byte {
			if cached.err != nil {
				return nil
			}
			p, ok := findAsset(rel)
			if !ok {
				cached.err = fmt.Errorf("asset not found: %s", rel)
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				cached.err = err
				return nil
			}
			return b
		}
		cached.torus = read(relTorus)
		cached.glow = read(relGlow)
		cached.impact = read(relImpact)
		yuruka := read(relYuruka)
		if cached.err != nil {
			return
		}
		logoPath, ok := findAsset(relLogo)
		if !ok {
			cached.err = fmt.Errorf("asset not found: %s", relLogo)
			return
		}
		logo, err := rendercard.RenderServerListLogo(yuruka)
		if err != nil {
			cached.err = err
			return
		}
		cached.logo = logo
		cached.logoPath = logoPath
		if kanban, ok := findAsset(relKanban); ok {
			cached.kanbanPath = kanban
		}
	})
	return cached
}

// serviceCard renders the ZeroBot plugin grid for the given group.
//
// rendercard panics on an empty list (it DrawImage's a nil card), and a bad font
// metric could panic elsewhere, so both are guarded: a rendering failure must
// degrade to text, never take the process down.
func serviceCard(items []*ctrl.Control[*zero.Ctx], gid int64) (img image.Image, err error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no plugins to draw")
	}
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("rendercard panic: %v", r)
		}
	}()
	a := loadAssets()
	if a.err != nil {
		return nil, a.err
	}
	// rendercard 按"每页 12 格（3 列 × 4 行）"排版，格数不足一页时它会把剩下的
	// 格子画成空白 + 禁用（看起来就是"两个打叉的空位"）。而且插件数少于 10 时
	// 它的分页计算会退化。所以只有正好能排满整页时才交给它，其余一律用同款
	// 内置排版，避免出现空格子。
	if !useUpstreamLayout(len(items)) {
		return gridCard(items, gid)
	}

	real := len(items)
	list := make([]*rendercard.PluginInfo, 0, real)
	for _, c := range items {
		list = append(list, &rendercard.PluginInfo{
			Name:   c.Service,
			Brief:  c.Options.Brief,
			Status: c.IsEnabledIn(gid),
		})
	}
	img, err = rendercard.RenderServerPic(list, a.torus, a.glow, a.logoPath, a.logo)
	if err != nil {
		return nil, err
	}
	return img, nil
}

// useUpstreamLayout 判断能否让 rendercard 排版：它只画整页（3 列 × 4 行 = 12 格），
// 不满一页就会留出空白禁用格，所以要求插件数正好排满。
func useUpstreamLayout(n int) bool {
	return n >= 12 && n%3 == 0
}

// drawWedges 画 rendercard 那三条斜向色带（灰蓝 + 粉 + 深粉），
// 分上下两侧各画一组，拼出上游卡片的渐变观感。
func drawWedges(dc *gg.Context) {
	cw, ch := float64(dc.W()), float64(dc.H())

	dc.SetRGBA255(135, 144, 173, 255)
	dc.MoveTo(0, 0)
	dc.LineTo(cw, 140)
	dc.LineTo(cw, 0)
	dc.ClosePath()
	dc.Fill()
	dc.MoveTo(cw, ch)
	dc.LineTo(0, ch)
	dc.LineTo(0, ch-140)
	dc.ClosePath()
	dc.Fill()

	dc.SetRGBA255(247, 177, 170, 255)
	dc.MoveTo(0, 0)
	dc.LineTo(cw, 0)
	dc.LineTo(cw, 70)
	dc.LineTo(0, 270)
	dc.ClosePath()
	dc.Fill()
	dc.MoveTo(cw, ch)
	dc.LineTo(0, ch)
	dc.LineTo(0, ch-70)
	dc.LineTo(cw, ch-270)
	dc.ClosePath()
	dc.Fill()

	dc.SetRGBA255(186, 113, 132, 255)
	dc.MoveTo(0, 0)
	dc.LineTo(cw, 0)
	dc.LineTo(cw, 35)
	dc.LineTo(0, 160)
	dc.ClosePath()
	dc.Fill()
	dc.MoveTo(cw, ch)
	dc.LineTo(0, ch)
	dc.LineTo(0, ch-35)
	dc.LineTo(cw, ch-160)
	dc.ClosePath()
	dc.Fill()
}

// loadImage decodes a local image file (png/jpeg).
func loadImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	return img, err
}

// gridCard draws the same visual language as rendercard — banner, translucent
// rounded tiles, green/red status — but lays out exactly the plugins it is given
// instead of padding to a full page of twelve.
func gridCard(items []*ctrl.Control[*zero.Ctx], gid int64) (image.Image, error) {
	a := loadAssets()
	if a.err != nil {
		return nil, a.err
	}
	nameFace, err := gg.ParseFontFace(a.torus, 30)
	if err != nil {
		return nil, err
	}
	briefFace, err := gg.ParseFontFace(a.glow, 16)
	if err != nil {
		return nil, err
	}

	const (
		cardW, cardH = 290.0, 80.0
		gap          = 24.0
		margin       = 24.0
		rowH         = 96.0
	)
	rows := (len(items) + 2) / 3
	bannerH := float64(a.logo.Bounds().Dy())
	w := int(cardW*3 + gap*4) // 3 columns + left/right margins and 2 gutters
	h := int(bannerH + float64(rows)*rowH + 8)

	dc := gg.NewContext(w, h)

	// 背景：把 ZeroBot 图整页铺开、盖一层半透明蒙版，再叠三条斜向色带 ——
	// 与 rendercard.RenderServerPic 的做法一致。少了这几步，卡片就是一片灰，
	// 也就是"服务列表的图没有背景"。
	bg, bgErr := loadImage(a.logoPath)
	if bgErr == nil {
		dc.SetRGBA255(235, 235, 235, 127)
		dc.Clear()
		halfalpha := dc.AsMask()
		dc.SetRGBA255(235, 235, 235, 255)
		dc.Clear()
		if err := dc.SetMask(halfalpha); err == nil {
			dc.DrawImageAnchored(bg, dc.W()/2, dc.H()/2, 0.5, 0.5)
		}
		dc.ResetClip()
		drawWedges(dc)
	} else {
		dc.SetRGBA255(235, 235, 235, 255)
		dc.Clear()
	}

	// Banner: the ZeroBot art on the left at half scale, the server-list logo on
	// the right — the same two assets upstream paints.
	if bgErr == nil {
		dc.ScaleAbout(0.5, 0.5, float64(w/4), 0)
		dc.DrawImageAnchored(bg, w/4, 0, 0.5, 0)
		dc.Identity()
	}
	dc.DrawImageAnchored(a.logo, w/4*3, 0, 0.5, 0)

	for i, c := range items {
		x := margin + float64(i%3)*(cardW+gap)
		y := bannerH + float64(i/3)*rowH
		on := c.IsEnabledIn(gid)

		// Tile.
		dc.SetRGBA255(255, 255, 255, 217)
		dc.DrawRoundedRectangle(x, y, cardW, cardH, 16)
		dc.Fill()
		// Left status wash.
		if on {
			dc.SetRGBA255(136, 178, 0, 96)
		} else {
			dc.SetRGBA255(204, 51, 51, 96)
		}
		dc.DrawRoundedRectangle(x, y, cardW/2, cardH, 16)
		dc.Fill()

		// Status dot.
		if on {
			dc.SetRGBA255(136, 178, 0, 255)
		} else {
			dc.SetRGBA255(204, 51, 51, 255)
		}
		dc.DrawCircle(x+cardW-40, y+cardH/2, 20)
		dc.Fill()
		// Check / cross drawn as paths: the bundled fonts do not all carry ✓/✗.
		dc.SetRGBA255(255, 255, 255, 255)
		dc.SetLineWidth(4)
		dc.SetLineCapRound()
		cx, cy := x+cardW-40, y+cardH/2
		if on {
			dc.MoveTo(cx-8, cy)
			dc.LineTo(cx-2, cy+6)
			dc.LineTo(cx+8, cy-7)
			dc.Stroke()
		} else {
			dc.MoveTo(cx-6, cy-6)
			dc.LineTo(cx+6, cy+6)
			dc.MoveTo(cx+6, cy-6)
			dc.LineTo(cx-6, cy+6)
			dc.Stroke()
		}

		// Name + brief, truncated to the tile.
		name := c.Service
		dc.SetFontFace(nameFace)
		for nw, _ := dc.MeasureString(name); nw > cardW-100 && len(name) > 1; nw, _ = dc.MeasureString(name) {
			name = name[:len(name)-1]
		}
		dc.SetRGBA255(60, 60, 60, 255)
		dc.DrawStringAnchored(name, x+16, y+32, 0, 0.5)

		brief := c.Options.Brief
		dc.SetFontFace(briefFace)
		for w, _ := dc.MeasureString(brief); w > cardW-100 && len(brief) > 1; w, _ = dc.MeasureString(brief) {
			brief = brief[:len(brief)-1]
		}
		dc.SetRGBA255(90, 90, 90, 255)
		dc.DrawStringAnchored(brief, x+16, y+60, 0, 0.5)
	}
	return dc.Image(), nil
}

// usageCard 渲染 /用法 的标题卡，与 ZeroBot-Plugin 的 rendercard.Title 完全一致：
// 左侧是服务名 + 简介，右侧是框架名，正文是该服务的帮助文本，右上角带启用状态。
func usageCard(c *ctrl.Control[*zero.Ctx], gid int64) (image.Image, error) {
	a := loadAssets()
	if a.err != nil {
		return nil, a.err
	}
	if len(a.impact) == 0 || a.kanbanPath == "" {
		return nil, fmt.Errorf("缺少 Impact 字体或 kanban 背景")
	}
	lines := strings.Split(strings.Trim(c.String(), "\n"), "\n")
	truncated, err := rendercard.Truncate(a.glow, lines, 1272-50, 38)
	if err != nil {
		return nil, err
	}
	return (&rendercard.Title{
		LeftTitle:     c.Service,
		LeftSubtitle:  c.Options.Brief,
		RightTitle:    "FloatTech",
		RightSubtitle: "NanoBot v2",
		ImagePath:     a.kanbanPath,
		TitleFontData: a.impact,
		TextFontData:  a.glow,
		IsEnabled:     c.IsEnabledIn(gid),
	}).DrawTitleWithText(truncated)
}
