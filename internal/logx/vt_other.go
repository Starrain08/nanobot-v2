//go:build !windows

package logx

// enableANSI is a no-op outside Windows: ANSI is already native.
func enableANSI() {}
