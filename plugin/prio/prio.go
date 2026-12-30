// Package prio derives plugin priorities from the import order in main.go, the
// way ZeroBot-Plugin's abineundo does.
//
// Priorities are declared by where a plugin is imported, between the
// 高/中/低 section markers:
//
//	// ----------------------------高优先级区---------------------------- //
//	_ "github.com/FloatTech/NanoBot/v2/plugin/manage"
//	// ----------------------------中优先级区---------------------------- //
//	...
//
// The package embeds a copy of main.go (ref/main.go.txt) because a package
// cannot embed a file from another directory. `TestRefInSync` fails when the copy
// drifts, and refreshing it is one command:  go generate ./plugin/prio
package prio

import (
	_ "embed"
	"log"
	"os"
	"regexp"
	"strings"

	// 必须排在 control 之前：fastdata 的 init 会把懒加载数据源切到镜像，
	// 而 control 的 init 会同步下载控制台素材。
	_ "github.com/FloatTech/NanoBot/v2/internal/fastdata"

	"github.com/FloatTech/zbputils/control"
)

//go:generate go run ./gen

//go:embed ref/main.go.txt
var mainSource string

// markerRE matches the band separators; whitespace is normalised away first.
var markerRE = regexp.MustCompile(`-{28}(高|中|低)优先级区-{28}`)

// pluginRE matches an import of this module's plugin packages.
//
// 既支持 `_ "…/plugin/xxx"`（只要副作用），也支持具名导入（例如 main 需要调
// shindan.CloseBrowser 时就是具名导入）——两者都表示"按这个顺序加载该插件"。
var pluginRE = regexp.MustCompile(`^\s*(?:[\w.]+\s+)?"github\.com/FloatTech/NanoBot/v2/plugin/(\w+)"`)

// Priorities returns the service→priority map derived from main.go. Exported for
// tests that check every registered service is covered.
func Priorities() map[string]uint64 { return priorities }

var priorities = filterControlServices(parse(mainSource))

// controlServices 是真正经过 zbputils/control.AutoRegister 注册的插件。
//
// 为什么要过滤：control 的「服务列表」卡片按优先级表遍历，不在 managers 里的
// 名字会渲染成"空白 + 禁用"。echo / guard / manage / manager / prio 是裸
// ZeroBot 插件，不该出现在控制台里。新增插件时同步这里，TestControlServiceList
// 会检查是否漏改。
var controlServices = map[string]bool{
	"aifalse":     true,
	"base16384":   true,
	"chat":        true,
	"dish":        true,
	"esign":       true,
	"feedback":    true,
	"fortune":     true,
	"funny":       true,
	"joinverify":  true,
	"gif":         true,
	"shindan":     true,
	"cpstory":     true,
	"breakrepeat": true,
	"buckshot":    true,
	"choose":      true,
	"chrev":       true,
	"httpcat":     true,
	"cybercat":    true,
	"manager":     true,
	"mcfish":      true,
	"qqwife":      true,
	"robbery":     true,
	"roulette":    true,
	"runcode":     true,
	"score":       true,
	"tarot":       true,
	"vuln":        true,
	"wallet":      true,
	"wife":        true,
	"xiaotu":      true,
}

// filterControlServices 只保留 control 注册过的服务。
func filterControlServices(m map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(m))
	for k, v := range m {
		if controlServices[k] {
			out[k] = v
		}
	}
	return out
}

// ControlServices 暴露给测试：与 controlServices 保持一致的名单。
func ControlServices() map[string]bool {
	out := make(map[string]bool, len(controlServices))
	for k, v := range controlServices {
		out[k] = v
	}
	return out
}

// parse walks main.go in order, assigning (index+1)*10 within the 高→中→低 bands.
func parse(src string) map[string]uint64 {
	type band int
	const (
		none band = iota
		high
		mid
		low
	)

	var (
		cur                           = none
		highNames, midNames, lowNames []string
	)
	for _, line := range strings.Split(src, "\n") {
		if m := markerRE.FindStringSubmatch(line); m != nil {
			switch m[1] {
			case "高":
				cur = high
			case "中":
				cur = mid
			case "低":
				cur = low
			}
			continue
		}
		m := pluginRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		switch cur {
		case high:
			highNames = append(highNames, m[1])
		case mid:
			midNames = append(midNames, m[1])
		case low:
			lowNames = append(lowNames, m[1])
		default:
			// Imported outside any band: treat as the lowest priority so the
			// table stays complete instead of silently landing on 0.
			lowNames = append(lowNames, m[1])
		}
	}

	out := make(map[string]uint64, len(highNames)+len(midNames)+len(lowNames))
	i := 0
	for _, list := range [][]string{highNames, midNames, lowNames} {
		for _, name := range list {
			out[name] = uint64(i+1) * 10
			i++
		}
	}
	return out
}

func init() {
	if len(priorities) == 0 {
		panic("prio: no plugin imports found in main.go (check ref/main.go.txt)")
	}
	control.LoadCustomPriority(priorities)
	// start.bat 会先跑一次 `nanobot -prefetch` 再正式启动，两个进程都会走到这里；
	// 预热进程不必再报一遍，否则首次启动会看到两条一样的日志。
	if !isPrefetchRun() {
		log.Printf("[prio] 已按 main.go 顺序设置 %d 个插件的优先级（数据走镜像）", len(priorities))
	}
}

// isPrefetchRun 判断当前进程是不是 `-prefetch` 预热进程。
//
// 参数在 main 里才解析，而 prio 的 init 早于 main，所以直接看 os.Args。
func isPrefetchRun() bool {
	for _, a := range os.Args[1:] {
		if a == "-prefetch" || a == "--prefetch" || a == "-prefetch=true" {
			return true
		}
	}
	return false
}
