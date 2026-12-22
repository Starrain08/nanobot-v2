package nb

// 素材库用量管理（qqbot-media:// 图片）。
//
// 平台限制：单机器人最多 100 张有效图片，超限时 prepare/complete 返回
// 40035007；图片按“最后一次被消息引用 + 90 天”滑动过期，删除后立即失效。
//
// 策略（不做本地持久化索引，状态一律以平台为准）：
//
//	P2 主动：用量达到水位 → 按 expires_at 升序（最久未用）淘汰到 target
//	P1 兜底：撞上 40035007 → 强制淘汰到 hardTarget 后重试一次
//	P3 观测：MediaUsage() 供 /素材用量 展示，淘汰时打日志
//
// 为什么可以直接用平台的 expires_at 排序：它等于“最后一次被引用 + 90 天”，
// 常用图更远、很久没用的更近、从未发出去的新图等于上传时间 + 90 天，天然就是
// LRU 顺序，不需要我们自己记时间戳。

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/sirupsen/logrus"
)

// ErrMediaQuota 表示素材库配额已满且清理后仍然失败。
var ErrMediaQuota = errors.New("nb: 素材库配额已满")

// 默认参数，可由 Config 覆盖。
const (
	defaultMediaQuota      = 100
	defaultMediaHighWater  = 0.85
	defaultMediaTarget     = 0.70
	defaultMediaHardTarget = 0.60
	// mediaTotalTTL 是 total 的本地缓存时间，过期后重新向平台校准。
	mediaTotalTTL = 10 * time.Minute
	// mediaListMaxPages 是枚举素材库时的翻页上限（每页 100 张）。
	mediaListMaxPages = 10
)

// mediaSweepMax 是单次清理最多删除的张数，避免一次性删太多。
// 需要删更多时由 sweepToTarget 分轮完成（测试里会临时调小）。
var mediaSweepMax = 40

// MediaUsage 是一次素材库用量快照。
type MediaUsage struct {
	Known       bool      // total 是否已经校准过
	Total       int       // 当前有效图片数
	Quota       int       // 上限
	HighWater   int       // 达到该值触发主动清理
	Target      int       // 主动清理的目标
	HardTarget  int       // 撞到 40035007 时的强制清理目标
	Evicted     int64     // 进程内累计淘汰张数
	LastRefresh time.Time // 上次向平台校准的时间
}

// MediaUsage 返回当前用量快照（不会发起网络请求）。
func (b *Bot) MediaUsage() MediaUsage {
	quota := b.mediaQuota()
	total := b.mediaTotal.Load()
	return MediaUsage{
		Known:       total >= 0,
		Total:       int(total),
		Quota:       quota,
		HighWater:   b.mediaWatermark(defaultMediaHighWater),
		Target:      b.mediaWatermark(defaultMediaTarget),
		HardTarget:  b.mediaWatermark(defaultMediaHardTarget),
		Evicted:     b.mediaEvicted.Load(),
		LastRefresh: time.Unix(b.mediaRefreshed.Load(), 0),
	}
}

// mediaQuota 返回配置的上限。
func (b *Bot) mediaQuota() int {
	q := b.cfg.MediaQuota
	if q <= 0 {
		q = defaultMediaQuota
	}
	// 平台硬上限是 100，配置不能把它放大；配置只用于主动收紧阈值。
	if q > mediaImageQuota {
		q = mediaImageQuota
	}
	return q
}

// mediaWatermark 把比例换算成张数。
func (b *Bot) mediaWatermark(ratio float64) int {
	quota := b.mediaQuota()
	n := int(float64(quota) * ratio)
	if n < 0 {
		n = 0
	}
	if n > quota {
		n = quota
	}
	return n
}

// refreshMediaTotal 向平台校准当前有效图片数，并清掉本地缓存中平台已不存在的条目。
func (b *Bot) refreshMediaTotal(ctx context.Context) error {
	listStarted := time.Now()
	items, total, err := b.listAllMedia(ctx)
	if err != nil {
		return err
	}
	valid := make(map[string]struct{}, len(items))
	for _, it := range items {
		if it.ID != "" {
			valid[it.ID] = struct{}{}
		}
	}
	b.pruneMediaCache(valid, listStarted)
	b.mediaTotal.Store(int64(total))
	b.mediaRefreshed.Store(time.Now().Unix())
	return nil
}

