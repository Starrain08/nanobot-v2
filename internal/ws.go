package nb

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RomiChan/websocket"
	zero "github.com/wdvxdr1123/ZeroBot"
)

// errServerReconnect means the gateway sent op 7: 服务端要求重连（不是故障）。
var errServerReconnect = errors.New("server requested reconnect")

// 重连相关的判定阈值。做成变量而不是常量，测试里可以缩短。
var (
	// stableFor 是一次连接算"稳定"的门槛：活得比它久才把 attempt/退避清零。
	stableFor = 60 * time.Second
	// op7BurstWindow 内连续收到 op7BurstLimit 次 op7，就认为连接在被争抢。
	op7BurstWindow = 30 * time.Second
	op7BurstLimit  = 3
)

// errServerClosed means the gateway closed with a normal close code.
var errServerClosed = errors.New("server closed the connection")

// Driver implements zero.Driver: it feeds synthesized OneBot events into the
// ZeroBot kernel and serves as the APICaller for every action.
type Driver struct {
	b *Bot
}

// NewDriver wraps a bot.
func NewDriver(b *Bot) *Driver { return &Driver{b: b} }

// Connect starts the configured transport (websocket by default).
func (d *Driver) Connect() {
	d.b.Start()
}

// Listen blocks and forwards events to the kernel callback.
func (d *Driver) Listen(f func([]byte, zero.APICaller)) {
	zero.APICallers.Store(d.b.SelfID(), d)
	for {
		select {
		case raw := <-d.b.Events():
			f(raw, d)
		case <-d.b.Done():
			return
		}
	}
}

// CallAPI dispatches one OneBot action.
func (d *Driver) CallAPI(ctx context.Context, req zero.APIRequest) (zero.APIResponse, error) {
	return d.b.CallAPI(ctx, req)
}

// Start launches the transport without blocking.
func (b *Bot) Start() {
	switch b.cfg.Transport {
	case "none":
		return
	case "webhook":
		if b.cfg.Webhook == nil {
			b.log.Error("webhook transport selected without webhook config")
			return
		}
		srv, err := b.StartWebhook(*b.cfg.Webhook)
		if err != nil {
			b.log.Errorf("webhook: %v", err)
			return
		}
		b.log.Infof("webhook listening on %s%s", b.cfg.Webhook.Addr, b.cfg.Webhook.Path)
		go func() {
			<-b.done
			_ = srv.Close()
		}()
	default:
		go b.runWS()
	}
}

// gatewayInfo is the GET /gateway/bot response.
type gatewayInfo struct {
	URL    string `json:"url"`
	Shards int    `json:"shards"`
}

