package render

// Rendering must be deterministic and must never panic when no font exists —
// the ZeroBot ecosystem's renderer panics in that case.

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestFontPathResolves(t *testing.T) {
	p, err := FontPath("data/Font")
	if err != nil {
		t.Skipf("no system font available: %v", err)
	}
	if p == "" {
		t.Fatal("empty font path")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("resolved font missing: %v", err)
	}
	t.Logf("font = %s", p)
}

func TestFontPathOverrideMissing(t *testing.T) {
	t.Setenv("NB_FONT", filepath.Join(t.TempDir(), "nope.ttf"))
	if _, err := FontPath(""); err == nil {
		t.Fatal("missing NB_FONT should error, not silently fall back")
	}
}

func TestRenderTextPNG(t *testing.T) {
	if _, err := FontPath("data/Font"); err != nil {
		t.Skip("no font")
	}
	data, err := Text("你好，nanobot\n第二行文本 wrapping test", Options{Width: 480, FontSize: 24}, "data/Font")
	if err != nil {
		t.Fatalf("Text: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("not a valid PNG: %v", err)
	}
	if img.Bounds().Dx() != 480 {
		t.Fatalf("width = %d, want 480", img.Bounds().Dx())
	}
	if img.Bounds().Dy() < 40 {
		t.Fatalf("height too small: %d", img.Bounds().Dy())
	}
}

func TestRenderCardPNG(t *testing.T) {
	if _, err := FontPath("data/Font"); err != nil {
		t.Skip("no font")
	}
	data, err := Card("服务列表", []string{"1. base16384 — 加解密", "2. choose — 选择"}, Options{}, "data/Font")
	if err != nil {
		t.Fatalf("Card: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("not a valid PNG: %v", err)
	}
	if img.Bounds().Dx() != 720 {
		t.Fatalf("width = %d", img.Bounds().Dx())
	}
}

// TestRenderWithoutFontReturnsError is the important behavioural guarantee.
func TestRenderWithoutFontReturnsError(t *testing.T) {
	t.Setenv("NB_FONT", filepath.Join(t.TempDir(), "missing.ttf"))
	if _, err := Text("hi", Options{}, ""); err == nil {
		t.Fatal("expected an error, got a render")
	}
}