// RefreshMediaUsage 主动向平台校准一次用量并返回快照。
//
// /素材用量 需要"真实容量"，而 Known 只在一次上传（ensureMediaHeadroom）之后
// 才会有值；刚启动时永远是"尚未校准"。这里给它一条主动查询的路。
func (b *Bot) RefreshMediaUsage(ctx context.Context) (MediaUsage, error) {
	if err := b.refreshMediaTotal(ctx); err != nil {
		return b.MediaUsage(), err
	}
	return b.MediaUsage(), nil
}

// mediaTotalStale 判断本地 total 是否需要重新校准。
func (b *Bot) mediaTotalStale() bool {
	if b.mediaTotal.Load() < 0 {
		return true
	}
	last := time.Unix(b.mediaRefreshed.Load(), 0)
	return time.Since(last) > mediaTotalTTL
}

// ensureMediaHeadroom 是 P2 的入口：用量到水位就主动清理。
//
// 清理失败不阻断上传——真正兜底的是 isMediaQuotaErr 那条路径。
func (b *Bot) ensureMediaHeadroom(ctx context.Context) {
	if b.mediaTotalStale() {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := b.refreshMediaTotal(c); err != nil {
			logrus.Debugln("[nb] 校准素材库用量失败:", err)
			return
		}
	}
	total := int(b.mediaTotal.Load())
	high := b.mediaWatermark(defaultMediaHighWater)
	if total < high {
		return
	}
	target := b.mediaWatermark(defaultMediaTarget)
	logrus.Infof("[nb] 素材库用量 %d/%d 达到水位 %d，清理到 %d", total, b.mediaQuota(), high, target)
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := b.sweepToTarget(c, target); err != nil {
		logrus.Warnln("[nb] 素材库主动清理失败:", err)
	}
}

// mediaItem 是枚举素材库时用到的最小信息。
type mediaItem struct {
	ID        string
	FileName  string
	ExpiresAt int64
}

// listAllMedia 枚举素材库全部图片（按 expires_at 升序返回）。
func (b *Bot) listAllMedia(ctx context.Context) (items []mediaItem, total int, err error) {
	cursor := ""
	for page := 0; page < mediaListMaxPages; page++ {
		list, err := b.ListMediaImages(ctx, cursor)
		if err != nil {
			return nil, 0, err
		}
		total = int(list.Total)
		for _, img := range list.Images {
			items = append(items, mediaItem{ID: img.ImageID, FileName: img.FileName, ExpiresAt: int64(img.ExpiresAt)})
		}
		if list.NextCursor == "" {
			break
		}
		cursor = list.NextCursor
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].ExpiresAt < items[j].ExpiresAt })
	return items, total, nil
}

// sweepMedia 淘汰素材库，直到有效图片数不超过 target。
//
// 只按 expires_at 升序删除——最久没被消息引用的先走。
func (b *Bot) sweepMedia(ctx context.Context, target int) (evicted int, err error) {
	if target < 0 {
		target = 0
	}
	// 串行化：并发上传时两边都会看到"用量超标"，若不互斥会各删一轮，
	// 4 个并发就能把 100 张删到 0（每轮 40 张）。
	b.mediaSweepMu.Lock()
	defer b.mediaSweepMu.Unlock()

	// 拿到锁后再看一眼：前一个清理可能已经降到目标以下。
	// 只有"刚校准过"的本地值才能用来跳过，否则可能拿过期的小数字误判。
	if cur := b.mediaTotal.Load(); cur >= 0 && int(cur) <= target && !b.mediaTotalStale() {
		return 0, nil
	}

	listStarted := time.Now()
	items, total, err := b.listAllMedia(ctx)
	if err != nil {
		return 0, err
	}
	valid := make(map[string]struct{}, len(items))
	for _, it := range items {
		if it.ID != "" {
			valid[it.ID] = struct{}{}
		}
	}
	b.pruneMediaCache(valid, listStarted)
	b.mediaTotal.Store(int64(total))
	b.mediaRefreshed.Store(time.Now().Unix())
	if total <= target {
		return 0, nil
	}
	need := total - target
	if need > mediaSweepMax {
		logrus.Infof("[nb] 单次清理上限 %d 张，本次需要 %d 张（剩余的下次再清）", mediaSweepMax, need)
		need = mediaSweepMax
	}
	gone := 0
	for i := 0; i < need && i < len(items); i++ {
		it := items[i]
		if it.ID == "" {
			continue
		}
		if err := b.DeleteMediaImage(ctx, it.ID); err != nil {
			if isMediaGoneErr(err) {
				// 平台侧已经没了：槽位同样腾出来了，但不算"我们淘汰的"
				gone++
				continue
			}
			logrus.Warnf("[nb] 删除素材 %s 失败: %v", it.ID, err)
			continue
		}
		evicted++
	}
	if evicted > 0 || gone > 0 {
		b.mediaEvicted.Add(int64(evicted))
		// 注意：DeleteMediaImage 内部已经 bumpMediaTotal(-1)，
		// 这里只做记录，绝不能再来一次递减（会双扣）。
		logrus.Infof("[nb] 素材库清理完成：删除 %d 张（另有 %d 张平台侧已不存在），当前 %d/%d",
			evicted, gone, int(b.mediaTotal.Load()), b.mediaQuota())
	}
	return evicted, nil
}

