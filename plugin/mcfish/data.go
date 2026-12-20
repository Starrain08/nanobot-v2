package mcfish

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/zbpdata"
	"github.com/sirupsen/logrus"
)

const (
	mcfishCacheManifest = ".cache.json"
	// 24 小时做一次全量校验（防止图片单独更新而没有改 articlesInfo.json）。
	mcfishFullRefreshEvery = 24 * time.Hour
	mcfishFetchTimeout     = 30 * time.Second
	mcfishCacheWorkers     = 4
)

// 可注入点：测试时替换为本地假数据，避免依赖网络。
var (
	mcFishCacheRoot = func() string {
		dir := strings.TrimSuffix(engine.DataFolder(), "McFish/")
		if dir == "" {
			return "data"
		}
		return strings.TrimSuffix(dir, "/")
	}
	fetchMcFishRemote = func(name string) ([]byte, error) {
		return zbpdata.DownloadRace(mcfishFetchTimeout, zbpdata.RepoData, "McFish/"+name)
	}
)

var (
	cacheMu sync.Mutex
	dataMu  sync.RWMutex
)

type mcFishCacheManifest struct {
	LastFullRefresh time.Time `json:"last_full_refresh"`
	LastCheck       int64     `json:"last_check,omitempty"` // 上次访问远端 articlesInfo.json 的 Unix 秒
	Files           []string  `json:"files,omitempty"`
}

func mcFishCachePath(name string) string {
	return filepath.Join(mcFishCacheRoot(), "McFish", filepath.FromSlash(name))
}

func readMcFishCache(name string) ([]byte, error) {
	return os.ReadFile(mcFishCachePath(name))
}

