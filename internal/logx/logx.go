// Package logx configures the logging used by the base and by ZeroBot.
//
// Levels get distinct ANSI colours so a long running console stays readable:
//
//	DEBUG  灰
//	INFO   绿
//	WARNING 黄
//	ERROR  红
//	FATAL  洋红
//
// Colour is skipped when stdout is not a terminal or NO_COLOR is set, so piping
// to a file still yields clean text.
package logx

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/sirupsen/logrus"
)

const (
	reset   = "\x1b[0m"
	red     = "\x1b[31m"
	green   = "\x1b[32m"
	yellow  = "\x1b[33m"
	magenta = "\x1b[35m"
	gray    = "\x1b[90m"
	bold    = "\x1b[1m"
)

var levelColor = map[logrus.Level]string{
	logrus.DebugLevel: gray,
	logrus.InfoLevel:  green,
	logrus.WarnLevel:  yellow,
	logrus.ErrorLevel: red,
	logrus.FatalLevel: magenta + bold,
	logrus.PanicLevel: magenta + bold,
}

// Formatter renders "HH:MM:SS LEVEL message key=value".
type Formatter struct {
	// NoColor disables ANSI escapes.
	NoColor bool
}

// Format implements logrus.Formatter.
func (f *Formatter) Format(e *logrus.Entry) ([]byte, error) {
	var b strings.Builder

	b.WriteString(e.Time.Format("15:04:05"))
	b.WriteByte(' ')

	lvl := strings.ToUpper(e.Level.String())
	if c, ok := levelColor[e.Level]; ok && !f.NoColor {
		b.WriteString(c)
		b.WriteString(lvl)
		b.WriteString(reset)
	} else {
		b.WriteString(lvl)
	}

	if e.Message != "" {
		b.WriteByte(' ')
		b.WriteString(e.Message)
	}

	if len(e.Data) > 0 {
		keys := make([]string, 0, len(e.Data))
		for k := range e.Data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, " %s=%v", k, e.Data[k])
		}
	}
	b.WriteByte('\n')
	return []byte(b.String()), nil
}

// colorEnabled reports whether ANSI escapes make sense on stdout.
//
// CLICOLOR_FORCE=1 forces them (useful when redirecting to a file you will view
// later), NO_COLOR disables them, otherwise a terminal is required.
func colorEnabled() bool {
	if v := os.Getenv("NO_COLOR"); v != "" {
		return false
	}
	if v := os.Getenv("CLICOLOR_FORCE"); v != "" && v != "0" {
		return true
	}
	st, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}

// Logger is the concrete type returned by New.
type Logger = logrus.Logger

// New builds a logger with the shared format.
func New(debug bool) *logrus.Logger {
	l := logrus.New()
	l.SetOutput(os.Stdout)
	l.SetFormatter(&Formatter{NoColor: !colorEnabled()})
	if debug {
		l.SetLevel(logrus.DebugLevel)
	} else {
		l.SetLevel(logrus.InfoLevel)
	}
	return l
}

// init installs the format before any other package's init runs, so the
// ecosystem's own startup logs (floatbox / zbputils) are formatted too.
func init() {
	if isPrefetchRun() {
		// 预热进程只是为了把素材拉进本地缓存：它的 INFO 全是 floatbox /
		// control 的"加载 md5 数据库""下载 xxx"之类，正式进程重启启动时还会
		// 再来一遍，日志里就会看到两行一模一样的东西。这里直接压到 WARN，
		// 出错时仍然看得见。
		Setup(false)
		logrus.SetLevel(logrus.WarnLevel)
		return
	}
	Setup(false)
}

// isPrefetchRun 判断当前进程是不是 `-prefetch` 预热进程。
//
// 参数在 main 里才解析，而本包的 init 早于 main，所以直接看 os.Args。
func isPrefetchRun() bool {
	for _, a := range os.Args[1:] {
		if a == "-prefetch" || a == "--prefetch" || a == "-prefetch=true" {
			return true
		}
	}
	return false
}

// Setup also configures the standard logger, which ZeroBot and its plugins use.
//
// 预热进程（-prefetch）只保留 WARN 及以上：它的 INFO 全是 floatbox / control 的
// "加载 md5 数据库""下载 xxx"，正式进程启动时还会再来一遍，日志里就会看到
// 两行一模一样的内容。
func Setup(debug bool) {
	enableANSI()
	f := &Formatter{NoColor: !colorEnabled()}
	logrus.SetOutput(os.Stdout)
	logrus.SetFormatter(f)
	switch {
	case debug:
		logrus.SetLevel(logrus.DebugLevel)
	case isPrefetchRun():
		logrus.SetLevel(logrus.WarnLevel)
	default:
		logrus.SetLevel(logrus.InfoLevel)
	}
}
