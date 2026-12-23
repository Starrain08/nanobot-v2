// Package testmenu 收集各插件注册的自检/调试指令，供“测试模式”菜单集中展示。
//
// 只做登记，不执行任何指令；各插件仍保留自己的 handler 与权限校验。
package testmenu

import (
	"fmt"
	"sync"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

// Item 是菜单里的一条测试指令。
type Item struct {
	Command string // 触发方式，例如 "ping"、"测试欢迎语"
	Desc    string // 说明
	Admin   bool   // 是否仅群管理员可用
}

var (
	mu    sync.Mutex
	items []Item
	seen  = map[string]bool{}
)

// Register 登记一条测试指令；重复登记同一 Command 会被忽略。
func Register(command, desc string, admin bool) {
	mu.Lock()
	defer mu.Unlock()
	if seen[command] {
		return
	}
	seen[command] = true
	items = append(items, Item{Command: command, Desc: desc, Admin: admin})
}

// All 返回当前已登记的测试指令副本（按登记顺序）。
func All() []Item {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Item, len(items))
	copy(out, items)
	return out
}

// Prefix 是回调按钮 data 的前缀。
const Prefix = "test:"

// Keyboard 生成「测试模式」的回调按钮键盘（每行 3 个）。
func Keyboard() nb.Keyboard {
	mu.Lock()
	items := append([]Item(nil), items...)
	mu.Unlock()
	kb := nb.Keyboard{Content: &nb.KeyboardContent{}}
	row := nb.Row{}
	for _, it := range items {
		data := fmt.Sprintf("%s%s", Prefix, it.Command)
		btn := nb.CallbackButton(it.Command, data)
		// 测试模式菜单仅管理员可用，按钮也标「仅管理者」限制客户端点击。
		btn.Action.Permission = &nb.Permission{Type: 1}
		row.Buttons = append(row.Buttons, btn)
		if len(row.Buttons) == 3 {
			kb.Content.Rows = append(kb.Content.Rows, row)
			row = nb.Row{}
		}
	}
	if len(row.Buttons) > 0 {
		kb.Content.Rows = append(kb.Content.Rows, row)
	}
	return kb
}

// MenuMarkdown 是菜单正文。
func MenuMarkdown() string {
	return "## 测试模式\n\n" +
		"点击按钮直接执行对应测试（分类与权限不变）；`echo` 需要参数，请直接发送。\n\n" +
		"命令行自检：`nanobot.exe -check` / `-demo`"
}

// Find 按指令名查登记项。
func Find(command string) (Item, bool) {
	mu.Lock()
	defer mu.Unlock()
	for _, it := range items {
		if it.Command == command {
			return it, true
		}
	}
	return Item{}, false
}

// Count 返回登记项数量（菜单为空时的兜底判断）。
func Count() int {
	mu.Lock()
	defer mu.Unlock()
	return len(items)
}
