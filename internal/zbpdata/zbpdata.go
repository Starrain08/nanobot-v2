// Package zbpdata 取 ZeroBot-Plugin 的公共素材（Tarot/Wife 等），带本地缓存。
//
// 为什么不直接用 zbputils 的 GetLazyData：它要先下一份 md5 索引再来校验，
// 而镜像站的索引路径经常变（实测 404），一旦失败整条链路就卡住，插件表现为
// "发了指令没反应"。这里只做"下载 + 缓存"两件事，失败立刻返回错误，由插件
// 决定降级方式。
package zbpdata

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Repo 是数据仓的类别。
type Repo int

const (
	// RepoData 是 zbpdata（Tarot 等）。
	RepoData Repo = iota
	// RepoWife 是 zbpwife（老婆图）。
	RepoWife
)

// 每个仓库的两个源：**gitea 镜像优先**，GitHub 原始地址兜底。
//
// 实测（国内网络）：镜像 112KB/s，GitHub raw 25-33KB/s；塔罗牌图约 1.6MB，
// 走 GitHub 要 60 秒以上，必然超时。镜像也失败时才回退 GitHub。
var bases = map[Repo][]string{
	RepoData: {
		"https://gh-proxy.com/https://raw.githubusercontent.com/FloatTech/zbpdata/main/",
		"https://ghproxy.net/https://raw.githubusercontent.com/FloatTech/zbpdata/main/",
		"https://gitea.seku.su/fumiama/zbpdata/raw/branch/main/",
		"https://cdn.jsdelivr.net/gh/FloatTech/zbpdata@main/",
		"https://raw.githubusercontent.com/FloatTech/zbpdata/main/",
	},
	RepoWife: {
		"https://gh-proxy.com/https://raw.githubusercontent.com/FloatTech/zbpwife/main/",
		"https://ghproxy.net/https://raw.githubusercontent.com/FloatTech/zbpwife/main/",
		"https://gitea.seku.su/fumiama/zbpwife/raw/branch/main/",
		"https://cdn.jsdelivr.net/gh/FloatTech/zbpwife@main/",
		"https://raw.githubusercontent.com/FloatTech/zbpwife/main/",
	},
}

// maxBytes 是单个文件的大小上限（图片也不该超过这个数）。
const maxBytes = 32 << 20

var client = &http.Client{Timeout: 150 * time.Second}

// attemptsPerBase：每个数据源重试次数。GitHub raw 在本机偶发连接重置，
// 一次失败就换镜像会显得"时好时坏"，多试一次能覆盖大部分抖动。
const attemptsPerBase = 1

// Get 取本地缓存（localPath，相对 dataDir）；没有就按 remotePath 下载并落盘。
//
// 两个路径要分开传：tarot 的本地目录是 data/Tarot/ 而仓库路径也是 Tarot/…，
// wife 的本地目录是 data/Wife/ 但仓库里图片在 wives/…、元数据直接在根目录。
//
//	localPath  = "Tarot/Reverse/MajorArcana/11.png"  remotePath = "Tarot/Reverse/MajorArcana/11.png"
//	localPath  = "Wife/wife.json"                    remotePath = "wife.json"
func Get(dataDir string, repo Repo, localPath, remotePath string) ([]byte, error) {
	return GetWithTimeout(0, dataDir, repo, localPath, remotePath)
}

// GetWithTimeout 与 Get 相同，但下载阶段的单次超时可调；timeout<=0 时用默认值。
//
// 插件发图不该被慢网络拖住整条回复：wife 用 20s 上限，超时就走降级文案。
func GetWithTimeout(timeout time.Duration, dataDir string, repo Repo, localPath, remotePath string) ([]byte, error) {
	if dataDir == "" {
		dataDir = "data"
	}
	local := filepath.Join(dataDir, filepath.FromSlash(localPath))
	if data, err := os.ReadFile(local); err == nil && len(data) > 0 {
		return data, nil
	}
	data, err := downloadWithTimeout(repo, remotePath, timeout)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return data, nil // 存不下也照样返回数据
	}
	if err := os.WriteFile(local, data, 0o644); err != nil {
		return data, nil
	}
	return data, nil
}

// GetRace 与 Get 相同，但下载阶段**并发竞速所有镜像**，先成功者胜出。
//
// 用于批量预热/首图加载：单个镜像 100KB/s 时，5 个源竞速通常能到几百 KB/s。
func GetRace(dataDir string, repo Repo, localPath, remotePath string, timeout time.Duration) ([]byte, error) {
	if dataDir == "" {
		dataDir = "data"
	}
	local := filepath.Join(dataDir, filepath.FromSlash(localPath))
	if data, err := os.ReadFile(local); err == nil && len(data) > 0 {
		return data, nil
	}
	data, err := DownloadRace(timeout, repo, remotePath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err == nil {
		_ = os.WriteFile(local, data, 0o644)
	}
	return data, nil
}

// DownloadRace 并发请求所有镜像，返回第一个成功的结果。
func DownloadRace(timeout time.Duration, repo Repo, name string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	urls := bases[repo]
	if len(urls) == 0 {
		return nil, errors.New("没有可用的数据源")
	}
	type result struct {
		data []byte
		err  error
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan result, len(urls))
	for _, base := range urls {
		go func(base string) {
			cctx, ccancel := context.WithTimeout(ctx, timeout)
			defer ccancel()
			data, err := fetch(cctx, base+name)
			ch <- result{data, err}
		}(base)
	}
	var lastErr error
	for range urls {
		r := <-ch
		if r.err == nil {
			cancel()
			return r.data, nil
		}
		lastErr = r.err
	}
	return nil, lastErr
}

// Download 只下载不缓存（内存里用，比如图标）。
func Download(repo Repo, name string) ([]byte, error) {
	return downloadWithTimeout(repo, name, 0)
}

// DownloadWithTimeout 是带超时的 Download。
func DownloadWithTimeout(timeout time.Duration, repo Repo, name string) ([]byte, error) {
	return downloadWithTimeout(repo, name, timeout)
}

func download(repo Repo, name string) ([]byte, error) {
	return downloadWithTimeout(repo, name, 0)
}

func downloadWithTimeout(repo Repo, name string, timeout time.Duration) ([]byte, error) {
	if timeout <= 0 {
		timeout = 150 * time.Second
	}
	var lastErr error
	for _, base := range bases[repo] {
		u := base + name
		for i := 0; i < attemptsPerBase; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			data, err := fetch(ctx, u)
			cancel()
			if err == nil {
				return data, nil
			}
			lastErr = err
			time.Sleep(300 * time.Millisecond)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的数据源")
	}
	return nil, lastErr
}

func fetch(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "nanobot-v2/zbpdata")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s 返回 %d", u, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("%s 超过 %d MB", u, maxBytes>>20)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%s 内容为空", u)
	}
	return data, nil
}
