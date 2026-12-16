//go:build windows

package logx

import (
	"os"
	"syscall"
	"unsafe"
)

// enableANSI turns on virtual-terminal processing for the console, so Windows
// cmd/PowerShell renders the ANSI colours we emit.
func enableANSI() {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getMode := kernel32.NewProc("GetConsoleMode")
	setMode := kernel32.NewProc("SetConsoleMode")

	var mode uint32
	h := syscall.Handle(os.Stdout.Fd())
	r, _, _ := getMode.Call(uintptr(h), uintptr(unsafe.Pointer(&mode)))
	if r == 0 {
		return
	}
	const enableVirtualTerminalProcessing = 0x0004
	_, _, _ = setMode.Call(uintptr(h), uintptr(mode|enableVirtualTerminalProcessing))
}
