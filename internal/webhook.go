package nb

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// signingKey derives the ed25519 key pair from the bot secret.
//
// The secret is repeated until it fills the 32-byte seed, exactly as the
// documented sample does.
func (b *Bot) signingKey() (ed25519.PublicKey, ed25519.PrivateKey) {
	seed := b.cfg.Secret
	for len(seed) < ed25519.SeedSize {
		seed += seed
	}
	seed = seed[:ed25519.SeedSize]
	priv := ed25519.NewKeyFromSeed([]byte(seed))
	pub, _ := priv.Public().(ed25519.PublicKey)
	return pub, priv
}

// VerifySignature validates the X-Signature-Ed25519 header over
// timestamp+body, which is how the platform proves a callback is genuine.
func (b *Bot) VerifySignature(timestamp string, body []byte, sigHex string) bool {
	if timestamp == "" || sigHex == "" {
		return false
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize || sig[63]&224 != 0 {
		return false
	}
	pub, _ := b.signingKey()
	msg := make([]byte, 0, len(timestamp)+len(body))
	msg = append(msg, timestamp...)
	msg = append(msg, body...)
	return ed25519.Verify(pub, msg, sig)
}

// CallbackValidation answers the op=13 callback-verification handshake.
//
// The signing key is derived deterministically from the bot secret: the secret
// is repeated until it fills the 32-byte ed25519 seed, then the message
// `event_ts + plain_token` is signed (this mirrors the documented Go sample).
func (b *Bot) CallbackValidation(p *Payload) ([]byte, error) {
	var v struct {
		PlainToken string `json:"plain_token"`
		EventTs    string `json:"event_ts"`
	}
	if err := json.Unmarshal(p.D, &v); err != nil {
		return nil, err
	}
	_, priv := b.signingKey()
	sig := ed25519.Sign(priv, []byte(v.EventTs+v.PlainToken))
	return json.Marshal(map[string]string{
		"plain_token": v.PlainToken,
		"signature":   hex.EncodeToString(sig),
	})
}

// StartWebhook serves the callback endpoint.
//
// The platform only allows ports 80/443/8080/8443; anything else must sit
// behind a reverse proxy.
func (b *Bot) StartWebhook(cfg WebhookConfig) (*http.Server, error) {
	if cfg.Path == "" {
		cfg.Path = "/qqbot"
	}
	mux := http.NewServeMux()
	mux.HandleFunc(cfg.Path, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var p Payload
		if err := json.Unmarshal(body, &p); err != nil {
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		// Every callback except the op=13 handshake must be signed: an unsigned
		// or forged request would otherwise be able to inject events.
		if p.Op != OpCallbackVerify && !cfg.SkipVerify {
			ts := r.Header.Get("X-Signature-Timestamp")
			if !b.VerifySignature(ts, body, r.Header.Get("X-Signature-Ed25519")) {
				b.log.Warnf("webhook: rejected unsigned callback from %s", r.RemoteAddr)
				http.Error(w, "invalid signature", http.StatusUnauthorized)
				return
			}
			// 防重放：签名只证明"来自平台"，不证明"刚发出"。抓一次合法请求可以无限重放。
			// 窗口放宽到 ±10 分钟（平台与本机时钟可能有偏差）；时间戳缺失/非法时
			// 放行并告警——宁可重放风险，也不能因为时钟问题把所有回调拒掉。
			if ts != "" {
				if sec, err := strconv.ParseInt(ts, 10, 64); err == nil {
					if age := time.Since(time.Unix(sec, 0)); age > 10*time.Minute || age < -10*time.Minute {
						b.log.Warnf("webhook: rejected stale callback (age=%v) from %s", age.Round(time.Second), r.RemoteAddr)
						http.Error(w, "stale callback", http.StatusUnauthorized)
						return
					}
				} else {
					b.log.Warnf("webhook: 无法解析时间戳 %q，按放行处理", ts)
				}
			}
		}
		switch p.Op {
		case OpCallbackVerify:
			out, err := b.CallbackValidation(&p)
			if err != nil {
				http.Error(w, "verify failed", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(out)
		case OpDispatch:
			// ACK first: the platform retries on slow callbacks.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"op":12,"d":{}}`))
			raw := body
			go func() {
				// Feed 里任何 panic 都不能带崩进程（这是裸 goroutine，没有 recover）
				defer func() {
					if r := recover(); r != nil {
						b.log.Errorf("webhook feed panic: %v", r)
					}
				}()
				if err := b.Feed(raw); err != nil {
					b.log.Warnf("webhook feed: %v", err)
				}
			}()
		default:
			w.WriteHeader(http.StatusOK)
		}
	})

	addr := cfg.Addr
	if addr == "" {
		addr = ":8080"
	}
	if !portAllowed(addr) {
		b.log.Warnf("webhook addr %s uses a port outside 80/443/8080/8443; a reverse proxy is required", addr)
	}
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	b.webhookSrv = srv
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			b.log.Errorf("webhook server: %v", err)
		}
	}()
	return srv, nil
}

// portAllowed reports whether addr uses one of the callback ports the platform
// accepts.
func portAllowed(addr string) bool {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return true // cannot tell; do not block startup
	}
	switch strings.TrimSpace(port) {
	case "80", "443", "8080", "8443":
		return true
	}
	return false
}
