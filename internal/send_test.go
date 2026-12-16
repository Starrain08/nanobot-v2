package nb

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// TestWindowCorrelatesReply: 并发事件下，回复应当挂到它真正回应那条消息上。
func TestWindowCorrelatesReply(t *testing.T) {
	w := NewWindow()
	const self = int64(1)
	w.Touch(self, SceneGroup, "G", "MSG_A", 5, time.Minute)
	w.Touch(self, SceneGroup, "G", "MSG_B", 5, time.Minute) // B 最新

	// 针对 A 的回复：即使 B 后到，也必须用 A 的 msg_id
	tk, ok := w.NextFor(self, SceneGroup, "G", "MSG_A")
	if !ok || tk.MsgID != "MSG_A" {
		t.Fatalf("A 的回复拿到 %+v, want MSG_A", tk)
	}
	if tk.Seq != 1 {
		t.Fatalf("seq = %d, want 1", tk.Seq)
	}
	// 再来一条针对 A 的（第二条消息，seq 递增）
	tk2, _ := w.NextFor(self, SceneGroup, "G", "MSG_A")
	if tk2.MsgID != "MSG_A" || tk2.Seq != 2 {
		t.Fatalf("第二个 A 回复 = %+v", tk2)
	}
	// 没有 reply 提示时退回最新票据
	tk3, ok := w.NextFor(self, SceneGroup, "G", "")
	if !ok || tk3.MsgID != "MSG_B" {
		t.Fatalf("无提示时应当用最新票据: %+v", tk3)
	}
	// 引用了一条不存在的消息 → 也退回最新
	tk4, ok := w.NextFor(self, SceneGroup, "G", "MSG_UNKNOWN")
	if !ok || tk4.MsgID != "MSG_B" {
		t.Fatalf("未知消息 id 时应当退回最新票据: %+v", tk4)
	}
}

// TestFirstReplyLatencyIsDebug: 首条回复耗时只在 debug 级别输出，
// 且带上"此前空闲了多久"——这正是定位"待机后第一条指令慢"的关键数据。
func TestFirstReplyLatencyIsDebug(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()

	b, err := New(Config{
		AppID: "7301", Secret: "s", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none", Debug: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	var buf bytes.Buffer
	var mu sync.Mutex
	b.log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))

	if err := b.Feed(fakeplatform.EventAs("G_LAT", "U_LAT", "member", "hi", "MSG_LAT1")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SendGroup(context.Background(), "G_LAT",
		message.Message{message.Text("第一条回复")}); err != nil {
		t.Fatalf("send: %v", err)
	}

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if !strings.Contains(out, "首条回复耗时") {
		t.Fatalf("debug 模式下没有首条回复耗时日志:\n%s", out)
	}
	if !strings.Contains(out, "idle_before") {
		t.Fatalf("耗时日志里没有空闲时长:\n%s", out)
	}
}

// TestFirstReplyLatencySilentWithoutDebug: 不开 -D 时不该刷这条日志。
func TestFirstReplyLatencySilentWithoutDebug(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()

	b, err := New(Config{
		AppID: "7302", Secret: "s", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	var buf bytes.Buffer
	var mu sync.Mutex
	b.log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))

	if err := b.Feed(fakeplatform.EventAs("G_LAT2", "U_LAT2", "member", "hi", "MSG_LAT2")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SendGroup(context.Background(), "G_LAT2",
		message.Message{message.Text("x")}); err != nil {
		t.Fatalf("send: %v", err)
	}

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if strings.Contains(out, "首条回复耗时") {
		t.Fatalf("非 debug 模式不应输出:\n%s", out)
	}
}

// writerFunc 让测试把 b.log 的输出接到 bytes.Buffer 上（logrus 只认 io.Writer）。
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestRefundTicketRefundsQuotedTicket 守住"引用旧消息时退号退到那张旧票据"。
//
// NextFor 会按 message.Reply(msgID) 精确选票据；这张票据不一定是本会话最新
// 的那张。旧实现对账时只看最新票据，退号会退错/退不掉，被动额度被白记满。
func TestRefundTicketRefundsQuotedTicket(t *testing.T) {
	w := NewWindow()
	const self = int64(1)
	w.Touch(self, SceneGroup, "G", "MSG_OLD", 5, time.Minute)
	w.Touch(self, SceneGroup, "G", "MSG_NEW", 5, time.Minute)

	tick, ok := w.NextFor(self, SceneGroup, "G", "MSG_OLD")
	if !ok || tick.MsgID != "MSG_OLD" || tick.Seq != 1 {
		t.Fatalf("NextFor(old) = %+v, ok=%v", tick, ok)
	}
	w.RefundTicket(tick.MsgID, tick.Seq)

	again, ok := w.NextFor(self, SceneGroup, "G", "MSG_OLD")
	if !ok || again.Seq != 1 {
		t.Fatalf("退号后应重新拿到 seq=1，实际 %+v, ok=%v", again, ok)
	}
	// 最新票据不能被这次退号影响。
	newer, _ := w.Next(self, SceneGroup, "G")
	if newer == nil || newer.MsgID != "MSG_NEW" || newer.Seq != 1 {
		t.Fatalf("最新票据被污染: %+v", newer)
	}
}

// TestByMsgCapped 守住"按消息关联票据"表的硬上限。
//
// 群被动窗口有 60 分钟，期间每条入站消息都会写 byMsg；只删过期条目是不够的
// （压测 1000 条 → 1000 条留存）。超过 maxByMsg 后应淘汰最旧的，且最新消息
// 仍能精确关联到自己的票据。
func TestByMsgCapped(t *testing.T) {
	w := NewWindow()
	const self = int64(1)
	for i := 0; i < maxByMsg+500; i++ {
		w.Touch(self, SceneGroup, "G", fmt.Sprintf("MSG_%d", i), 5, time.Hour)
	}
	if n := len(w.byMsg); n > maxByMsg {
		t.Fatalf("byMsg = %d, want <= %d", n, maxByMsg)
	}
	latest := fmt.Sprintf("MSG_%d", maxByMsg+499)
	tick, ok := w.NextFor(self, SceneGroup, "G", latest)
	if !ok || tick.MsgID != latest {
		t.Fatalf("最新消息的票据被淘汰了: %+v, ok=%v", tick, ok)
	}
}
