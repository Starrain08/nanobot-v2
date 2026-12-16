package nb

// 进程级关机钩子。
//
// 背景：有些插件持有进程外资源（shindan 常驻的 Edge 进程最典型）。以前这类
// 清理只能写在 cmd/nanobot/main.go 里——于是 main 必须具名 import 那个插件，
// 注释掉 import 就会编译失败，和「注释一行 import 即停用插件」的约定冲突。
//
// 现在插件在 init 里注册自己的清理函数，main 只调一次 RunShutdown()。这样
// 加/停插件都不用再改 main；钩子按后进先出执行，并按单个钩子隔离 panic——
// 清理一个资源失败不能挡住其它资源的清理（也不能把退出流程变成崩溃）。

import (
	"sync"

	"github.com/sirupsen/logrus"
)

var (
	shutdownMu   sync.Mutex
	shutdownFns  []func()
	shutdownOnce sync.Once
)

// RegisterShutdown registers a process-exit cleanup hook.
//
// 只应由插件在 init 里调用；钩子应当幂等且快速（比如关闭浏览器、停止子进程），
// 不要在这里做需要用户等待的重活。传 nil 会被忽略。
func RegisterShutdown(fn func()) {
	if fn == nil {
		return
	}
	shutdownMu.Lock()
	shutdownFns = append(shutdownFns, fn)
	shutdownMu.Unlock()
}

// RunShutdown runs every registered hook exactly once, newest first.
//
// main 在事件循环退出后调用。重复调用是安全的（只有第一次生效）；单个钩子
// panic 会被记录并继续执行其余钩子。
func RunShutdown() {
	shutdownOnce.Do(func() {
		shutdownMu.Lock()
		fns := shutdownFns
		shutdownFns = nil
		shutdownMu.Unlock()

		for i := len(fns) - 1; i >= 0; i-- {
			func(fn func()) {
				defer func() {
					if r := recover(); r != nil {
						logrus.Warnf("[shutdown] hook panic: %v", r)
					}
				}()
				fn()
			}(fns[i])
		}
	})
}
