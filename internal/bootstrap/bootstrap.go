// Package bootstrap tunes third-party startup behaviour before those packages
// initialize.
//
// 背景：zbputils/control 的 init() 会同步下载 6 个素材（kanban.png、zbpuwu.png、
// 4 个字体）。floatbox 的 GetLazyData 先试 GitHub 原始地址、**超时 1 分钟**才退
// 镜像，而且 6 个素材是串行的，最坏情况首次启动要 6 分钟，全程只有 timeout 警告。
//
// ZeroBot-Plugin 用 -mirror 把 GitHub 那一步关掉；基座把这件事做成默认行为，
// 并且把 6 个素材改成并行下载，首次启动的时间从"6 × 1 分钟"降到"最慢那个文件"。
package bootstrap

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/FloatTech/floatbox/file"
	"github.com/sirupsen/logrus"
)

// controlAssets 是 zbputils/control 的 init 会同步拉取的素材，
// 路径与 floatbox 的要求一致（data/ 之后首字母大写）。
var controlAssets = []string{
	"data/Control/kanban.png",
	"data/Control/zbpuwu.png",
	"data/Font/GlowSansSC-Normal-ExtraBold.ttf",
	"data/Font/Impact.ttf",
	"data/Font/Torus-Regular.otf",
	"data/Font/FOT-Yuruka Std.ttf",
}

// mirror 是 floatbox 使用的镜像站（与它内部的 mirrordataurl 保持一致）。
const mirror = "https://gitea.seku.su/fumiama/zbpdata/raw/branch/main/"

func init() {
	// NB_MIRROR_ONLY=0 恢复"先试 GitHub"的原始行为，便于排查镜像问题。
	if os.Getenv("NB_MIRROR_ONLY") == "0" {
		return
	}
	file.SkipOriginal = true

	// NB_PREFETCH=0 关闭并行预取（退回 control 自己的串行下载）。
	// 测试进程不下载素材：CI 里跑 40MB 的预取没有意义。
	if os.Getenv("NB_PREFETCH") == "0" || inTest() {
		return
	}
	prefetch()
}

// inTest reports whether this process is a `go test` binary.
func inTest() bool {
	return strings.HasSuffix(os.Args[0], ".test") || strings.HasSuffix(os.Args[0], ".test.exe")
}

// prefetch downloads the missing control assets concurrently.
//
// 超时就放弃：缺的文件仍会由 control 自己的 init 按原流程取，不影响正确性。
func prefetch() {
	var wg sync.WaitGroup
	for _, path := range controlAssets {
		if file.IsExist(path) {
			continue
		}
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return
			}
			u := mirror + strings.TrimPrefix(p, "data/") + "?inline=true"
			start := time.Now()
			if err := file.DownloadTo(u, p); err != nil {
				logrus.Warnf("[bootstrap] 预取 %s 失败: %v", p, err)
				return
			}
			logrus.Infof("[bootstrap] 素材就绪 %s (%d 字节, %s)", p, file.Size(p), time.Since(start).Round(time.Millisecond))
		}(path)
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timeout := 5 * time.Minute
	if v := os.Getenv("NB_PREFETCH_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			timeout = d
		}
	}
	select {
	case <-done:
	case <-time.After(timeout):
		logrus.Warnln("[bootstrap] 素材预取超时，剩余素材交给 control 自行下载")
	}
}
