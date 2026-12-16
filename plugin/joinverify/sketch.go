package joinverify

// 手绘风格：把笔直的化学键、网格线画成带抖动的“手写线”，
// 底色用纸质感，文字用随包的手写字体（FOT-Yuruka）。

import (
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sync"

	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/gg"
	"github.com/FloatTech/zbputils/control"
	"golang.org/x/image/font"
)

// sketchLine 画一条带抖动的线：沿法线方向叠加低频抖动，末端略微“出锋”。
func sketchLine(dc *gg.Context, x1, y1, x2, y2 float64, rng *rand.Rand, width float64) {
	dx, dy := x2-x1, y2-y1
	l := math.Hypot(dx, dy)
	if l < 1e-6 {
		return
	}
	nx, ny := -dy/l, dx/l
	const steps = 8
	phase := rng.Float64() * math.Pi * 2
	amp := math.Min(1.6, 0.9+l*0.004)
	dc.SetLineWidth(width)
	dc.MoveTo(x1, y1)
	for i := 1; i <= steps; i++ {
		t := float64(i) / steps
		off := math.Sin(phase+t*math.Pi*1.7) * amp * math.Sin(t*math.Pi) // 两端归零
		dc.LineTo(x1+dx*t+nx*off, y1+dy*t+ny*off)
	}
	dc.Stroke()
}

// sketchDouble 双键：两条平行的手绘线。
func sketchDouble(dc *gg.Context, x1, y1, x2, y2 float64, rng *rand.Rand, gap float64) {
	dx, dy := x2-x1, y2-y1
	l := math.Hypot(dx, dy)
	if l < 1e-6 {
		return
	}
	nx, ny := -dy/l, dx/l
	sketchLine(dc, x1+nx*gap, y1+ny*gap, x2+nx*gap, y2+ny*gap, rng, 1.9)
	sketchLine(dc, x1-nx*gap, y1-ny*gap, x2-nx*gap, y2-ny*gap, rng, 1.9)
}

// sketchTriple 三键：三条平行的手绘线。
func sketchTriple(dc *gg.Context, x1, y1, x2, y2 float64, rng *rand.Rand) {
	dx, dy := x2-x1, y2-y1
	l := math.Hypot(dx, dy)
	if l < 1e-6 {
		return
	}
	nx, ny := -dy/l, dx/l
	for _, g := range []float64{-5, 0, 5} {
		sketchLine(dc, x1+nx*g, y1+ny*g, x2+nx*g, y2+ny*g, rng, 1.7)
	}
}

// sketchStar 手绘星号：三条短斜线交叉。
func sketchStar(dc *gg.Context, cx, cy, r float64, rng *rand.Rand) {
	for i := 0; i < 3; i++ {
		ang := math.Pi/2 + float64(i)*math.Pi/3 + rng.Float64()*0.15
		dx, dy := math.Cos(ang)*r, math.Sin(ang)*r
		sketchLine(dc, cx-dx, cy-dy, cx+dx, cy+dy, rng, 1.8)
	}
}

// paper 画一张有点颗粒感的纸：米白底 + 少量斑点。
func paper(dc *gg.Context, w, h float64, rng *rand.Rand) {
	dc.SetRGB255(253, 252, 246)
	dc.DrawRectangle(0, 0, w, h)
	dc.Fill()
	// 斑点
	for i := 0; i < 260; i++ {
		x := rng.Float64() * w
		y := rng.Float64() * h
		v := 236 + rng.Intn(12)
		dc.SetRGBA255(v, v, v-4, 90)
		dc.DrawCircle(x, y, 0.6+rng.Float64()*1.1)
		dc.Fill()
	}
}

// sketchGrid 画 3×5 网格：淡灰手绘框 + 轻微错位的格子底色。
func sketchGrid(dc *gg.Context, w, h float64, rng *rand.Rand) {
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			x := float64(c * cellW)
			y := float64(r * cellH)
			if (r+c)%2 == 0 {
				dc.SetRGBA255(238, 237, 231, 120)
				dc.DrawRectangle(x, y, cellW, cellH)
				dc.Fill()
			}
			// 每格四条边都手绘，轻微歪斜让格子“不规整”
			j := func() float64 { return (rng.Float64() - 0.5) * 3 }
			dc.SetRGBA255(206, 205, 199, 255)
			sketchLine(dc, x+j(), y+j(), x+cellW+j(), y+j(), rng, 1.2)
			sketchLine(dc, x+cellW+j(), y+j(), x+cellW+j(), y+cellH+j(), rng, 1.2)
			sketchLine(dc, x+cellW+j(), y+cellH+j(), x+j(), y+cellH+j(), rng, 1.2)
			sketchLine(dc, x+j(), y+cellH+j(), x+j(), y+j(), rng, 1.2)
		}
	}
}

// loadHandFont 返回手写字体的字节（找不到返回 nil）。
func loadHandFont() []byte {
	data, err := file.GetLazyData("Font/FOT-Yuruka Std.ttf", control.Md5File, false)
	if err != nil || len(data) == 0 {
		return nil
	}
	return data
}

var (
	handOnce sync.Once
	handPath string

	faceMu    sync.Mutex
	faceCache = map[float64]font.Face{}
)

// findHandFont 找随包的手写字体（FOT-Yuruka）。
//
// 运行时 cwd 是安装根目录，测试时 cwd 是包目录，所以按几个层级都试一遍；
// 都找不到再走 floatbox 的懒加载（会从镜像下载后落到 data/Font）。
func findHandFont() string {
	candidates := []string{
		filepath.Join("data", "Font", "FOT-Yuruka Std.ttf"),
		filepath.Join("..", "data", "Font", "FOT-Yuruka Std.ttf"),
		filepath.Join("..", "..", "data", "Font", "FOT-Yuruka Std.ttf"),
		filepath.Join(file.BOTPATH, "data", "Font", "FOT-Yuruka Std.ttf"),
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			return p
		}
	}
	data, err := file.GetLazyData("Font/FOT-Yuruka Std.ttf", control.Md5File, false)
	if err != nil || len(data) == 0 {
		return ""
	}
	p := filepath.Join(os.TempDir(), "nanobot-hand-font.ttf")
	if os.WriteFile(p, data, 0o644) != nil {
		return ""
	}
	return p
}

// handFace 返回手写字体；取不到就返回 nil（调用方继续用默认字体）。
func handFace(size float64) font.Face {
	handOnce.Do(func() { handPath = findHandFont() })
	if handPath == "" {
		return nil
	}
	faceMu.Lock()
	defer faceMu.Unlock()
	if f, ok := faceCache[size]; ok {
		return f
	}
	f, err := gg.LoadFontFace(handPath, size)
	if err != nil {
		return nil
	}
	faceCache[size] = f
	return f
}

// setHandFont 设上手写字体；没有则保持默认。
func setHandFont(dc *gg.Context, size float64) bool {
	if f := handFace(size); f != nil {
		dc.SetFontFace(f)
		return true
	}
	return false
}
