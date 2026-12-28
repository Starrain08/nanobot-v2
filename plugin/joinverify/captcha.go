package joinverify

// 手性碳验证码题面生成（基于 PubChem 的真实分子 + 手绘风格）。
//
// 灵感来自 Telegram 上的 NeoAuthBot（"Chiral Carbon CAPTCHA"）：把一张有机分子
// 结构图铺在 A1..E3 的 3×5 网格上，要求用户选出「所有含手性碳的区域」。
// 参考实现：https://github.com/leafLeaf9/chiral-carbon-captcha
//
// 分子数据在 molecules.json.gz（build 时从 PubChem 的 2D SDF 抓取后固化，
// 一万余条，运行时解压解析一次，不联网）。题面按真实 2D 坐标画：
// 键画成带抖动的手绘线，杂原子用随包手写体标注，手性碳旁边手绘星号，
// 正确答案就是这些星号所在的格子。

import (
	"fmt"
	"image"
	"math"
	"math/rand"

	"github.com/FloatTech/gg"
)

const (
	cols  = 5
	rows  = 3
	cellW = 156
	cellH = 180
	// starRadius 是手绘星号的半径；starPad 保证星号（含线宽）完整落在
	// 手性碳原子中心所在的格子内，避免星号画到相邻格造成答案区域误判。
	starRadius = 5.5
	starPad    = starRadius + 3
)

// cellName 把 (行,列) 转成 A1..E3：列是字母 A..E，行是数字 1..3。
func cellName(row, col int) string {
	if row < 0 || row >= rows || col < 0 || col >= cols {
		return ""
	}
	return fmt.Sprintf("%c%d", 'A'+col, row+1)
}

// allCells 返回 15 个格子名（行优先）。
func allCells() []string {
	out := make([]string, 0, cols*rows)
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			out = append(out, cellName(r, c))
		}
	}
	return out
}

// challenge 是一道题。
type challenge struct {
	Cells  []string        // 全部格子
	Answer map[string]bool // 正确格子
	Short  []string        // 正确答案（去重后的可读形式）
	Name   string          // 分子名（仅调试日志用）
	img    image.Image
}

// cellOf 把画布坐标映射到格子名。
func cellOf(x, y float64) string {
	c := int(x) / cellW
	r := int(y) / cellH
	if c < 0 {
		c = 0
	}
	if c >= cols {
		c = cols - 1
	}
	if r < 0 {
		r = 0
	}
	if r >= rows {
		r = rows - 1
	}
	return cellName(r, c)
}

// starCenter 返回手性碳 (x,y) 旁星号的中心。
//
// 星号原本简单偏移 (+13,-13)，当手性碳靠近格子右/上边缘时，星号会落进右边或
// 上边的格子（例如手性碳在 E3 顶部，星号却画到了 E2），用户按看到的星号点
// E2，但答案键按原子中心记的是 E3，表现为“点 E2 却记录/判定成 E3”。
// 这里把星号夹紧在原子所属格子内部（留出星号半径和笔触余量），保证可见星号
// 所在格与 Answer 键一致。
func starCenter(x, y float64) (float64, float64) {
	c := int(x) / cellW
	r := int(y) / cellH
	if c < 0 {
		c = 0
	}
	if c >= cols {
		c = cols - 1
	}
	if r < 0 {
		r = 0
	}
	if r >= rows {
		r = rows - 1
	}
	minX := float64(c*cellW) + starPad
	maxX := float64((c+1)*cellW) - starPad
	minY := float64(r*cellH) + starPad
	maxY := float64((r+1)*cellH) - starPad
	mx, my := x+13, y-13
	if mx < minX {
		mx = minX
	}
	if mx > maxX {
		mx = maxX
	}
	if my < minY {
		my = minY
	}
	if my > maxY {
		my = maxY
	}
	return mx, my
}

// fallbackChallenge 是分子库不可用时的兜底题（保证流程不断）。
func fallbackChallenge() *challenge {
	dc := gg.NewContext(cols*cellW, rows*cellH)
	paper(dc, float64(cols*cellW), float64(rows*cellH), rand.New(rand.NewSource(1)))
	sketchGrid(dc, float64(cols*cellW), float64(rows*cellH), rand.New(rand.NewSource(1)))
	return &challenge{
		Cells:  allCells(),
		Answer: map[string]bool{"A1": true, "C2": true},
		Short:  []string{"A1", "C2"},
		Name:   "fallback",
		img:    dc.Image(),
	}
}