// writeMcFishCache 原子写入缓存文件，避免下载中断留下半个文件。
func writeMcFishCache(name string, data []byte) error {
	dst := mcFishCachePath(name)
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(dst)+".part-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// mcFishCacheFiles 由 articlesInfo.json 推导插件需要的全部图片文件。
func mcFishCacheFiles(info *jsonInfo) []string {
	books := map[string]bool{"诱钓": true, "海之眷顾": true, "宝藏诅咒": true, "净化书": true}
	set := map[string]bool{"book.png": true, "ItemCSS.png": true}
	for _, it := range info.ArticleInfo {
		if it.Name == "" || books[it.Name] {
			continue
		}
		set[it.Name+".png"] = true
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// syncMcFishCache 一次触发全量缓存；已有缓存时直接使用，只做轻量更新检查：
//   - 最多每 6 小时拉一次 articlesInfo.json（小文件）对比本地；
//     有变化则写回并强制刷新全部图片；无变化则只补齐缺失文件；
//   - 每 24 小时做一次全量刷新，覆盖仅图片更新的情况；
//   - 离线/下载失败时使用本地已有缓存，不阻塞插件运行。
func syncMcFishCache() (metaChanged bool, err error) {
	cacheMu.Lock()
	defer cacheMu.Unlock()

	localMeta, localErr := readMcFishCache("articlesInfo.json")
	remoteMeta, remoteErr := fetchMcFishRemote("articlesInfo.json")
	metaChanged = false
	switch {
	case remoteErr != nil:
		if localErr != nil {
			return false, fmt.Errorf("下载 articlesInfo.json 失败: %w", remoteErr)
		}
		logrus.Warnf("[mcfish] 检查数据更新失败，使用本地缓存: %v", remoteErr)
	default:
		if localErr != nil || !bytes.Equal(localMeta, remoteMeta) {
			if err := writeMcFishCache("articlesInfo.json", remoteMeta); err != nil {
				return false, fmt.Errorf("写入 articlesInfo.json 失败: %w", err)
			}
			localMeta = remoteMeta
			metaChanged = true
		}
	}

	var info jsonInfo
	if err := json.Unmarshal(localMeta, &info); err != nil {
		return metaChanged, fmt.Errorf("解析 articlesInfo.json 失败: %w", err)
	}
	files := mcFishCacheFiles(&info)

	var mf mcFishCacheManifest
	if b, err := readMcFishCache(mcfishCacheManifest); err == nil {
		_ = json.Unmarshal(b, &mf)
	}
	fullRefresh := metaChanged || mf.LastFullRefresh.IsZero() ||
		time.Since(mf.LastFullRefresh) > mcfishFullRefreshEvery

	var (
		wg     sync.WaitGroup
		sem    = make(chan struct{}, mcfishCacheWorkers)
		failed atomic.Int32
	)
	for _, name := range files {
		if !fullRefresh {
			if st, err := os.Stat(mcFishCachePath(name)); err == nil && st.Size() > 0 {
				continue
			}
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(name string) {
			defer wg.Done()
			defer func() { <-sem }()
			data, err := fetchMcFishRemote(name)
			if err != nil {
				logrus.Warnf("[mcfish] 下载缓存 %s 失败: %v", name, err)
				failed.Add(1)
				return
			}
			if err := writeMcFishCache(name, data); err != nil {
				logrus.Warnf("[mcfish] 写入缓存 %s 失败: %v", name, err)
				failed.Add(1)
			}
		}(name)
	}
	wg.Wait()
	if failed.Load() == 0 {
		mf.LastFullRefresh = time.Now()
		mf.Files = files
	}
	if failed.Load() == 0 {
		if b, err := json.Marshal(mf); err == nil {
			_ = writeMcFishCache(mcfishCacheManifest, b)
		}
	} else if fullRefresh {
		logrus.Warnf("[mcfish] 缓存刷新完成但仍有 %d 个文件失败，下次启动会重试", failed.Load())
	}
	return metaChanged, nil
}

// ensureMcFishMeta 确保本地有可用的 articlesInfo.json：
// 已有本地缓存时立即返回（不阻塞命令），远端更新由后台 scheduleMcFishCacheCheck 检查；
// 仅首次完全没有本地数据时才同步拉取这份小文件。
func ensureMcFishMeta() error {
	if data, err := readMcFishCache("articlesInfo.json"); err == nil && len(data) > 0 {
		var info jsonInfo
		if json.Unmarshal(data, &info) == nil && len(info.ArticleInfo) > 0 {
			return nil
		}
	}
	data, err := fetchMcFishRemote("articlesInfo.json")
	if err != nil {
		return fmt.Errorf("下载 articlesInfo.json 失败: %w", err)
	}
	if err := writeMcFishCache("articlesInfo.json", data); err != nil {
		return fmt.Errorf("写入 articlesInfo.json 失败: %w", err)
	}
	return nil
}

// loadMcFishData 读取缓存文件；缺失时才走多镜像下载并落盘。
func loadMcFishData(name string) ([]byte, error) {
	if data, err := readMcFishCache(name); err == nil && len(data) > 0 {
		return data, nil
	}
	data, err := fetchMcFishRemote(name)
	if err != nil {
		return nil, fmt.Errorf("下载 McFish/%s 失败: %w", name, err)
	}
	if err := writeMcFishCache(name, data); err != nil {
		logrus.Warnf("[mcfish] 写入缓存 %s 失败: %v", name, err)
	}
	return data, nil
}

var (
	cacheCheckRunning atomic.Bool
	lastCacheCheck    atomic.Int64
	pendingReload     atomic.Bool
)

// 远端 articlesInfo.json 的检查间隔：数据更新频率低，没必要频繁请求镜像。
const mcfishCacheCheckInterval = 6 * time.Hour

// loadMcFishLastCheck 读取持久化的上次检查时间，避免 bot 重启后立刻再次访问远端。
func loadMcFishLastCheck() int64 {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	var mf mcFishCacheManifest
	if b, err := readMcFishCache(mcfishCacheManifest); err == nil {
		_ = json.Unmarshal(b, &mf)
	}
	return mf.LastCheck
}

// recordMcFishLastCheck 持久化本次检查时间（成功或失败都记录，避免离线时每次触发都重试）。
func recordMcFishLastCheck(ts int64) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	var mf mcFishCacheManifest
	if b, err := readMcFishCache(mcfishCacheManifest); err == nil {
		_ = json.Unmarshal(b, &mf)
	}
	mf.LastCheck = ts
	if b, err := json.Marshal(mf); err == nil {
		_ = writeMcFishCache(mcfishCacheManifest, b)
	}
}

// scheduleMcFishCacheCheck 在后台按间隔（默认 6 小时）检查 articlesInfo.json 是否有更新；
// 有更新时刷新缓存文件并标记 pendingReload，由下一次 getdb 安全重载内存数据。
func scheduleMcFishCacheCheck() {
	now := time.Now().Unix()
	if now-lastCacheCheck.Load() < int64(mcfishCacheCheckInterval.Seconds()) {
		return
	}
	if !cacheCheckRunning.CompareAndSwap(false, true) {
		return
	}
	lastCacheCheck.Store(now)
	go func() {
		defer cacheCheckRunning.Store(false)
		changed, err := syncMcFishCache()
		recordMcFishLastCheck(now)
		if err != nil {
			logrus.Warnf("[mcfish] 检查缓存更新失败: %v", err)
			return
		}
		if changed {
			pendingReload.Store(true)
			logrus.Infof("[mcfish] 检测到数据更新，缓存已刷新")
		}
	}()
}
