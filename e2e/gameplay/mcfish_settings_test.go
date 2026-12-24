package gameplay_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	mcfish "github.com/FloatTech/NanoBot/v2/plugin/mcfish"
)

func TestMcFishDailyLimitSetting(t *testing.T) {
	h := newHarness(t)
	oldSup := zero.BotConfig.SuperUsers
	admin := fmt.Sprintf("U_FISH_ADMIN_%d", time.Now().UnixNano())
	zero.BotConfig.SuperUsers = []int64{h.bot.IDs().IID("member", admin)}
	oldLimit := mcfish.FishLimit
	settingsPath := filepath.Join("data", "McFish", "settings.json")
	t.Cleanup(func() {
		zero.BotConfig.SuperUsers = oldSup
		mcfish.FishLimit = oldLimit
		if oldLimit == 1000 {
			_ = os.WriteFile(settingsPath, []byte("{\n  \"daily_fish_limit\": 1000\n}\n"), 0o644)
		}
	})

	group := fmt.Sprintf("G_FISH_SET_%d", time.Now().UnixNano())
	got := h.say(t, group, admin, "设置每人每天钓鱼次数 3", 5*time.Second)
	if !strings.Contains(got, "3") || !strings.Contains(got, "钓鱼次数上限") {
		t.Fatalf("设置钓鱼次数回复异常: %q", got)
	}
	if mcfish.FishLimit != 3 {
		t.Fatalf("FishLimit = %d, want 3", mcfish.FishLimit)
	}
	if b, err := os.ReadFile(settingsPath); err != nil || !strings.Contains(string(b), `"daily_fish_limit": 3`) {
		t.Fatalf("设置未持久化到 %s: %v %q", settingsPath, err, string(b))
	}
	// 别名 + 非法值
	if got := h.say(t, group, admin, "设置钓鱼次数 0", 5*time.Second); !strings.Contains(got, "1~") {
		t.Fatalf("非法值未被拒绝: %q", got)
	}
	if got := h.say(t, group, admin, "设置每日钓鱼次数 5", 5*time.Second); !strings.Contains(got, "5") {
		t.Fatalf("设置每日钓鱼次数回复异常: %q", got)
	}
	if mcfish.FishLimit != 5 {
		t.Fatalf("FishLimit = %d, want 5", mcfish.FishLimit)
	}
	// 非超管不能设置（无回复、不改上限）。
	h.n++
	ev := fakeplatform.EventAs(group, "U_NOT_ADMIN", "member", "设置每人每天钓鱼次数 9", fmt.Sprintf("MSG_FSET_%d", h.n))
	if err := h.bot.Feed(ev); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		t.Fatalf("非超管不应能修改钓鱼次数，却收到: %s", string(r.Body))
	case <-time.After(600 * time.Millisecond):
	}
	if mcfish.FishLimit != 5 {
		t.Fatalf("非超管操作改变了 FishLimit = %d", mcfish.FishLimit)
	}
	// 还原默认值
	h.say(t, group, admin, "设置每人每天钓鱼次数 1000", 5*time.Second)
	if mcfish.FishLimit != 1000 {
		t.Fatalf("restore FishLimit = %d", mcfish.FishLimit)
	}
}
