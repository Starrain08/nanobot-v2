//go:build windows

package shindan

import (
	"math/rand"
	"syscall"
)

var procSetCursorPos = syscall.NewLazyDLL("user32.dll").NewProc("SetCursorPos")

// wiggleMouse 让系统光标做小幅移动。
//
// 服务器实测：headless 或「无任何输入」时，Cloudflare 的 managed challenge 会一直
// 停在"请稍候…"；用真实的有头浏览器 + 少量光标移动就能通过 —— 说明它需要行为信号。
// 这里用 OS 级 SetCursorPos 产生鼠标移动（等同于人手轻微移动），不需要注入 CDP 事件。
func wiggleMouse() {
	if procSetCursorPos.Find() != nil {
		return
	}
	x := 200 + rand.Intn(600)
	y := 200 + rand.Intn(400)
	_, _, _ = procSetCursorPos.Call(uintptr(x), uintptr(y))
}
