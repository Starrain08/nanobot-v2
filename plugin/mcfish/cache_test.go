package mcfish

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestEnsureMcFishCacheFullThenUpdate(t *testing.T) {
	oldRoot, oldFetch := mcFishCacheRoot, fetchMcFishRemote
	t.Cleanup(func() { mcFishCacheRoot, fetchMcFishRemote = oldRoot, oldFetch })
	root := t.TempDir()
	mcFishCacheRoot = func() string { return filepath.Join(root, "data") }

	metaV1, _ := json.Marshal(jsonInfo{
		ZoneInfo: []zoneInfo{{Name: "fish", Probability: 100}},
		ArticleInfo: []articleInfo{
			{Name: "鳕鱼", Type: "fish", Probability: 100, Price: 10},
		},
	})
	metaV2, _ := json.Marshal(jsonInfo{
		ZoneInfo: []zoneInfo{{Name: "fish", Probability: 100}},
		ArticleInfo: []articleInfo{
			{Name: "鳕鱼", Type: "fish", Probability: 50, Price: 10},
			{Name: "鲑鱼", Type: "fish", Probability: 50, Price: 50},
		},
	})

	var mu sync.Mutex
	remoteMeta := metaV1
	fetches := map[string]int{}
	fetch := func(name string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		fetches[name]++
		if name == "articlesInfo.json" {
			return remoteMeta, nil
		}
		return []byte("png:" + name), nil
	}
	fetchMcFishRemote = fetch

	// 第一次触发：全量缓存（articlesInfo + 所有道具图）。
	if _, err := syncMcFishCache(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"articlesInfo.json", "book.png", "ItemCSS.png", "鳕鱼.png"} {
		if f, err := os.Stat(mcFishCachePath(name)); err != nil || f.Size() == 0 {
			t.Fatalf("首次未缓存 %s: %v", name, err)
		}
	}
	if fetches["book.png"] != 1 || fetches["鳕鱼.png"] != 1 {
		t.Fatalf("首次下载次数异常: %v", fetches)
	}

	// 第二次触发（模拟下一次启动）：只做 articlesInfo 更新检查，图片直接走缓存。
	mu.Lock()
	for k := range fetches {
		fetches[k] = 0
	}
	mu.Unlock()
	if _, err := syncMcFishCache(); err != nil {
		t.Fatal(err)
	}
	if fetches["articlesInfo.json"] != 1 || fetches["book.png"] != 0 || fetches["鳕鱼.png"] != 0 {
		t.Fatalf("第二次触发不应重新下载图片: %v", fetches)
	}

	// 远端 articlesInfo 更新：写回并刷新全部图片，新增鲑鱼图。
	mu.Lock()
	remoteMeta = metaV2
	for k := range fetches {
		fetches[k] = 0
	}
	mu.Unlock()
	if _, err := syncMcFishCache(); err != nil {
		t.Fatal(err)
	}
	if fetches["鲑鱼.png"] != 1 || fetches["鳕鱼.png"] != 1 {
		t.Fatalf("元数据更新后应刷新图片: %v", fetches)
	}
	if _, err := os.Stat(mcFishCachePath("鲑鱼.png")); err != nil {
		t.Fatalf("新增图片未落地: %v", err)
	}

	// 只缺失一张图且元数据未变：只补缺的那张。
	if err := os.Remove(mcFishCachePath("鳕鱼.png")); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for k := range fetches {
		fetches[k] = 0
	}
	mu.Unlock()
	if _, err := syncMcFishCache(); err != nil {
		t.Fatal(err)
	}
	if fetches["鳕鱼.png"] != 1 || fetches["book.png"] != 0 || fetches["ItemCSS.png"] != 0 {
		t.Fatalf("缺文件时应只补缺: %v", fetches)
	}

	// 离线：使用本地缓存，不返回错误。
	fetchMcFishRemote = func(name string) ([]byte, error) { return nil, errors.New("offline") }
	if _, err := syncMcFishCache(); err != nil {
		t.Fatalf("离线时应回退本地缓存: %v", err)
	}
}

func TestMcFishCacheCheckThrottleAndPersistence(t *testing.T) {
	oldRoot, oldFetch := mcFishCacheRoot, fetchMcFishRemote
	oldLast := lastCacheCheck.Load()
	t.Cleanup(func() {
		mcFishCacheRoot, fetchMcFishRemote = oldRoot, oldFetch
		lastCacheCheck.Store(oldLast)
	})
	root := t.TempDir()
	mcFishCacheRoot = func() string { return filepath.Join(root, "data") }

	// 距上次检查不足 6 小时：schedule 不应触发远端请求。
	fetches := 0
	mu := sync.Mutex{}
	fetchMcFishRemote = func(name string) ([]byte, error) {
		mu.Lock()
		fetches++
		mu.Unlock()
		return nil, errors.New("should not be called")
	}
	now := time.Now().Unix()
	recordMcFishLastCheck(now)
	if got := loadMcFishLastCheck(); got != now {
		t.Fatalf("lastCheck = %d, want %d", got, now)
	}
	lastCacheCheck.Store(now)
	scheduleMcFishCacheCheck()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	got := fetches
	mu.Unlock()
	if got != 0 {
		t.Fatalf("6 小时内仍触发了 %d 次远端检查", got)
	}
}
