package fastdata

// 把 floatbox 的懒加载数据源切到镜像，而且要在 zbputils/control 的 init 之前生效。
//
// 背景：control 的 init 会同步下载 6 个控制台素材（合计约 17MB）。floatbox 的
// GetLazyData 默认**先试 GitHub**、等满 1 分钟才退镜像，所以那些文件在慢网上会
// 变成 6×60 秒的纯等待。
//
// 之前这个开关写在 plugin/prio 的 init 里，但 prio 依赖 control —— control 的
// init 先跑，开关根本赶不上。这里把它单独拆成一个不依赖任何第三方东西的包，
// 由 prio **最先**导入，靠 Go 的「依赖先初始化」保证顺序：fastdata → control → prio。
//
// 注意：这不是离线兜底。机器人本来就离不开网络，这里只是想省掉"先白等 GitHub"
// 的那一分钟。

import (
	"os"

	"github.com/FloatTech/floatbox/file"
)

func init() {
	// 与 internal/bootstrap 保持同一语义：NB_MIRROR_ONLY=0 表示恢复
	// "先试 GitHub 原始地址"。这个包在 prio 之前初始化、比 bootstrap 更晚，
	// 以前无条件置 true，会把 bootstrap 尊重该变量的行为覆盖掉（开关失效）。
	if os.Getenv("NB_MIRROR_ONLY") == "0" {
		return
	}
	file.SkipOriginal = true
}
