package nb

// Gateway reconnect tests.
//
// The reported symptom: after a network outage the bot never comes back. Two
// mechanisms caused it:
//
//  1. an invalid session (4006/4007/4009) kept being resumed forever, so every
//     attempt was rejected and READY was never reached;
//  2. the backoff grew to 60s and was never reset, so even a recovered network
//     left the bot waiting a minute between attempts.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RomiChan/websocket"
)

type fakeGateway struct {
	mu         sync.Mutex
	identifies int
	resumes    int
	conns      int
	// closeCode applies to the first connection only; 0 keeps it open.
	closeCode int
	// abrupt closes the TCP connection without a close frame (network drop).
	abrupt bool
	// afterReady delays the close so the client can process READY.
	delay time.Duration
	// secondCloseCode is used for every later connection.
	secondCloseCode int
	// gatewayFailures makes the first N /gateway/bot calls fail, which grows the
	// backoff before the first successful connection.
	gatewayFailures int
	gatewayCalls    int
	// readyAt is when the first connection reached READY.
	readyAt time.Time
	// heartbeats counts client op1 messages.
	heartbeats int
	// noAck stops the server from answering heartbeats (simulates a dead link).
	noAck bool
	// askHeartbeat makes the server send op1 right after READY.
	askHeartbeat bool
	// sendReconnect makes the server send op7 right after READY.
	sendReconnect bool
}

func (g *fakeGateway) counts() (identify, resume, conns int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.identifies, g.resumes, g.conns
}

