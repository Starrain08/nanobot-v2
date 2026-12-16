package logx

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

func render(t *testing.T, f *Formatter, lvl logrus.Level) string {
	t.Helper()
	entry := &logrus.Entry{
		Logger:  logrus.New(),
		Level:   lvl,
		Message: "hello",
		Data:    logrus.Fields{"k": "v"},
	}
	entry.Time = time.Unix(1794570000, 0)
	out, err := f.Format(entry)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestLevelColours: every level gets its own ANSI colour.
func TestLevelColours(t *testing.T) {
	f := &Formatter{}
	cases := map[logrus.Level]string{
		logrus.DebugLevel: gray,
		logrus.InfoLevel:  green,
		logrus.WarnLevel:  yellow,
		logrus.ErrorLevel: red,
		logrus.FatalLevel: magenta,
	}
	for lvl, want := range cases {
		got := render(t, f, lvl)
		if !strings.Contains(got, want) {
			t.Fatalf("%s missing colour %q: %q", lvl, want, got)
		}
		if !strings.Contains(got, "hello") || !strings.Contains(got, "k=v") {
			t.Fatalf("%s lost message/fields: %q", lvl, got)
		}
	}
}

// TestNoColorKeepsTextClean is what a piped log file must look like.
func TestNoColorKeepsTextClean(t *testing.T) {
	f := &Formatter{NoColor: true}
	out := render(t, f, logrus.InfoLevel)
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("escape leaked: %q", out)
	}
	if !strings.Contains(out, "INFO hello") {
		t.Fatalf("unexpected format: %q", out)
	}
}

// TestNewLoggerUsesFormatter makes sure New wires the formatter in.
func TestNewLoggerUsesFormatter(t *testing.T) {
	l := New(false)
	var buf bytes.Buffer
	l.SetOutput(&buf)
	l.Info("x")
	if !strings.Contains(buf.String(), "INFO") {
		t.Fatalf("logger output = %q", buf.String())
	}
}

// TestIsPrefetchRun: 预热进程要能被认出来，否则它的 INFO 会和正式进程
// 重复一遍（"加载md5数据库..."出现两次就是这么来的）。
func TestIsPrefetchRun(t *testing.T) {
	old := os.Args
	defer func() { os.Args = old }()

	for _, args := range [][]string{
		{"nanobot", "-prefetch"},
		{"nanobot", "--prefetch"},
		{"nanobot", "-prefetch=true"},
		{"nanobot", "-config", "bots.yaml", "-prefetch"},
	} {
		os.Args = args
		if !isPrefetchRun() {
			t.Fatalf("%v 应当被识别为预热进程", args)
		}
	}
	for _, args := range [][]string{
		{"nanobot"},
		{"nanobot", "-config", "bots.yaml"},
		{"nanobot", "-D"},
		{"nanobot", "-noprefetch"},
	} {
		os.Args = args
		if isPrefetchRun() {
			t.Fatalf("%v 不应当被识别为预热进程", args)
		}
	}
}
