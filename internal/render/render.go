// Package render turns text into PNG using a local font.
//
// The ZeroBot ecosystem normally reaches for zbputils' renderer, which downloads
// fonts and card assets on first use and panics when the network is unavailable.
// This package keeps rendering deterministic: it resolves a font from the
// environment, a bundled file, or the operating system, and returns an error
// instead of panicking when none is found.
package render

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/FloatTech/gg"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
)

// Options controls the bitmap size and palette.
type Options struct {
	Width    int     // canvas width in pixels (default 720)
	FontSize float64 // points (default 28)
	Padding  int     // inner margin (default 24)
	BG       string  // hex, default "#ffffff"
	FG       string  // hex, default "#1f2328"
	Accent   string  // hex for the title, default "#0969da"
}

func (o Options) withDefaults() Options {
	if o.Width <= 0 {
		o.Width = 720
	}
	if o.FontSize <= 0 {
		o.FontSize = 28
	}
	if o.Padding <= 0 {
		o.Padding = 24
	}
	if o.BG == "" {
		o.BG = "#ffffff"
	}
	if o.FG == "" {
		o.FG = "#1f2328"
	}
	if o.Accent == "" {
		o.Accent = "#0969da"
	}
	return o
}

// FontPath resolves the first usable font, in this order:
//
//	$NB_FONT                      explicit override
//	data/Font/*.ttf|*.ttc         project-local fonts
//	platform defaults             msyh/simhei (Windows), Noto/DejaVu (Unix)
func FontPath(dataDir string) (string, error) {
	if p := os.Getenv("NB_FONT"); p != "" {
		if isFile(p) {
			return p, nil
		}
		return "", fmt.Errorf("NB_FONT points to a missing file: %s", p)
	}
	if dataDir != "" {
		for _, pat := range []string{"*.ttf", "*.ttc", "*.otf"} {
			matches, _ := filepath.Glob(filepath.Join(dataDir, pat))
			for _, m := range matches {
				return m, nil
			}
		}
	}
	var candidates []string
	if runtime.GOOS == "windows" {
		root := os.Getenv("WINDIR")
		if root == "" {
			root = `C:\Windows`
		}
		fonts := filepath.Join(root, "Fonts")
		candidates = []string{
			filepath.Join(fonts, "simhei.ttf"),
			filepath.Join(fonts, "msyh.ttc"),
			filepath.Join(fonts, "msyhbd.ttc"),
			filepath.Join(fonts, "simsun.ttc"),
		}
	} else {
		candidates = []string{
			"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
			"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
			"/System/Library/Fonts/PingFang.ttc",
		}
	}
	for _, c := range candidates {
		if isFile(c) {
			return c, nil
		}
	}
	return "", fmt.Errorf("no usable font found (set NB_FONT=<path to a .ttf/.ttc>)")
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// loadFace opens a font, handling TrueType collections (.ttc) by taking the
// first face — gg's LoadFontFace only parses single fonts.
func loadFace(path string, size float64) (font.Face, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f *opentype.Font
	if len(data) > 4 && string(data[:4]) == "ttcf" {
		coll, err := opentype.ParseCollection(data)
		if err != nil {
			return nil, fmt.Errorf("parse collection %s: %w", path, err)
		}
		if coll.NumFonts() == 0 {
			return nil, fmt.Errorf("empty collection: %s", path)
		}
		f, err = coll.Font(0)
		if err != nil {
			return nil, err
		}
	} else {
		f, err = opentype.Parse(data)
		if err != nil {
			return nil, fmt.Errorf("parse font %s: %w", path, err)
		}
	}
	return opentype.NewFace(f, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingNone,
	})
}

// Text renders wrapped text as a PNG.
func Text(s string, opt Options, dataDir string) ([]byte, error) {
	opt = opt.withDefaults()
	path, err := FontPath(dataDir)
	if err != nil {
		return nil, err
	}
	face, err := loadFace(path, opt.FontSize)
	if err != nil {
		return nil, err
	}
	defer face.Close()

	inner := float64(opt.Width - 2*opt.Padding)
	probe := gg.NewContext(opt.Width, 10)
	probe.SetFontFace(face)
	text := strings.Join(probe.WordWrap(s, inner), "\n")
	_, height := probe.MeasureMultilineString(text, 1.4)

	return draw(opt, func(dc *gg.Context) {
		dc.SetFontFace(face)
		dc.SetHexColor(opt.FG)
		dc.DrawStringWrapped(text,
			float64(opt.Padding), float64(opt.Padding)+opt.FontSize, // x,y
			0, 0, inner, 1.4, gg.AlignLeft) // ax,ay,width,lineSpacing,align
	}, int(height)+2*opt.Padding+int(opt.FontSize))
}

// Card renders a title plus one line per row, with a status glyph preserved.
func Card(title string, rows []string, opt Options, dataDir string) ([]byte, error) {
	opt = opt.withDefaults()
	path, err := FontPath(dataDir)
	if err != nil {
		return nil, err
	}
	face, err := loadFace(path, opt.FontSize)
	if err != nil {
		return nil, err
	}
	defer face.Close()
	titleFace, err := loadFace(path, opt.FontSize*1.25)
	if err != nil {
		return nil, err
	}
	defer titleFace.Close()

	lineH := opt.FontSize * 1.5
	inner := float64(opt.Width - 2*opt.Padding)
	height := int(float64(opt.Padding)*2 + opt.FontSize*1.25*1.5 + lineH*float64(len(rows)))

	return draw(opt, func(dc *gg.Context) {
		dc.SetFontFace(titleFace)
		dc.SetHexColor(opt.Accent)
		y := float64(opt.Padding) + opt.FontSize*1.25
		dc.DrawStringAnchored(title, float64(opt.Padding), y, 0, 0.35)

		dc.SetFontFace(face)
		dc.SetHexColor(opt.FG)
		y += lineH
		for _, r := range rows {
			line := r
			// Truncate pathological rows instead of overflowing the canvas.
			for w, _ := dc.MeasureString(line); w > inner && len(line) > 1; w, _ = dc.MeasureString(line) {
				line = line[:len(line)-1]
			}
			dc.DrawStringAnchored(line, float64(opt.Padding), y, 0, 0.35)
			y += lineH
		}
	}, height)
}

// draw builds the canvas, runs the paint callback and encodes a PNG.
func draw(opt Options, paint func(*gg.Context), height int) ([]byte, error) {
	if height < 1 {
		height = 1
	}
	dc := gg.NewContext(opt.Width, height)
	dc.SetHexColor(opt.BG)
	dc.Clear()
	paint(dc)
	var buf bytes.Buffer
	if err := dc.EncodePNG(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