// newChallenge 从内嵌分子库里抽一个做一道题。
func newChallenge(rng *rand.Rand) *challenge {
	if err := loadMolecules(); err != nil || len(molecules) == 0 {
		return fallbackChallenge()
	}
	// 优先挑"看得清"的分子：原子数 12~70。太大的挤成一团，
	// 但题库里大分子占多数，所以允许放宽，只是优先级低。
	var best *challenge
	for attempt := 0; attempt < 60; attempt++ {
		m := &molecules[rng.Intn(len(molecules))]
		ch := render(m, rng)
		if ch == nil {
			continue
		}
		// 答案格太少会被瞎点中，太多等于"全选"
		if len(ch.Answer) < 2 || len(ch.Answer) > 6 {
			continue
		}
		n := len(m.Atoms)
		if n >= 12 && n <= 70 {
			return ch
		}
		if best == nil {
			best = ch
		}
	}
	if best != nil {
		return best
	}
	ch := render(&molecules[0], rng)
	if ch == nil {
		return fallbackChallenge()
	}
	return ch
}

// render 把分子画到网格上，并算出答案。
func render(m *molecule, rng *rand.Rand) *challenge {
	const w = float64(cols * cellW)
	const h = float64(rows * cellH)
	if len(m.Atoms) == 0 {
		return nil
	}

	// 归一化：把分子缩放进画布（留边距），保持长宽比
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, a := range m.Atoms {
		x, y := float64(a.X), float64(a.Y)
		minX = math.Min(minX, x)
		minY = math.Min(minY, y)
		maxX = math.Max(maxX, x)
		maxY = math.Max(maxY, y)
	}
	spanX := math.Max(maxX-minX, 1e-6)
	spanY := math.Max(maxY-minY, 1e-6)
	margin := 46.0
	scale := math.Min((w-2*margin)/spanX, (h-2*margin)/spanY)
	offX := (w - spanX*scale) / 2
	offY := (h - spanY*scale) / 2
	pt := func(i int) (float64, float64) {
		a := m.Atoms[i]
		return offX + (float64(a.X)-minX)*scale, offY + (float64(a.Y)-minY)*scale
	}

	dc := gg.NewContext(int(w), int(h))

	// 纸 + 手绘网格 + 格子编号（编号压在分子下面）
	paper(dc, w, h, rng)
	sketchGrid(dc, w, h, rng)
	setHandFont(dc, 19)
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			x := float64(c*cellW) + 14
			y := float64(r*cellH) + 28
			dc.SetRGBA255(253, 252, 246, 220)
			dc.DrawStringAnchored(cellName(r, c), x+1.5, y+1.5, 0, 0.5)
			dc.SetRGBA255(186, 184, 178, 255)
			dc.DrawStringAnchored(cellName(r, c), x, y, 0, 0.5)
		}
	}

	// 键：手绘线，双键/三键画成平行线
	dc.SetRGB255(38, 38, 44)
	for _, b := range m.bonds {
		x1, y1 := pt(b.A)
		x2, y2 := pt(b.B)
		switch b.Order {
		case 2:
			sketchDouble(dc, x1, y1, x2, y2, rng, 3.2)
		case 3:
			sketchTriple(dc, x1, y1, x2, y2, rng)
		default:
			sketchLine(dc, x1, y1, x2, y2, rng, 2.1)
		}
	}

	// 原子：碳画小圆点，杂原子写字（手写体 + 白底）
	setHandFont(dc, 21)
	for i, a := range m.Atoms {
		x, y := pt(i)
		if a.E == "C" || a.E == "" {
			dc.SetRGB255(45, 45, 50)
			dc.DrawCircle(x, y, 1.8)
			dc.Fill()
			continue
		}
		dc.SetRGB255(253, 252, 246)
		dc.DrawCircle(x, y, 10)
		dc.Fill()
		dc.SetRGB255(35, 35, 40)
		dc.DrawStringAnchored(a.E, x, y, 0.5, 0.5)
	}

	// 手性碳：手绘星号
	answer := map[string]bool{}
	short := make([]string, 0, len(m.Chiral))
	dc.SetRGB255(30, 30, 35)
	for _, idx := range m.Chiral {
		if idx < 0 || idx >= len(m.Atoms) {
			continue
		}
		x, y := pt(idx)
		// 星号必须留在原子中心所在格内，避免可见标记跨格误导用户。
		mx, my := starCenter(x, y)
		sketchStar(dc, mx, my, starRadius, rng)
		c := cellOf(x, y)
		if c == "" {
			continue
		}
		if !answer[c] {
			answer[c] = true
			short = append(short, c)
		}
	}

	return &challenge{Cells: allCells(), Answer: answer, Short: short, Name: m.Name, img: dc.Image()}
}
