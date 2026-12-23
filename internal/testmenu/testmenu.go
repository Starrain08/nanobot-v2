// Package testmenu 收集各插件注册的自检/调试指令，供“测试模式”菜单集中展示。
//
// 只做登记，不执行任何指令；各插件仍保留自己的 handler 与权限校验。
package testmenu

import (
	"fmt"
	"strconv"
	"strings"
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

// ButtonData 生成带触发者 UID 的测试模式按钮 data：test:<command>:<ownerUID>。
func ButtonData(command string, ownerUID int64) string {
	return fmt.Sprintf("%s%s:%d", Prefix, command, ownerUID)
}

// ParseButtonData 解析 test:<command>:<ownerUID>。
func ParseButtonData(data string) (command string, ownerUID int64, ok bool) {
	if !strings.HasPrefix(data, Prefix) {
		return "", 0, false
	}
	rest := strings.TrimPrefix(data, Prefix)
	i := strings.LastIndex(rest, ":")
	if i <= 0 || i+1 >= len(rest) {
		return "", 0, false
	}
	owner, err := strconv.ParseInt(rest[i+1:], 10, 64)
	if err != nil || owner == 0 {
		return "", 0, false
	}
	return rest[:i], owner, true
}

// Keyboard 生成「测试模式」的回调按钮键盘（每行 3 个）。
//
// 按钮 Permission 指定为触发菜单指令的用户本人（Type=0），按钮 data 里也带
// 上触发者的内部 UID，回调侧会再次校验，防止其他人点击或重放旧按钮。
func Keyboard(ownerUID int64, ownerOID string) nb.Keyboard {
	mu.Lock()
	items := append([]Item(nil), items...)
	mu.Unlock()
	kb := nb.Keyboard{Content: &nb.KeyboardContent{}}
	row := nb.Row{}
	for _, it := range items {
		btn := nb.CallbackButton(it.Command, ButtonData(it.Command, ownerUID))
		if ownerOID != "" {
			btn.Action.Permission = &nb.Permission{Type: 0, SpecifyUserIDs: []string{ownerOID}}
		} else {
			btn.Action.Permission = &nb.Permission{Type: 1}
		}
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
