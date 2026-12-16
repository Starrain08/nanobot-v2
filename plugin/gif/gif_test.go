package gif

// 移植验证：官方 API 下头像不再用 QQ 号拼 qlogo，而是直接下载给到的 URL。
// 这里用本地 HTTP 服务器模拟头像，跑一遍"只依赖头像、不依赖素材包"的处理链。

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 4), G: uint8(y * 4), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrepareFromURLsAndGrayscale(t *testing.T) {
	pic := tinyPNG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pic)
	}))
	defer srv.Close()

	// 插件把素材/用户图放在 datapath 下，这里指向临时目录
	old := datapath
	datapath = filepath.Join(t.TempDir(), "")
	defer func() { datapath = old }()

	c := newContext(1001, 1002)
	if err := c.prepareFromURLs(srv.URL, srv.URL); err != nil {
		t.Fatalf("下载头像失败: %v", err)
	}
	if _, err := os.Stat(c.headimgsdir[0]); err != nil {
		t.Fatalf("头像没落盘: %v", err)
	}

	// 灰度只依赖头像，不依赖素材包：能出图就说明移植后的链路可用
	out, err := grayscale(c)
	if err != nil {
		t.Fatalf("灰度处理失败: %v", err)
	}
	path := strings.TrimPrefix(out, "file:///")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("输出文件不存在: %v", err)
	}
	if len(data) < 8 || string(data[1:4]) != "PNG" {
		t.Fatalf("输出不是 PNG: %d bytes", len(data))
	}
}

func TestCommandMapCoverage(t *testing.T) {
	for _, want := range []string{"爬", "摸", "撕", "灰度", "反色", "负片", "旋转"} {
		if _, ok := cmdMap[want]; !ok {
			t.Fatalf("缺少命令 %q", want)
		}
	}
	if len(cmdMap) < 80 {
		t.Fatalf("命令数量偏少: %d", len(cmdMap))
	}
}

// 素材源要有兜底顺序，不能只写死一个。
//
// 2026-12 实测：ghproxy / gh-proxy / 旧 gitea 全部返回 530，jsDelivr 时通时断，
// 反而 raw.githubusercontent 最稳（58KB 素材约 1 秒，偶发重置但重试即可）。
// 所以顺序改成 raw 优先，代理兜底。
func TestMaterialSourcesHaveFallback(t *testing.T) {
	if len(materialURLs) < 3 {
		t.Fatalf("素材源没有兜底: %v", materialURLs)
	}
	if !strings.Contains(materialURLs[0], "raw.githubusercontent.com/FloatTech/zbp-gif-materials") {
		t.Fatalf("主素材源应指向官方素材仓库的 raw 地址: %s", materialURLs[0])
	}
	hasProxy := false
	for _, u := range materialURLs {
		if strings.Contains(u, "ghproxy") || strings.Contains(u, "gh-proxy") {
			hasProxy = true
		}
	}
	if !hasProxy {
		t.Fatalf("缺少 GitHub 代理兜底: %v", materialURLs)
	}
}