// runWS keeps a gateway connection alive with resume + backoff.
//
// Reconnect rules (docs §网关关闭码):
//
//	4004 token 无效        → 刷新 token，清掉 session，重连
//	4006/4007/4009         → session/seq 失效，清掉后重连
//	4008 限流              → 退避重连
//	4010-4014 / 4915       → 配置问题，重连没有意义
//	其它（网络中断等）      → 退避重连
//
// 两条硬性约束，缺了就会"长时间断线后不再重连"：
//
//  1. 成功 READY 后退避必须归零，否则一次长断网会把间隔抬到 60s 并一直保持；
//  2. 任何分支都必须先睡再重试。session 重置曾经是无延迟 continue，服务端持续
//     返回 4006 时会变成每秒数百次的热循环，最终被限流、看起来像卡死。
func (b *Bot) runWS() {
	backoff := time.Second
	var (
		sessionID string
		seq       int64
		attempts  int
		resets    int
		// op7 突发检测：服务端在短时间内反复要求重连，通常意味着同一个
		// AppID 在别处也建立了连接，两边互相把对方挤下线。
		op7Window time.Time
		op7Burst  int
		degraded  bool
		// 平台拒绝含 GROUP_MEMBER_EVENT 的 intents 时，退掉这一位重连一次。
		dropMemberIntent bool
	)
	const (
		maxBackoff    = 60 * time.Second
		maxFastResets = 3 // 连续 session 重置的快速重试次数
		resetDelay    = 500 * time.Millisecond
	)
	for {
		select {
		case <-b.done:
			return
		default:
		}
		attempts++
		startedAt := time.Now()

		ready, err := b.connectOnce(&sessionID, &seq)
		lived := time.Since(startedAt)
		// 只有"活得够久"的连接才清零计数与退避：否则一次 1 秒就断的连接
		// 会让 attempt 一直挂在 50 这类数字上，日志看不出真实频率。
		if lived >= stableFor {
			attempts = 1
			backoff = time.Second
			op7Burst = 0
			degraded = false
		}

		var fatal *fatalGatewayError
		if errors.As(err, &fatal) {
			// 4013/4014：平台不接受我们申请的 intents。最常见的是
			// GROUP_MEMBER_EVENT（入群/退群/入群申请）没被授权。
			// 退掉这一位再连一次，至少保证消息收发不受影响。
			if (fatal.code == 4013 || fatal.code == 4014) && int(b.intents.Load())&IntentGroupMember != 0 && !dropMemberIntent {
				dropMemberIntent = true
				b.intents.Store(b.intents.Load() &^ int64(IntentGroupMember))
				b.log.Warnf("gateway: 平台不接受含 GROUP_MEMBER_EVENT 的 intents，已关闭入群/退群/申请事件后重连")
				continue
			}
			b.log.Errorf("gateway: fatal close %d — check the intents/权限, not retrying", fatal.code)
			return
		}
		if ready {
			backoff = time.Second
			resets = 0
		}

		switch {
		case errors.Is(err, errServerClosed):
			// 服务端正常回收连接（维护/轮转）：这是例行重连，不该等退避。
			b.log.Infof("gateway: server closed the connection (attempt %d), resuming", attempts)
			if !degraded && bumpFastReconnect(&op7Window, &op7Burst) < op7BurstLimit {
				continue
			}
		case errors.Is(err, errServerReconnect):
			// 服务端主动要求重连（op 7）：不是故障，保留 session 直接 resume。
			bumpFastReconnect(&op7Window, &op7Burst)
			if op7Burst >= op7BurstLimit {
				// 反复被要求重连：多半是同一个 AppID 在别处也在线。
				b.log.Errorf("gateway: 服务端在 %s 内第 %d 次要求重连 —— 同一 AppID 很可能在别处也建立了连接"+
					"（本机另一个实例、另一台服务器或测试环境）。清空 session 重新 identify，并退避重连。",
					time.Since(op7Window).Round(time.Second), op7Burst)
				sessionID = ""
				atomic.StoreInt64(&seq, 0)
				op7Burst = 0
				op7Window = time.Time{}
				degraded = true
				if backoff < 5*time.Second {
					backoff = 5 * time.Second
				}
				break
			}
			// 正常轮转，不需要每轮都刷 INFO；要看细节开 -D。
			b.log.Debugf("gateway: server requested reconnect (attempt %d, uptime %s), resuming",
				attempts, lived.Round(time.Second))
			if !degraded {
				// 服务端要求的重连要立刻执行：等一秒退避，用户的下一条指令
				// 就晚一秒才有人收（"长时间待机后第一次指令慢"）。
				continue
			}
		case errors.Is(err, errSessionReset):
			resets++
			if resets <= maxFastResets {
				b.log.Infof("gateway: session reset (%d/%d), re-identifying", resets, maxFastResets)
				select {
				case <-b.done:
					return
				case <-time.After(resetDelay):
				}
				continue
			}
			b.log.Warnf("gateway: session keeps resetting (attempt %d), backing off %s", attempts, backoff)
		case err != nil:
			b.log.Warnf("gateway: %v (attempt %d, retry in %s)", err, attempts, backoff)
		default:
			b.log.Infof("gateway: connection closed (attempt %d)", attempts)
		}

		select {
		case <-b.done:
			return
		case <-time.After(jitter(backoff)):
		}
		if backoff < maxBackoff {
			backoff *= 2
		}
	}
}

