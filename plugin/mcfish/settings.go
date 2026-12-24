package mcfish

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

const (
	defaultFishLimit  = 1000
	maxDailyFishLimit = 100000
	fishSettingsFile  = "settings.json"
)

type fishSettings struct {
	DailyFishLimit int `json:"daily_fish_limit"`
}

// 支持的写法：设置钓鱼次数 N / 设置每日钓鱼次数 N / 设置每人每天钓鱼次数 N /
// 设置每天钓鱼次数 N / 钓鱼次数设置 N / 设置钓鱼上限 N。
var fishLimitSettingRE = regexp.MustCompile(`^(?:设置(?:每日|每天|每人每天)?钓鱼(?:次数|上限)(?:为)?|钓鱼(?:次数|上限)设置)\s*(\d+)$`)

func fishSettingsPath() string {
	return filepath.Join(engine.DataFolder(), fishSettingsFile)
}

// loadFishSettingsLocked 读取持久化的每日上限；需持有 dataMu。
func loadFishSettingsLocked() {
	b, err := os.ReadFile(fishSettingsPath())
	if err != nil {
		if !os.IsNotExist(err) {
			logrus.Warnf("[mcfish] 读取设置文件失败，使用默认上限 %d: %v", defaultFishLimit, err)
		}
		return
	}
	var s fishSettings
	if err := json.Unmarshal(b, &s); err != nil {
		logrus.Warnf("[mcfish] 解析设置文件失败，使用默认上限 %d: %v", defaultFishLimit, err)
		return
	}
	if s.DailyFishLimit < 1 || s.DailyFishLimit > maxDailyFishLimit {
		logrus.Warnf("[mcfish] 设置文件中的每日上限非法(%d)，使用默认上限 %d", s.DailyFishLimit, defaultFishLimit)
		return
	}
	FishLimit = s.DailyFishLimit
}

// saveFishSettingsLocked 原子写入每日上限设置；需持有 dataMu。
func saveFishSettingsLocked(limit int) error {
	dir := engine.DataFolder()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(fishSettings{DailyFishLimit: limit}, "", "  ")
	if err != nil {
		return err
	}
	dst := fishSettingsPath()
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func handleSetFishLimit(ctx *zero.Ctx) {
	m := fishLimitSettingRE.FindStringSubmatch(strings.TrimSpace(textutil.Plain(ctx)))
	if m == nil {
		return
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 || n > maxDailyFishLimit {
		ctx.SendChain(message.Reply(ctx.Event.MessageID),
			message.Text(fmt.Sprintf("钓鱼次数必须是 1~%d 的整数。", maxDailyFishLimit)))
		return
	}
	dataMu.Lock()
	if err := saveFishSettingsLocked(n); err != nil {
		dataMu.Unlock()
		ctx.SendChain(message.Reply(ctx.Event.MessageID),
			message.Text("保存设置失败："+err.Error()))
		return
	}
	FishLimit = n
	dataMu.Unlock()
	ctx.SendChain(message.Reply(ctx.Event.MessageID),
		message.Text(fmt.Sprintf("已设置每人每天钓鱼次数上限为 %d 次。", n)))
}

func init() {
	engine.On("message", zero.SuperUserPermission, func(ctx *zero.Ctx) bool {
		return fishLimitSettingRE.MatchString(strings.TrimSpace(textutil.Plain(ctx)))
	}).SetBlock(true).Handle(handleSetFishLimit)
}
