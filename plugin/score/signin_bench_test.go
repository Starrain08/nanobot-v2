//go:build live

package score

// 量一下"每人每天第一次签到"的关键路径耗时：
//  1) 首次 initPic（下载头像 + 背景）
//  2) 再次 initPic（命中当天缓存）
//  3) 首次/再次绘制（字体解析是否已缓存）
//
//	go test -tags live ./plugin/score -run TestSignInFirstDrawTiming -v -timeout 10m

import (
	"os"
	"testing"
	"time"

	"github.com/FloatTech/floatbox/file"
)

func TestSignInFirstDrawTiming(t *testing.T) {
	cachePath := engine.DataFolder() + "cache/"
	_ = os.MkdirAll(cachePath, 0o777)
	uid := int64(123456789)
	picFile := cachePath + "bench" + time.Now().Format("20060102") + ".png"
	_ = os.Remove(picFile)

	// 等预取池有货（模拟"机器人启动后过一会儿才有人签到"的真实情况）
	for i := 0; i < 40 && len(bgPool) == 0; i++ {
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("预取池备货 %d 张", len(bgPool))

	st := time.Now()
	if _, err := initPic(picFile, uid); err != nil {
		t.Fatalf("首次 initPic: %v", err)
	}
	first := time.Since(st)

	st = time.Now()
	if _, err := initPic(picFile, uid); err != nil {
		t.Fatalf("二次 initPic: %v", err)
	}
	second := time.Since(st)

	a := &scdata{
		picfile: picFile, uid: uid, nickname: "基准",
		inc: 5, score: 100, level: 3, rank: 2,
	}
	st = time.Now()
	img, err := drawScore16(a)
	if err != nil {
		t.Fatalf("首绘: %v", err)
	}
	draw1 := time.Since(st)
	st = time.Now()
	if _, err = drawScore16(a); err != nil {
		t.Fatalf("二绘: %v", err)
	}
	draw2 := time.Since(st)

	t.Logf("initPic 首次=%v 二次=%v", first.Round(time.Millisecond), second.Round(time.Millisecond))
	t.Logf("绘制 首次=%v 二次=%v（%v）", draw1.Round(time.Millisecond), draw2.Round(time.Millisecond), img.Bounds().Size())
	t.Logf("字体已缓存: %d 个", len(fontCache))
	if !file.IsExist(picFile) {
		t.Fatal("背景没落盘")
	}
	_ = os.Remove(picFile)
}
