package mcfish

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/zbpdata"
)

// loadMcFishData 通过基座的多镜像竞速下载 McFish 数据（articlesInfo.json 及
// 道具/装备 png），命中本地 data/McFish/ 缓存时不联网。
//
// 比 control.GetLazyData 的单一 gitea 镜像更可靠：zbpdata 会同时尝试
// gh-proxy / ghproxy.net / gitea / jsDelivr / raw.githubusercontent。
func loadMcFishData(name string) ([]byte, error) {
	dataDir := strings.TrimSuffix(engine.DataFolder(), "McFish/")
	if dataDir == "" {
		dataDir = "data/"
	}
	local := filepath.ToSlash(filepath.Join("McFish", name))
	data, err := zbpdata.GetRace(dataDir, zbpdata.RepoData, local, local, 30*time.Second)
	if err != nil {
		return nil, fmt.Errorf("下载 McFish/%s 失败: %w", name, err)
	}
	return data, nil
}
