//go:build live

package gif

// 实测各"文字类"制图命令的输出，检查文字是否渲染出来（透明/白底问题）。

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"testing"
)

// mkAvatar 生成一张纯色头像 gif。
func mkAvatar(t *testing.T, path string, c color.Color) {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, 128, 128), color.Palette{c, color.White, color.Black})
	for i := range img.Pix {
		img.Pix[i] = 0
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLiveTextRenders(t *testing.T) {
	dir := "../../.shots"
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	datapath = dir + "/gif/"
	if err := os.MkdirAll(datapath+"users/", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(datapath+"users/42/", 0o755); err != nil {
		t.Fatal(err)
	}
	// 有真实头像样本就用它，否则用纯色方块（方便看版式）
	if raw, err := os.ReadFile("../../.avatar_demo.png"); err == nil {
		t.Logf("使用真实头像样本（%d 字节）", len(raw))
		if img, _, derr := image.Decode(bytes.NewReader(raw)); derr == nil {
			for _, p := range []string{datapath + "users/42.gif", datapath + "users/1.gif"} {
				var buf bytes.Buffer
				if gif.Encode(&buf, img, nil) == nil {
					_ = os.WriteFile(p, buf.Bytes(), 0o644)
				}
			}
		}
	} else {
		t.Logf("没有找到头像样本，使用纯色方块")
		mkAvatar(t, datapath+"users/42.gif", color.RGBA{R: 120, G: 160, B: 220, A: 255})
		mkAvatar(t, datapath+"users/1.gif", color.RGBA{R: 220, G: 160, B: 120, A: 255})
	}

	cc := newContext(1, 42)
	cases := []struct {
		name string
		fn   func(*context, ...string) (string, error)
		args []string
	}{
		{"youer", youer, []string{"老婆真棒"}},
		{"xiaotianshi", xiaotianshi, []string{"老婆"}},
		{"anyasuki", anyasuki, []string{"这个"}},
		{"alwayslike", alwaysLike, []string{"老婆"}},
		{"universal", universal, []string{"测试文字"}},
		{"interview", interview, []string{"大佬经验"}},
		{"makefriend", makeFriend, []string{"你好"}},
		{"need", need, []string{""}},
	}
	for _, c := range cases {
		out, err := c.fn(cc, c.args...)
		if err != nil {
			t.Logf("%s 失败: %v", c.name, err)
			continue
		}
		path := filepath.FromSlash(stringsTrimPrefix(out))
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Logf("%s 读取失败: %v (%s)", c.name, rerr, out)
			continue
		}
		img, _, derr := image.Decode(bytes.NewReader(data))
		if derr != nil {
			t.Logf("%s 解码失败: %v", c.name, derr)
			continue
		}
		opaque, total := 0, 0
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				_, _, _, a := img.At(x, y).RGBA()
				total++
				if a > 0x8000 {
					opaque++
				}
			}
		}
		t.Logf("%s: %dx%d 不透明像素 %d/%d (%.1f%%) 输出=%s", c.name, b.Dx(), b.Dy(), opaque, total, float64(opaque)*100/float64(total), path)
	}
}

func stringsTrimPrefix(s string) string {
	const p = "file:///"
	for i := 0; i+len(p) <= len(s); i++ {
		if s[i:i+len(p)] == p {
			return s[len(p):]
		}
	}
	return s
}
