//go:build !windows

package shindan

// wiggleMouse 在非 Windows 平台是空操作（没有等价的光标 API）。
func wiggleMouse() {}
