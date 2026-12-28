package joinverify

import (
	"math"
	"math/rand"
	"testing"
)

// 题面必须合法：答案 2~6 个、都落在 15 个格子里、图片尺寸正确。
func TestNewChallenge(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 50; i++ {
		ch := newChallenge(rng)
		if len(ch.Answer) < 2 || len(ch.Answer) > 6 {
			t.Fatalf("答案数量 %d 不合规", len(ch.Answer))
		}
		for c := range ch.Answer {
			found := false
			for _, x := range ch.Cells {
				if x == c {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("答案 %q 不在格子列表里", c)
			}
		}
		b := ch.img.Bounds()
		if b.Dx() != cols*cellW || b.Dy() != rows*cellH {
			t.Fatalf("图片尺寸 %v", b)
		}
	}
}

// 判卷逻辑：全对通过、多选/少选都不通过。
func TestJudge(t *testing.T) {
	ch := &challenge{Answer: map[string]bool{"A1": true, "C2": true}}
	cases := []struct {
		sel  []string
		want bool
	}{
		{[]string{"A1", "C2"}, true},
		{[]string{"A1"}, false},
		{[]string{"A1", "C2", "B1"}, false},
		{[]string{"B1", "C2"}, false},
	}
	for _, c := range cases {
		sel := map[string]bool{}
		for _, s := range c.sel {
			sel[s] = true
		}
		got := len(sel) == len(ch.Answer)
		if got {
			for k := range ch.Answer {
				if !sel[k] {
					got = false
					break
				}
			}
		}
		if got != c.want {
			t.Fatalf("选择 %v 判定为 %v，期望 %v", c.sel, got, c.want)
		}
	}
}

// 题库规模：要求 10000+。
func TestMoleculeBankSize(t *testing.T) {
	if n := moleculeCount(); n < 10000 {
		t.Fatalf("题库只有 %d 个分子，期望 10000+", n)
	}
}

// 星号标记必须始终落在其手性碳原子所属的格子内，否则用户会按星号所在格点击，
// 而答案键记录的是原子中心格（典型：手性碳在 E3 顶部，旧画法把星号画进 E2）。
func TestStarMarkerStaysInAnswerCell(t *testing.T) {
	// 回归点：
	// - 原子中心在 E3 最顶部附近，旧偏移 (+13,-13) 会把星号画进 E2；
	// - 原子中心在第 2 排顶部附近（如 B2、D2），旧偏移会把星号画进 B1、D1。
	for _, tc := range []struct {
		want string
		x, y float64
	}{
		{"E3", float64(4*cellW) + 80, float64(2*cellH) + 2},
		{"B2", float64(1*cellW) + 80, float64(cellH) + 2},
		{"D2", float64(3*cellW) + 80, float64(cellH) + 2},
	} {
		mx, my := starCenter(tc.x, tc.y)
		if got := cellOf(mx, my); got != tc.want {
			t.Fatalf("%s 顶部手性碳的星号落在 %s（坐标 %.1f,%.1f），应保持在 %s", tc.want, got, mx, my, tc.want)
		}
	}
	if err := loadMolecules(); err != nil {
		t.Fatal(err)
	}
	const w = float64(cols * cellW)
	const h = float64(rows * cellH)
	checked := 0
	for mi := range molecules {
		m := &molecules[mi]
		if len(m.Atoms) == 0 {
			continue
		}
		minX, minY := math.Inf(1), math.Inf(1)
		maxX, maxY := math.Inf(-1), math.Inf(-1)
		for _, a := range m.Atoms {
			x, y := float64(a.X), float64(a.Y)
			minX, maxX = math.Min(minX, x), math.Max(maxX, x)
			minY, maxY = math.Min(minY, y), math.Max(maxY, y)
		}
		spanX, spanY := math.Max(maxX-minX, 1e-6), math.Max(maxY-minY, 1e-6)
		scale := math.Min((w-2*46)/spanX, (h-2*46)/spanY)
		offX, offY := (w-spanX*scale)/2, (h-spanY*scale)/2
		for _, idx := range m.Chiral {
			if idx < 0 || idx >= len(m.Atoms) {
				continue
			}
			a := m.Atoms[idx]
			x := offX + (float64(a.X)-minX)*scale
			y := offY + (float64(a.Y)-minY)*scale
			ac := cellOf(x, y)
			mx, my := starCenter(x, y)
			sc := cellOf(mx, my)
			if ac != sc {
				t.Fatalf("分子 %s：原子在 %s（%.1f,%.1f），星号却落在 %s（%.1f,%.1f）", m.Name, ac, x, y, sc, mx, my)
			}
			// 星号整个绘制范围（半径+笔触）也不能跨过格线。
			col, row := int(x)/cellW, int(y)/cellH
			if mx-starRadius < float64(col*cellW) || mx+starRadius > float64((col+1)*cellW) ||
				my-starRadius < float64(row*cellH) || my+starRadius > float64((row+1)*cellH) {
				t.Fatalf("分子 %s：%s 格内星号越界（%.1f,%.1f）", m.Name, ac, mx, my)
			}
			checked++
		}
	}
	if checked < 10000 {
		t.Fatalf("只检查了 %d 个手性碳，题库覆盖不足", checked)
	}
}