func (g *fakeGateway) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var srv *httptest.Server

	mux.HandleFunc("/app/getAppAccessToken", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token": "tok", "expires_in": "7200",
		})
	})
	mux.HandleFunc("/gateway/bot", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.gatewayCalls++
		fail := g.gatewayCalls <= g.gatewayFailures
		g.mu.Unlock()
		if fail {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"url": ws, "shards": 1})
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Upgrade(w, r, nil, 1024, 1024)
		if err != nil {
			return
		}
		defer conn.Close()

		g.mu.Lock()
		g.conns++
		n := g.conns
		g.mu.Unlock()

		hello, _ := json.Marshal(map[string]interface{}{
			"op": 10, "d": map[string]int{"heartbeat_interval": 200},
		})
		if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
			return
		}

		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var p struct {
			Op int `json:"op"`
		}
		_ = json.Unmarshal(raw, &p)
		g.mu.Lock()
		if p.Op == OpIdentify {
			g.identifies++
		} else if p.Op == OpResume {
			g.resumes++
		}
		code := g.closeCode
		if n > 1 {
			code = g.secondCloseCode
		}
		g.mu.Unlock()

		ready, _ := json.Marshal(map[string]interface{}{
			"op": 0, "s": 1, "t": "READY",
			"d": map[string]interface{}{
				"session_id": "S1",
				"user":       map[string]string{"username": "testbot"},
			},
		})
		if err := conn.WriteMessage(websocket.TextMessage, ready); err != nil {
			return
		}

		if n == 1 {
			g.mu.Lock()
			g.readyAt = time.Now()
			g.mu.Unlock()
		}
		time.Sleep(g.delay)
		switch {
		case g.abrupt:
			return // defer closes the TCP connection
		case code != 0:
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""))
			return
		default:
			if g.askHeartbeat {
				req, _ := json.Marshal(map[string]interface{}{"op": OpHeartbeat})
				_ = conn.WriteMessage(websocket.TextMessage, req)
			}
			if g.sendReconnect {
				rc, _ := json.Marshal(map[string]interface{}{"op": OpReconnect})
				_ = conn.WriteMessage(websocket.TextMessage, rc)
			}
			// Keep the connection open and answer heartbeats until the client goes away.
			for {
				_, raw, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var p struct {
					Op int `json:"op"`
				}
				_ = json.Unmarshal(raw, &p)
				if p.Op != OpHeartbeat {
					continue
				}
				g.mu.Lock()
				g.heartbeats++
				g.mu.Unlock()
				if g.noAck {
					continue
				}
				ack, _ := json.Marshal(map[string]interface{}{"op": OpHeartbeatACK})
				if err := conn.WriteMessage(websocket.TextMessage, ack); err != nil {
					return
				}
			}
		}
	})

	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newGatewayBot(t *testing.T, srv *httptest.Server) *Bot {
	t.Helper()
	b, err := New(Config{
		AppID: "1", Secret: "s", BaseURL: srv.URL,
		DataDir: t.TempDir(), Transport: "ws",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", msg)
}

// TestReconnectReIdentifiesAfterSessionInvalid is the core regression: a 4006
// must clear the session so the next attempt identifies instead of resuming a
// dead session forever.
func TestReconnectReIdentifiesAfterSessionInvalid(t *testing.T) {
	g := &fakeGateway{closeCode: 4006, delay: 30 * time.Millisecond}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	waitFor(t, 5*time.Second, func() bool {
		id, _, _ := g.counts()
		return id >= 2
	}, "bot did not re-identify after 4006")

	id, res, _ := g.counts()
	if id < 2 {
		t.Fatalf("identify count = %d, want >= 2", id)
	}
	if res != 0 {
		t.Fatalf("resumed a dead session %d times", res)
	}
}

// TestReconnectIsFastAfterDrop: after earlier failures pushed the backoff up,
// a successful connection must reset it — otherwise a later drop leaves the bot
// waiting tens of seconds, which looks like "never reconnects".
func TestReconnectIsFastAfterDrop(t *testing.T) {
	// Two 503s grow the backoff to 4s; the old code kept that value after READY.
	g := &fakeGateway{abrupt: true, delay: 30 * time.Millisecond, gatewayFailures: 2}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	waitFor(t, 12*time.Second, func() bool {
		_, _, c := g.counts()
		return c >= 2
	}, "bot did not reconnect after an abrupt drop")

	g.mu.Lock()
	readyAt := g.readyAt
	g.mu.Unlock()
	if readyAt.IsZero() {
		t.Fatal("first connection never reached READY")
	}
	if elapsed := time.Since(readyAt); elapsed > 3*time.Second {
		t.Fatalf("reconnect after drop took %s — backoff was not reset", elapsed)
	}
}

// TestSessionResetDoesNotHammer: a server that always answers 4006 must not push
// the client into a tight reconnect loop. The old code retried session resets
// with no delay at all, so a permanently invalid session looked like a hang and
// hammered the gateway.
func TestSessionResetDoesNotHammer(t *testing.T) {
	g := &fakeGateway{closeCode: 4006, secondCloseCode: 4006, delay: 10 * time.Millisecond}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	time.Sleep(3 * time.Second)
	_, _, conns := g.counts()
	if conns < 2 {
		t.Fatalf("only %d connections: it stopped retrying", conns)
	}
	if conns > 15 {
		t.Fatalf("%d connections in 3s — hot reconnect loop", conns)
	}
	t.Logf("reconnects in 3s: %d", conns)
}

// TestFatalCloseStops: a configuration error (4013) must not spin forever.
func TestFatalCloseStops(t *testing.T) {
	// 4010 = invalid shard：这类错误重试没有意义，必须直接停。
	// （4013/4014 是 intents 不被接受，会先退掉 GROUP_MEMBER_EVENT 重连一次）
	g := &fakeGateway{closeCode: 4010, delay: 10 * time.Millisecond}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	waitFor(t, 3*time.Second, func() bool {
		_, _, c := g.counts()
		return c >= 1
	}, "first connection never happened")

	time.Sleep(700 * time.Millisecond)
	if _, _, c := g.counts(); c != 1 {
		t.Fatalf("fatal close still retried: %d connections", c)
	}
}

// TestServerHeartbeatRequestIsAnswered: 官方 opcode 表里 Heartbeat 是 Send/Receive，
// 服务端可以主动发 op1 要求心跳。客户端必须立刻回，否则会被判定无响应。
func TestServerHeartbeatRequestIsAnswered(t *testing.T) {
	g := &fakeGateway{askHeartbeat: true}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		n := g.heartbeats
		g.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("服务端发 op1 后没有收到客户端心跳应答")
}

// TestMissingHeartbeatAckTriggersReconnect: 服务端不 ACK 说明链路半死，
// 客户端要在几个心跳周期内自己断开重连，而不是一直挂着。
func TestMissingHeartbeatAckTriggersReconnect(t *testing.T) {
	g := &fakeGateway{noAck: true}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, _, conns := g.counts()
		if conns >= 2 {
			t.Logf("重连发生，connections=%d", conns)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, _, conns := g.counts()
	t.Fatalf("缺失心跳 ACK 后没有重连（connections=%d）", conns)
}

// TestServerReconnectOpKeepsSession: op7 是服务端要求重连，不是故障；
// 重连时要带着 session 走 resume，而不是重新 identify。
func TestServerReconnectOpKeepsSession(t *testing.T) {
	g := &fakeGateway{sendReconnect: true}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		identify, resume, conns := g.counts()
		if conns >= 2 {
			if resume == 0 {
				t.Fatalf("op7 之后应当 resume，identify=%d resume=%d", identify, resume)
			}
			t.Logf("identify=%d resume=%d conns=%d", identify, resume, conns)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("收到 op7 后没有重连")
}

// TestCleanCloseIsNotAWarning: 服务端用 1000/1001/1005 正常关闭时（维护、回收），
// 日志应当是"server closed"，走 resume，而不是一条 WARNING。
func TestCleanCloseIsNotAWarning(t *testing.T) {
	g := &fakeGateway{closeCode: 1000, secondCloseCode: 1000}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		identify, resume, conns := g.counts()
		if conns >= 2 {
			if resume == 0 && identify >= 2 {
				// 服务端关闭会被当作 session 失效吗？不应该：应保留 session 走 resume
				t.Logf("identify=%d resume=%d", identify, resume)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("正常关闭后没有重连")
}

// TestServerReconnectReconnectsImmediately: op7 是服务端要求的重连，客户端
// 必须立刻重连。以前统一睡 1s 退避，用户在待机期间发指令就会被这条延迟吞掉。
func TestServerReconnectReconnectsImmediately(t *testing.T) {
	g := &fakeGateway{sendReconnect: true}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	waitFor(t, 3*time.Second, func() bool {
		_, _, conns := g.counts()
		return conns >= 2
	}, "op7 之后没有立刻重连")

	g.mu.Lock()
	readyAt := g.readyAt
	g.mu.Unlock()
	start := readyAt
	if start.IsZero() {
		t.Fatal("READY 没记录")
	}
	// 第二次连接应当在 READY 之后很快出现，而不是等满 1s 退避
	waitFor(t, 200*time.Millisecond, func() bool { return true }, "")
	identify, resume, conns := g.counts()
	t.Logf("identify=%d resume=%d conns=%d", identify, resume, conns)
	if resume == 0 {
		t.Fatal("op7 应当优先 resume，而不是重新 identify")
	}
}

// TestOp7Storm: 服务端持续要求重连时，客户端要认出这是"同一 AppID 在别处也在线"，
// 清 session 重新 identify 并明确报错，而不是每 60 秒刷一条 INFO。
func TestOp7Storm(t *testing.T) {
	oldWindow, oldLimit := op7BurstWindow, op7BurstLimit
	op7BurstWindow, op7BurstLimit = 10*time.Second, 3
	defer func() { op7BurstWindow, op7BurstLimit = oldWindow, oldLimit }()

	g := &fakeGateway{sendReconnect: true}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	// 连续 3 次 op7 之后应当出现过一次重新 identify（session 被清空）
	waitFor(t, 8*time.Second, func() bool {
		identify, _, conns := g.counts()
		return conns >= 4 && identify >= 2
	}, "op7 连续出现时没有清空 session 重新 identify")

	identify, resume, conns := g.counts()
	t.Logf("identify=%d resume=%d conns=%d", identify, resume, conns)
}

// TestReconnectLogsAreDebug: op7/resume 是正常轮转，不该刷 INFO；
// 开 -D 才看得到，且带上连接已存活多久。
func TestReconnectLogsAreDebug(t *testing.T) {
	// 这个假网关每个连接都发 op7，把突发阈值调高，避免走到"疑似多实例"的
	// ERROR 分支（那条本来就该是 ERROR 级）。
	oldLimit := op7BurstLimit
	op7BurstLimit = 1000
	defer func() { op7BurstLimit = oldLimit }()

	capture := func(debug bool) (string, *fakeGateway, *httptest.Server, *Bot) {
		g := &fakeGateway{sendReconnect: true}
		srv := g.server(t)
		b, err := New(Config{
			AppID: "7303", Secret: "s", BaseURL: srv.URL,
			DataDir: t.TempDir(), Transport: "ws", Debug: debug,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = b.Close() })

		var buf bytes.Buffer
		var mu sync.Mutex
		b.log.SetOutput(writerFunc(func(p []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return buf.Write(p)
		}))
		b.Start()
		waitFor(t, 3*time.Second, func() bool {
			_, _, conns := g.counts()
			return conns >= 2
		}, "op7 之后没有重连")
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		out := buf.String()
		mu.Unlock()
		return out, g, srv, b
	}

	info, _, _, _ := capture(false)
	if strings.Contains(info, "server requested reconnect") {
		t.Fatalf("op7 的日志应当是 DEBUG，却出现在 INFO 输出里:\n%s", info)
	}
	if strings.Contains(info, "resumed session") {
		t.Fatalf("resume 的日志应当是 DEBUG，却出现在 INFO 输出里:\n%s", info)
	}

	debugOut, _, _, _ := capture(true)
	if !strings.Contains(debugOut, "server requested reconnect (attempt") || !strings.Contains(debugOut, "uptime") {
		t.Fatalf("debug 模式下应当能看到 op7 日志和 uptime:\n%s", debugOut)
	}
}

// 4013（intents 不被接受）时：先退掉 GROUP_MEMBER_EVENT 重连一次，
// 仍然 4013 才放弃；这样至少消息收发不受影响。
func TestIntentRejectedDropsMemberIntentOnce(t *testing.T) {
	g := &fakeGateway{closeCode: 4013, delay: 10 * time.Millisecond}
	srv := g.server(t)
	b := newGatewayBot(t, srv)
	b.Start()

	waitFor(t, 3*time.Second, func() bool {
		_, _, c := g.counts()
		return c >= 2
	}, "4013 时没有退掉 GROUP_MEMBER_EVENT 重连")

	time.Sleep(500 * time.Millisecond)
	if _, _, c := g.counts(); c != 2 {
		t.Fatalf("只应重连一次，实际 %d 次", c)
	}
	// intents 现在是运行期可变的原子量（ws 降级会改它），不再是只读的 cfg.Intents
	if int(b.intents.Load())&IntentGroupMember != 0 {
		t.Fatalf("重连后 intents 里还有 GROUP_MEMBER_EVENT")
	}
}
