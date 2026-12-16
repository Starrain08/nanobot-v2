package xiaotu

// 只测纯函数，不触碰插件的 init（xiaotu 的 init 会在测试目录里铺素材）。

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

// TestMarkdownSizeHintKeepsAspect: 尺寸提示必须按原图比例，不能写死 800×600。
func TestMarkdownSizeHintKeepsAspect(t *testing.T) {
	// 1600×400（4:1）→ 宽度收到 800，高度按比例
	big := image.NewRGBA(image.Rect(0, 0, 1600, 400))
	var buf bytes.Buffer
	if err := png.Encode(&buf, big); err != nil {
		t.Fatal(err)
	}
	if w, h := markdownSizeHint(buf.Bytes()); w != 800 || h != 200 {
		t.Fatalf("hint = %dx%d, want 800x200 (4:1)", w, h)
	}

	// 小图保持原始尺寸
	small := image.NewRGBA(image.Rect(0, 0, 320, 240))
	buf.Reset()
	if err := png.Encode(&buf, small); err != nil {
		t.Fatal(err)
	}
	if w, h := markdownSizeHint(buf.Bytes()); w != 320 || h != 240 {
		t.Fatalf("small hint = %dx%d, want 320x240", w, h)
	}

	// 解不出来就不写尺寸，交给客户端按原图渲染
	if w, h := markdownSizeHint([]byte("not an image")); w != 0 || h != 0 {
		t.Fatalf("bad data hint = %dx%d, want 0x0", w, h)
	}
}