// sweepToTarget 反复清理直到降到 target 或没有进展（最多 3 轮）。
//
// 单轮受 mediaSweepMax 限制，用量远超上限时一轮清不完，这里补上多轮。
func (b *Bot) sweepToTarget(ctx context.Context, target int) (total int, err error) {
	// 每轮最多删 mediaSweepMax 张；轮数上限给足（16 轮 × 40 = 640 张）
	const maxRounds = 16
	for round := 0; round < maxRounds; round++ {
		n, err := b.sweepMedia(ctx, target)
		if err != nil {
			return total, err
		}
		cur := int(b.mediaTotal.Load())
		if cur >= 0 && cur <= target {
			return cur, nil
		}
		if n == 0 {
			return cur, nil // 删不动了（比如没有权限），别死循环
		}
		total = cur
	}
	return int(b.mediaTotal.Load()), nil
}

// isMediaQuotaErr 判断是否为 40035007（图片数量超过上限）。
func isMediaQuotaErr(err error) bool {
	return mediaErrCode(err) == 40035007
}

// isMediaGoneErr 判断是否为 40035008（图片不存在或已被删除）。
func isMediaGoneErr(err error) bool {
	return mediaErrCode(err) == 40035008
}

// mediaErrCode 取出平台错误码，取不到返回 0（包里的 errCodeOf 默认返回 1200）。
func mediaErrCode(err error) int {
	var e *EmbeddedError
	if errors.As(err, &e) {
		return e.ErrCode
	}
	return 0
}

// uploadWithQuotaGuard 执行一次带配额保护的上传。
//
// P1：撞上 40035007 时强制清理到 hardTarget 再重试一次；仍失败返回 ErrMediaQuota。
func (b *Bot) uploadWithQuotaGuard(ctx context.Context, fileName string, data []byte, sum [16]byte) (string, string, int, error) {
	url, id, ttl, err := b.uploadMediaImage(ctx, fileName, data, sum)
	if err == nil {
		b.bumpMediaTotal(1)
		return url, id, ttl, nil
	}
	if !isMediaQuotaErr(err) {
		return "", "", 0, err
	}
	hard := b.mediaWatermark(defaultMediaHardTarget)
	logrus.Warnf("[nb] 素材库已满（40035007），强制清理到 %d 后重试", hard)
	// 用独立超时：上传链路的 ctx 可能已经所剩无几，删除会半途而废
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	_, serr := b.sweepToTarget(sctx, hard)
	scancel()
	if serr != nil {
		return "", "", 0, fmt.Errorf("%w: %v", ErrMediaQuota, serr)
	}
	// 清理可能耗掉了调用方 ctx 的大部分预算；重试上传用独立超时，避免清理成功后
	// 仍因 context deadline exceeded 失败。
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer rcancel()
	url, id, ttl, err = b.uploadMediaImage(rctx, fileName, data, sum)
	if err != nil {
		if isMediaQuotaErr(err) {
			return "", "", 0, fmt.Errorf("%w: 清理后仍然超限", ErrMediaQuota)
		}
		return "", "", 0, err
	}
	b.bumpMediaTotal(1)
	return url, id, ttl, nil
}

// bumpMediaTotal 在已知 total 时同步加减。
func (b *Bot) bumpMediaTotal(delta int64) {
	for {
		cur := b.mediaTotal.Load()
		if cur < 0 {
			return
		}
		next := cur + delta
		if next < 0 {
			next = 0
		}
		if b.mediaTotal.CompareAndSwap(cur, next) {
			return
		}
	}
}
