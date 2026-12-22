package nb

// 素材库配额管理：P2 水位主动清理、P1 撞限兜底、P3 用量快照。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// newQuotaBot 起一个带指定素材库上限的 Bot。
func newQuotaBot(t *testing.T, quota int) (*Bot, *fakeplatform.Platform) {
	t.Helper()
	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	fp.MediaQuota = quota
	b, err := New(Config{
		AppID: "7301", Secret: "s", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none", MediaQuota: quota,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, fp
}

// TestMediaUsageStartsUnknown: 未校准时 total 标记为未知。
func TestMediaUsageStartsUnknown(t *testing.T) {
	b, _ := newQuotaBot(t, 10)
	u := b.MediaUsage()
	if u.Known {
		t.Fatalf("fresh bot should not know total: %+v", u)
	}
	if u.Quota != 10 || u.HighWater != 8 || u.Target != 7 || u.HardTarget != 6 {
		t.Fatalf("watermarks = %+v", u)
	}
}

// TestMediaWatermarkSweeps: 用量到 85% 时主动清理到 70%。
func TestMediaWatermarkSweeps(t *testing.T) {
	b, _ := newQuotaBot(t, 10)
	ctx := context.Background()

	// 上传 8 张（= 水位）
	for i := 0; i < 8; i++ {
		data := []byte(fmt.Sprintf("img-%02d-filler", i))
		if _, err := b.ResolveMediaImage(ctx, fmt.Sprintf("a%d.png", i), data); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	// 再传一张会先触发清理（到 7）再上传 → 总数仍应 ≤ 8
	if _, err := b.ResolveMediaImage(ctx, "overflow.png", []byte("overflow-filler")); err != nil {
		t.Fatalf("overflow upload: %v", err)
	}

	u := b.MediaUsage()
	if !u.Known {
		t.Fatal("usage should be known after uploads")
	}
	if u.Total > 8 {
		t.Fatalf("watermark sweep did not run: total=%d", u.Total)
	}
	if u.Evicted == 0 {
		t.Fatalf("expected some evicted images, usage=%+v", u)
	}
}

// TestMediaQuotaFallback: 撞上 40035007 时强制清理后重试成功。
func TestMediaQuotaFallback(t *testing.T) {
	b, fp := newQuotaBot(t, 5)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		data := []byte(fmt.Sprintf("fill-%02d", i))
		if _, err := b.ResolveMediaImage(ctx, fmt.Sprintf("f%d.png", i), data); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	// 直接让 fake 平台已满：把本地 total 置为 5，但缓存里没有这张图
	b.mediaTotal.Store(5)
	b.mediaRefreshed.Store(0) // 强制下次校准拿到 5

	url, err := b.ResolveMediaImage(ctx, "last.png", []byte("last-image-bytes"))
	if err != nil {
		t.Fatalf("quota fallback failed: %v", err)
	}
	if url == "" {
		t.Fatal("empty url")
	}
	// 平台侧应当已经腾出位置（总数为 5，含新上传的那张）
	list, err := b.ListMediaImages(ctx, "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if list.Total > 5 {
		t.Fatalf("total = %d, want <= 5", list.Total)
	}
	if fp.Count(func(r fakeplatform.Request) bool {
		return r.Method == "DELETE"
	}) == 0 {
		t.Fatal("expected at least one DELETE during quota recovery")
	}
}

// TestMediaQuotaUnrecoverable: 清理后仍满时返回 ErrMediaQuota。
func TestMediaQuotaUnrecoverable(t *testing.T) {
	b, fp := newQuotaBot(t, 3)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := b.ResolveMediaImage(ctx, fmt.Sprintf("x%d.png", i), []byte(fmt.Sprintf("x-%d", i))); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// 删除接口全部失败 → 清理无效 → 应当明确返回 ErrMediaQuota
	fp.FailDeletes = true

	_, err := b.ResolveMediaImage(ctx, "boom.png", []byte("boom-bytes"))
	if err == nil {
		t.Fatal("expected an error when quota cannot be freed")
	}
	if !errors.Is(err, ErrMediaQuota) {
		t.Fatalf("err = %v, want ErrMediaQuota", err)
	}
}

// TestSweepMediaOrdersByExpiry: 淘汰按 expires_at 升序（最久未用先删）。
func TestSweepMediaOrdersByExpiry(t *testing.T) {
	b, fp := newQuotaBot(t, 10)
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		if _, err := b.ResolveMediaImage(ctx, fmt.Sprintf("o%d.png", i), []byte(fmt.Sprintf("o-%d", i))); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	before, err := b.ListMediaImages(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	oldest := before.Images[0].ImageID

	if _, err := b.sweepMedia(ctx, 3); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var deletedOldest bool
	for _, r := range fp.Requests() {
		if r.Method == "DELETE" && strings.Contains(r.Path, oldest) {
			deletedOldest = true
		}
	}
	if !deletedOldest {
		t.Fatalf("expected oldest image %s to be evicted first", oldest)
	}
	after, err := b.ListMediaImages(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if after.Total != 3 {
		t.Fatalf("total = %d, want 3", after.Total)
	}
}

// 并发清理不能重复删除：两个 goroutine 同时清到同一目标，只能删一次。
func TestConcurrentSweepDoesNotOverDelete(t *testing.T) {
	b, _ := newQuotaBot(t, 100)
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if _, err := b.ResolveMediaImage(ctx, fmt.Sprintf("c%d.png", i), []byte(fmt.Sprintf("c-%02d", i))); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	if u := b.MediaUsage(); u.Total != 50 {
		t.Fatalf("seed total = %d, want 50", u.Total)
	}

	var wg sync.WaitGroup
	var totalEvicted int64
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := b.sweepMedia(ctx, 40)
			if err != nil {
				t.Errorf("sweep: %v", err)
				return
			}
			atomic.AddInt64(&totalEvicted, int64(n))
		}()
	}
	wg.Wait()

	// 50 → 40 只需要删 10 张；并发的另外三个必须什么都不做
	if totalEvicted > 10 {
		t.Fatalf("并发清理重复删除：共删了 %d 张，应为 10 张", totalEvicted)
	}
	after, err := b.ListMediaImages(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if after.Total != 40 {
		t.Fatalf("清理后 total = %d, want 40", after.Total)
	}
	if u := b.MediaUsage(); u.Total != 40 || u.Evicted != totalEvicted {
		t.Fatalf("用量快照不一致: total=%d evicted=%d（实际删 %d）", u.Total, u.Evicted, totalEvicted)
	}
}

// 清理用 CAS 递减 total，不会覆盖并发上传的 +1。
func TestSweepKeepsConcurrentUploadCount(t *testing.T) {
	b, _ := newQuotaBot(t, 100)
	ctx := context.Background()
	for i := 0; i < 30; i++ {
		if _, err := b.ResolveMediaImage(ctx, fmt.Sprintf("k%d.png", i), []byte(fmt.Sprintf("k-%02d", i))); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// 手动把 total 校准成 30，然后模拟"清理期间又上传了一张"
	b.mediaTotal.Store(30)
	b.bumpMediaTotal(1)                              // 31
	if _, err := b.sweepMedia(ctx, 28); err != nil { // 31 → 28，删 3 张
		t.Fatalf("sweep: %v", err)
	}
	// 删完 2 张后平台剩 28；本地不能因为"每次删除减 1 + 清理再减一次"变成 26
	if got := b.MediaUsage().Total; got != 28 {
		t.Fatalf("total = %d, want 28（不能双扣）", got)
	}
}

// 一轮删不完时要分轮清理（单轮上限 40 张）。
func TestSweepToTargetRunsMultipleRounds(t *testing.T) {
	b, _ := newQuotaBot(t, 200)
	ctx := context.Background()
	for i := 0; i < 60; i++ {
		if _, err := b.ResolveMediaImage(ctx, fmt.Sprintf("r%d.png", i), []byte(fmt.Sprintf("r-%02d", i))); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// 单轮上限临时调到 5，60 → 10 需要多轮
	old := mediaSweepMax
	mediaSweepMax = 5
	defer func() { mediaSweepMax = old }()

	got, err := b.sweepToTarget(ctx, 10)
	if err != nil {
		t.Fatalf("sweepToTarget: %v", err)
	}
	if got != 10 {
		t.Fatalf("清理后 total = %d, want 10", got)
	}
	after, _ := b.ListMediaImages(ctx, "")
	if after.Total != 10 {
		t.Fatalf("平台 total = %d, want 10", after.Total)
	}
	if u := b.MediaUsage(); u.Evicted != 50 {
		t.Fatalf("累计淘汰 = %d, want 50", u.Evicted)
	}
}

func TestMediaImageListAcceptsStringTotal(t *testing.T) {
	var l MediaImageList
	if err := json.Unmarshal([]byte(`{"total":"95","images":[{"image_id":"x","url":"qqbot-media://y"}]}`), &l); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if l.Total != 95 || len(l.Images) != 1 {
		t.Fatalf("total=%d images=%d, want 95/1", l.Total, len(l.Images))
	}
}

func TestMediaImageListAcceptsStringTimestamps(t *testing.T) {
	body := `{"total":"100","images":[{"image_id":"x","url":"qqbot-media://y",
		"created_at":"2026-11-02T01:38:55+08:00","expires_at":"1765000000"}]}`
	var l MediaImageList
	if err := json.Unmarshal([]byte(body), &l); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if l.Total != 100 || len(l.Images) != 1 {
		t.Fatalf("total=%d images=%d", l.Total, len(l.Images))
	}
	if l.Images[0].CreatedAt == 0 || l.Images[0].ExpiresAt != 1765000000 {
		t.Fatalf("created=%d expires=%d", l.Images[0].CreatedAt, l.Images[0].ExpiresAt)
	}
}

// 配置的 media_quota 只能收紧，不能超过平台硬上限 100。
func TestMediaQuotaClampedToPlatformMax(t *testing.T) {
	b, _ := newQuotaBot(t, 200)
	u := b.MediaUsage()
	if u.Quota != 100 || u.HighWater != 85 || u.Target != 70 || u.HardTarget != 60 {
		t.Fatalf("clamped watermarks = %+v", u)
	}
}
