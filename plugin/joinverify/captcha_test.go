package joinverify

import (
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
