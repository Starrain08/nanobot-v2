package prefetch

// 首次启动的公共数据预热。
//
// floatbox 的 GetLazyData 只能串行地等一个数据源：先试 GitHub（网络不好时白等
// 一分钟），再退回 gitea 镜像。插件初始化时各自等各自的那份数据，加起来就是
// 「第一次启动特别慢」。
//
// 这里在后台把常用的大文件并行拉一遍：多个镜像同时建连，谁先成功用谁，直接写
// 到 floatbox 期望的位置。之后插件调用 GetLazyData 时发现文件已存在，不再联网。
//
// 定位是「降低首次启动/首次画图的等待」，不是离线兜底：机器人本来就离不开网络，
// 所以下载失败一律打 Warn，交给插件的懒加载再试。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// 多个镜像同时竞速：哪个先返回完整文件就用哪个。
//
// 顺序按实测速度排（11.9MB 字体：gh-proxy 437KB/s、ghproxy.net 278KB/s，
// gitea.seku.su 常常 60 秒都下不完，jsDelivr 在国内时通时不通）。竞速与顺序
// 无关，但把它放前面能让 Cancel 更早发生、少浪费带宽。
var mirrors = []string{
	"https://gh-proxy.com/https://raw.githubusercontent.com/FloatTech/zbpdata/main/",
	"https://ghproxy.net/https://raw.githubusercontent.com/FloatTech/zbpdata/main/",
	"https://gitea.seku.su/fumiama/zbpdata/raw/branch/main/",
	"https://cdn.jsdelivr.net/gh/FloatTech/zbpdata@main/",
}

// warmFiles 是 data/ 下的相对路径（与 floatbox 的 lazystorage 一致）。
// 只列本仓库插件真正会读的文件（grep GetLazyData 得到），多一个都是浪费带宽。
var warmFiles = []string{
	// control 的服务卡片/字体渲染，几乎所有管理命令都会碰到
	"Control/plugins.db",
	"Control/kanban.png",
	"Control/zbpuwu.png",
	// 字体：score/qqwife/mcfish 画图用，体积最大（合计约 45MB）
	"Font/FOT-Yuruka Std.ttf",
	"Font/GlowSansSC-Normal-ExtraBold.ttf",
	"Font/regular.ttf",
	"Font/regular-bold.ttf",
	"Font/Impact.ttf",
	"Font/MaokenZhuyuanTi.ttf",
	// 钓鱼数据
	"McFish/articlesInfo.json",
}

var client = &http.Client{Timeout: 5 * time.Minute}

// Start 启动后台预热（幂等，不阻塞启动）。
func Start(dataDir string, files ...string) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logrus.Warnln("[prefetch] 预热异常:", r)
			}
		}()
		start := time.Now()
		ok, failed := run(dataDir, files...)
		if d := time.Since(start); d > time.Second {
			logrus.Infof("[prefetch] 公共数据预热完成：就绪 %d，失败 %d，用时 %s",
				ok, failed, d.Round(time.Millisecond))
		}
	}()
}

// Run 同步预热，给 `nanobot -prefetch` 用：启动前在同一个进程里把数据拉齐。
//
// 这一步单独成进程的意义：control 的 init 会同步下载字体/素材，没法在 main 里
// 抢先；但种子素材随包发布后 init 已经不再联网，剩下的字体由 -prefetch 主动拉，
// 之后正式启动时都是本地命中。
func Run(dataDir string, files ...string) (ok, failed int) {
	return run(dataDir, files...)
}

// run 并行预热，返回成功/失败数量。
func run(dataDir string, files ...string) (ok, failed int) {
	list := warmFiles
	if len(files) > 0 {
		list = files
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3) // 同时最多 3 个文件：既并行又不至于把慢网抢干
	for _, rel := range list {
		dst := filepath.Join(dataDir, rel)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(rel, dst string) {
			defer wg.Done()
			defer func() { <-sem }()
			t0 := time.Now()
			if err := fetch(rel, dst); err != nil {
				// 机器人必须联网运行，下载失败就是真问题，打到 Warn 而不是吞掉。
				logrus.Warnf("[prefetch] %s 下载失败（将在插件首次使用时重试）: %v", rel, err)
				mu.Lock()
				failed++
				mu.Unlock()
				return
			}
			if st, err := os.Stat(dst); err == nil {
				logrus.Infof("[prefetch] 已就绪 %s（%.1fMB，%s）",
					rel, float64(st.Size())/1e6, time.Since(t0).Round(time.Millisecond))
			}
			mu.Lock()
			ok++
			mu.Unlock()
		}(rel, dst)
	}
	wg.Wait()
	return ok, failed
}

// fetch 让多个镜像竞速，第一个成功的写入 dst。
func fetch(rel, dst string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, len(mirrors))
	for _, m := range mirrors {
		go func(base string) {
			data, err := download(ctx, base+rel)
			ch <- result{data, err}
		}(m)
	}

	var lastErr error
	for i := 0; i < len(mirrors); i++ {
		select {
		case r := <-ch:
			if r.err != nil || len(r.data) == 0 {
				lastErr = r.err
				continue
			}
			cancel() // 其它镜像不用再跑了
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			tmp := dst + ".part"
			if err := os.WriteFile(tmp, r.data, 0o644); err != nil {
				return err
			}
			return os.Rename(tmp, dst)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all mirrors returned empty")
	}
	return lastErr
}

func download(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}
