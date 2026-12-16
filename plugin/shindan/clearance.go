package shindan

// 清除凭证（cf_clearance）的缓存与续期。
//
// 参考社区成熟做法（flaresolverr-go 的 CLEARANCE_CACHE + CLEARANCE_TTL=25m、
// Byparr/Camoufox 的会话复用）：把过挑战得到的 cookie 连同 UA 存下来，
// 在有效期内尽量不再触发挑战；临近过期再主动"续期"，
// 而不是每隔几分钟就重新导航一次——导航越频繁越容易被升级成交互式挑战。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// clearanceTTL 是 cf_clearance 的保守有效期（Cloudflare 默认 Challenge Passage 30 分钟）。
	clearanceTTL = 30 * time.Minute
	// clearanceRefreshAfter 是主动续期的阈值：留 10 分钟余量。
	clearanceRefreshAfter = 20 * time.Minute
)

type clearance struct {
	Cookie string    `json:"cookie"`
	UA     string    `json:"ua"`
	At     time.Time `json:"at"`
}

var (
	clearMu  sync.Mutex
	clearCur *clearance
)

func clearancePath() string {
	return filepath.Join("data", "shindan", "clearance.json")
}

// loadClearance 读取上次过挑战得到的 cookie（进程重启后可直接复用）。
func loadClearance() *clearance {
	clearMu.Lock()
	defer clearMu.Unlock()
	if clearCur != nil {
		if time.Since(clearCur.At) < clearanceTTL {
			return clearCur
		}
		return nil
	}
	b, err := os.ReadFile(clearancePath())
	if err != nil {
		return nil
	}
	var c clearance
	if err := json.Unmarshal(b, &c); err != nil || c.Cookie == "" {
		return nil
	}
	if time.Since(c.At) >= clearanceTTL {
		return nil
	}
	clearCur = &c
	return clearCur
}

// saveClearance 记录一次成功过挑战的凭证。
func saveClearance(cookie, ua string) {
	if cookie == "" {
		return
	}
	c := &clearance{Cookie: cookie, UA: ua, At: time.Now()}
	clearMu.Lock()
	clearCur = c
	clearMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(clearancePath()), 0o755); err != nil {
		return
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(clearancePath(), b, 0o644)
}

// clearClearance 删除本地缓存凭证（过挑战失败时调用：它已经无效了）。
func clearClearance() {
	clearMu.Lock()
	clearCur = nil
	clearMu.Unlock()
	_ = os.Remove(clearancePath())
}

// clearanceAge 返回当前凭证的年龄；没有凭证时返回 clearanceTTL（视为过期）。
func clearanceAge() time.Duration {
	c := loadClearance()
	if c == nil {
		return clearanceTTL
	}
	return time.Since(c.At)
}
