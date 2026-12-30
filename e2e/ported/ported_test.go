package ported_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	// The aggregator blank-imports every ported ZeroBot plugin.
	_ "github.com/FloatTech/NanoBot/v2/plugin/base16384"
	_ "github.com/FloatTech/NanoBot/v2/plugin/breakrepeat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/choose"
	_ "github.com/FloatTech/NanoBot/v2/plugin/chrev"
	_ "github.com/FloatTech/NanoBot/v2/plugin/gif"
	_ "github.com/FloatTech/NanoBot/v2/plugin/httpcat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/manage"
	_ "github.com/FloatTech/NanoBot/v2/plugin/manager"
	_ "github.com/FloatTech/NanoBot/v2/plugin/runcode"
	_ "github.com/FloatTech/NanoBot/v2/plugin/tarot"
	_ "github.com/FloatTech/NanoBot/v2/plugin/testmode"
	_ "github.com/FloatTech/NanoBot/v2/plugin/wife"

	// 运行期护栏（新群自动开启响应）
	_ "github.com/FloatTech/NanoBot/v2/plugin"
)

// reply is one message the fake platform received.
type reply struct {
	Content  string `json:"content"`
	Markdown struct {
		Content string `json:"content"`
	} `json:"markdown"`
	MsgID  string  `json:"msg_id"`
	MsgSeq float64 `json:"msg_seq"`
}

type harness struct {
	t   *testing.T
	fp  *fakeplatform.Platform
	bot *nb.Bot
	n   int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fp := fakeplatform.New()
	bot, err := nb.New(nb.Config{
		AppID: "9001", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	zero.Run(&zero.Config{
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 5 * time.Second,
	})
	time.Sleep(200 * time.Millisecond)
	return &harness{t: t, fp: fp, bot: bot}
}

func (h *harness) close() {
	_ = h.bot.Close()
	h.fp.Close()
}

// say feeds one group @-message and returns the first reply, if any.
func (h *harness) say(text string) (reply, bool) {
	h.t.Helper()
	h.n++
	msgID := "MSG_" + itoa(h.n)
	if err := h.bot.Feed(fakeplatform.Event("G_PORTED", "U_PORTED", text, msgID)); err != nil {
		h.t.Fatalf("feed %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var out reply
		_ = json.Unmarshal(r.Body, &out)
		if out.Content == "" && out.Markdown.Content != "" {
			out.Content = out.Markdown.Content
		}
		return out, true
	case <-time.After(2 * time.Second):
		return reply{}, false
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

// TestPortedChoose covers prefix matching + ctx.State["args"] + sender nickname.
func TestPortedChoose(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got, ok := h.say("选择 可口可乐还是百事可乐")
	if !ok {
		t.Fatal("choose: no reply")
	}
	if !strings.Contains(got.Content, "你最终会选") {
		t.Fatalf("choose reply = %q", got.Content)
	}
	// options list must be numbered 1..2
	if !strings.Contains(got.Content, "1, 可口可乐") {
		t.Fatalf("choose options missing: %q", got.Content)
	}
	if got.MsgID != "MSG_1" || got.MsgSeq != 1 {
		t.Fatalf("passive credential wrong: msg_id=%q seq=%v", got.MsgID, got.MsgSeq)
	}
}

// TestPortedChrev covers regex rules + regex_matched state.
func TestPortedChrev(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got, ok := h.say("翻转 abc")
	if !ok {
		t.Fatal("chrev: no reply")
	}
	// chrev reverses the string *and* maps each rune through its mirrored-glyph
	// table, so "abc" becomes the flipped "cba": ɔqɐ.
	if got.Content != "ɔqɐ" {
		t.Fatalf("chrev reply = %q, want ɔqɐ", got.Content)
	}
}

// TestPortedBase16384 covers another regex plugin with a non-trivial dependency
// (fumiama/go-base16384 + floatbox/crypto).
func TestPortedBase16384(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got, ok := h.say("加密 test")
	if !ok {
		t.Fatal("base16384: no reply")
	}
	if got.Content == "" || strings.Contains(got.Content, "失败") {
		t.Fatalf("base16384 reply = %q", got.Content)
	}
}

// TestPortedBreakRepeat covers typed matchers (engine.On("message/group")),
// OnlyGroup, HasPicture and a stateful threshold.
func TestPortedBreakRepeat(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	const repeated = "233333"
	var got reply
	var ok bool
	// throttle=3: the 5th identical message triggers.
	for i := 0; i < 5; i++ {
		got, ok = h.say(repeated)
		if ok && i < 4 {
			t.Fatalf("reply too early at repeat %d: %q", i+1, got.Content)
		}
	}
	if !ok {
		t.Fatal("breakrepeat: no reply after 5 repeats")
	}
	if got.Content == "" {
		t.Fatal("breakrepeat replied with empty content")
	}
}

// TestPassiveWindowAcrossPlugins sends three commands from three different
// messages and checks each reply quotes its own trigger (msg_seq restarts at 1).
func TestPassiveWindowAcrossPlugins(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for i, in := range []string{"翻转 one", "翻转 two", "翻转 three"} {
		got, ok := h.say(in)
		if !ok {
			t.Fatalf("%q: no reply", in)
		}
		want := "MSG_" + itoa(i+1)
		if got.MsgID != want {
			t.Fatalf("%q replied to %q, want %q", in, got.MsgID, want)
		}
		if got.MsgSeq != 1 {
			t.Fatalf("%q seq = %v, want 1", in, got.MsgSeq)
		}
	}
}