// bumpFastReconnect 记录一次"服务端发起的重连"，返回当前窗口内的次数。
// 窗口外自动清零。
func bumpFastReconnect(window *time.Time, burst *int) int {
	if window.IsZero() || time.Since(*window) > op7BurstWindow {
		*window = time.Now()
		*burst = 0
	}
	*burst++
	return *burst
}

// jitter spreads reconnects of many bots by ±20%.
func jitter(d time.Duration) time.Duration {
	delta := time.Duration(rand.Int63n(int64(d)/5 + 1))
	return d - delta/2 + delta
}

func (b *Bot) connectOnce(sessionID *string, seq *int64) (ready bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var gw gatewayInfo
	if err := b.api.Do(ctx, "GET", "/gateway/bot", nil, &gw); err != nil {
		return false, err
	}
	if gw.URL == "" {
		return false, errNoGateway
	}
	dialer := *websocket.DefaultDialer
	conn, _, err := dialer.DialContext(ctx, gw.URL+"?v=10&encoding=json", nil)
	if err != nil {
		return false, err
	}
	defer conn.Close()

	// 1) hello
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	_, hello, err := conn.ReadMessage()
	if err != nil {
		return false, err
	}
	var hp struct {
		Op int `json:"op"`
		D  struct {
			Interval int `json:"heartbeat_interval"`
		} `json:"d"`
	}
	if err := json.Unmarshal(hello, &hp); err != nil {
		return false, err
	}
	interval := time.Duration(hp.D.Interval) * time.Millisecond
	if interval <= 0 {
		interval = 40 * time.Second
	}

	// 2) heartbeat
	//
	// 写操作要串行：心跳 goroutine、读循环里的「服务端要求心跳」应答、以及
	// identify/resume 都可能同时往同一个连接写。
	var writeMu sync.Mutex
	send := func(v interface{}) error {
		buf, _ := json.Marshal(v)
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteMessage(websocket.TextMessage, buf)
	}
	beat := func() error {
		payload := map[string]interface{}{"op": OpHeartbeat, "d": atomic.LoadInt64(seq)}
		if atomic.LoadInt64(seq) == 0 {
			payload["d"] = nil
		}
		return send(payload)
	}
	var lastAck atomic.Int64 // 最近一次收到 op11 的时间（UnixNano）
	lastAck.Store(time.Now().UnixNano())

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				// 服务端不 ACK 说明链路已经半死（NAT 超时、假连接）：
				// 主动关闭，让读循环立刻失败并触发重连。
				if time.Since(time.Unix(0, lastAck.Load())) > 5*interval/2 {
					b.log.Warnf("gateway: no heartbeat ACK for %s, reconnecting", time.Since(time.Unix(0, lastAck.Load())).Round(time.Millisecond))
					_ = conn.Close()
					return
				}
				if err := beat(); err != nil {
					// 网络已经断了：主动关闭，让读循环立刻失败并触发重连，
					// 不用等读超时（约 2 个心跳周期）。
					_ = conn.Close()
					return
				}
			}
		}
	}()

	// 3) identify or resume
	tok, err := b.token.Get(ctx)
	if err != nil {
		return false, err
	}
	var auth map[string]interface{}
	if *sessionID != "" {
		auth = map[string]interface{}{
			"op": OpResume,
			"d": map[string]interface{}{
				"token":      "QQBot " + tok,
				"session_id": *sessionID,
				"seq":        atomic.LoadInt64(seq),
			},
		}
	} else {
		auth = map[string]interface{}{
			"op": OpIdentify,
			"d": map[string]interface{}{
				"token":      "QQBot " + tok,
				"intents":    int(b.intents.Load()),
				"shard":      []int{b.cfg.ShardIndex, b.cfg.ShardCount},
				"properties": map[string]string{"$os": "linux", "$browser": "nanobot-v2", "$device": "nanobot-v2"},
			},
		}
	}
	if err := send(auth); err != nil {
		return false, err
	}

	// 4) dispatch loop
	for {
		conn.SetReadDeadline(time.Now().Add(interval * 2))
		_, raw, err := conn.ReadMessage()
		if err != nil {
			// 4013/4014 mean the intents we asked for are not granted; 4915
			// means the bot is banned. Retrying forever would just spam.
			var ce *websocket.CloseError
			if errors.As(err, &ce) {
				switch ce.Code {
				case 4004: // token 失效：换一个再连
					_, _ = b.token.Refresh(context.Background())
					*sessionID = ""
					return ready, errSessionReset
				case 4006, 4009, 4011: // session 失效 / 超时 / 连接过期
					// 4011 属于"连接过期"，清 session 重连即可，不是配置错误。
					*sessionID = ""
					return ready, errSessionReset
				case 4007: // seq 不连续
					*sessionID = ""
					atomic.StoreInt64(seq, 0)
					return ready, errSessionReset
				case 4010, 4012, 4013, 4014, 4914, 4915: // 配置/封禁类，重试无意义
					return ready, &fatalGatewayError{code: ce.Code}
				case 1000, 1001, 1005: // 服务端正常关闭（维护/回收），不算错误
					return ready, errServerClosed
				}
			}
			return ready, err
		}
		var p Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			continue
		}
		switch p.Op {
		case OpDispatch:
			if p.Seq > 0 {
				atomic.StoreInt64(seq, int64(p.Seq))
			}
			if p.Type == "RESUMED" {
				// resume 成功也算"连接可用"，否则这轮连接会被当成失败，
				// 退避一路翻倍到 60s，指令就会越等越久。
				ready = true
				b.log.Debugf("gateway: resumed session %s at seq %d", *sessionID, atomic.LoadInt64(seq))
				continue
			}
			if p.Type == "READY" {
				var readyInfo struct {
					SessionID string `json:"session_id"`
					User      struct {
						Username string `json:"username"`
					} `json:"user"`
				}
				if json.Unmarshal(p.D, &readyInfo) == nil {
					*sessionID = readyInfo.SessionID
					b.setNick(readyInfo.User.Username)
					ready = true
					b.log.Infof("gateway ready as %q (session %s)", b.Nick(), readyInfo.SessionID)
				}
				continue
			}
			// 投递延迟：事件里的 timestamp 是服务端产生事件的时间。
			// 差得远说明消息在断线/重连窗口里滞留过 —— 这正是"待机久了
			// 第一条指令很慢"的量化证据。
			var meta struct {
				Timestamp int64 `json:"timestamp"`
			}
			if json.Unmarshal(p.D, &meta) == nil && meta.Timestamp > 0 {
				if late := time.Since(time.Unix(meta.Timestamp, 0)); late > 5*time.Second {
					b.log.Warnf("gateway: event %s delivered %s late (seq %d)", p.Type, late.Round(time.Millisecond), p.Seq)
				}
			}
			if err := b.Feed(raw); err != nil {
				b.log.Warnf("feed: %v", err)
			}
		case OpHeartbeatACK:
			lastAck.Store(time.Now().UnixNano())
		case OpHeartbeat:
			// 服务端主动要求心跳（opcode 表里 Heartbeat 是 Send/Receive），
			// 立刻回一个，否则会被判定为无响应。
			if err := beat(); err != nil {
				_ = conn.Close()
				return ready, err
			}
		case OpReconnect:
			return ready, errServerReconnect
		case OpInvalidSession:
			// d=true 表示还能 resume，false 则 seq 也要清掉。
			*sessionID = ""
			var resumable bool
			if json.Unmarshal(p.D, &resumable) == nil && !resumable {
				atomic.StoreInt64(seq, 0)
			}
			return ready, errSessionReset
		}
	}
}

var (
	errNoGateway    = &EmbeddedError{ErrCode: -1, Message: "gateway url empty"}
	errSessionReset = errors.New("gateway: session reset")
)

// fatalGatewayError marks a close code that retrying cannot fix.
type fatalGatewayError struct{ code int }

func (e *fatalGatewayError) Error() string {
	return "gateway: fatal close code " + itoa(e.code)
}
