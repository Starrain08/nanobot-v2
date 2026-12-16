package score

// 签到出图提速相关的纯逻辑单测（不联网、不启插件）。
//
// 关键点：
//   1) 背景图预取池命中时不能再去下载；
//   2) 池子空了才回落到下载；
//   3) 头像字节/解码结果按天缓存；
//   4) 字体 face 复用（同一份数据只解析一次）。

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FloatTech/gg"
)

func TestBackgroundPoolHitAndFallback(t *testing.T) {
	calls := atomic.Int32{}
	bgSource = func(picFile string, uid int64) ([]byte, error) {
		calls.Add(1)
		return []byte("from-download"), nil
	}
	defer func() {
		bgSource = func(picFile string, uid int64) ([]byte, error) { return downloadBackground(picFile, uid) }
	}()

	// 池子里有货：直接命中，不该触发下载
	bgPool = make(chan []byte, 3)
	bgPool <- []byte("pooled")
	data, err := takeBackground("x.png", 1, 0)
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	if string(data) != "pooled" {
		t.Fatalf("应命中池子，得到 %q", data)
	}
	if calls.Load() != 0 {
		t.Fatalf("池子命中时不该下载，实际下载 %d 次", calls.Load())
	}

	// 池子空：回落到下载
	bgPool = make(chan []byte, 3)
	data, err = takeBackground("x.png", 1, 0)
	if err != nil || string(data) != "from-download" || calls.Load() != 1 {
		t.Fatalf("空池应回落下载: data=%q err=%v calls=%d", data, err, calls.Load())
	}
}

func TestAvatarBytesCache(t *testing.T) {
	// 造一张 1x1 PNG
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	uid := int64(424242)
	storeAvatarBytes(uid, buf.Bytes())
	if got := cachedAvatarBytes(uid); len(got) == 0 {
		t.Fatal("头像字节没缓存")
	}
	if _, ok := cachedAvatar(uid, buf.Bytes()); !ok {
		t.Fatal("头像解码失败")
	}
	// 再取一次应命中解码缓存（不会因重复解码报错）
	if _, ok := cachedAvatar(uid, buf.Bytes()); !ok {
		t.Fatal("二次解码应命中缓存")
	}
}

func TestFontFaceCache(t *testing.T) {
	data, err := readFirstFont()
	if err != nil {
		t.Skipf("没有本地字体可测: %v", err)
	}
	key := "unit-test-font"
	dc := gg.NewContext(10, 10)
	st := time.Now()
	if err := setFontFace(dc, key, data, 20); err != nil {
		t.Fatalf("setFontFace: %v", err)
	}
	first := time.Since(st)
	st = time.Now()
	if err := setFontFace(dc, key, data, 24); err != nil {
		t.Fatalf("setFontFace 二次: %v", err)
	}
	second := time.Since(st)
	t.Logf("首次 %v，命中缓存 %v", first.Round(time.Millisecond), second.Round(time.Millisecond))
	if _, ok := fontCache[key]; !ok {
		t.Fatal("字体没进缓存")
	}
}

// readFirstFont 读一个本地字体文件用于测试。
func readFirstFont() ([]byte, error) {
	for _, p := range []string{
		"../../data/Font/Impact.ttf",
		"data/Font/Impact.ttf",
	} {
		if b, err := os.ReadFile(p); err == nil {
			return b, nil
		}
	}
	return nil, os.ErrNotExist
}

// 图片格式校验：AVIF/webp/损坏数据都不能进池子。
func TestEnsureDecodableFormats(t *testing.T) {
	// 合法 PNG 原样通过
	pngData := func() []byte {
		img := image.NewRGBA(image.Rect(0, 0, 2, 2))
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}()
	if got := ensureDecodable(pngData); got == nil {
		t.Fatal("PNG 应通过")
	}
	// 垃圾数据必须被拒（返回 nil），否则落盘后绘制必失败
	if got := ensureDecodable([]byte("not an image at all")); got != nil {
		t.Fatalf("垃圾数据应被拒，得到 %d 字节", len(got))
	}
	// 伪造 AVIF 头：没有 ffmpeg 时应被拒
	avif := append([]byte{0, 0, 0, 0x1c}, []byte("ftypavif")...)
	avif = append(avif, make([]byte, 32)...)
	if got := ensureDecodable(avif); got != nil {
		if _, _, err := image.Decode(bytes.NewReader(got)); err != nil {
			t.Fatal("若返回了数据就必须是可解码的")
		}
	}
	// 空数据
	if ensureDecodable(nil) != nil {
		t.Fatal("空数据应返回 nil")
	}
}

func TestIsAVIF(t *testing.T) {
	if !isAVIF(append([]byte{0, 0, 0, 0x1c}, []byte("ftypavif")...)) {
		t.Fatal("AVIF magic 识别失败")
	}
	if isAVIF([]byte("GIF89a....")) {
		t.Fatal("GIF 不该被当成 AVIF")
	}
}

// 池容量可配。
func TestBgPoolSize(t *testing.T) {
	t.Setenv("NB_SCORE_BG_POOL", "")
	if n := bgPoolSize(); n != 20 {
		t.Fatalf("默认容量 = %d, want 20", n)
	}
	t.Setenv("NB_SCORE_BG_POOL", "50")
	if n := bgPoolSize(); n != 50 {
		t.Fatalf("配置容量 = %d, want 50", n)
	}
	t.Setenv("NB_SCORE_BG_POOL", "9999") // 越界回退默认
	if n := bgPoolSize(); n != 20 {
		t.Fatalf("越界应回退默认，得到 %d", n)
	}
}
