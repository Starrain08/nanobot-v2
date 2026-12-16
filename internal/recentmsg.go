package nb

import (
	"strings"
	"sync"
	"time"
)

const (
	recentMsgTTL = 5 * time.Minute
	recentMsgMax = 200
)

// recentMsg is one message the bot has seen or sent in a group. Official events
// identify a quoted message only by REFIDX (msg_idx / ref_msg_idx) or by its
// author+content — never by the recallable message id. This cache bridges the
// two namespaces; the recall window is 2 minutes so 5 minutes in memory is plenty.
type recentMsg struct {
	MID       int64
	OID       string // platform message id (ROBOT1.0_...), usable by recall
	RefIdx    string // msg_idx for inbound, ext_info.ref_idx for outbound
	AuthorOID string
	Author    string
	Text      string
	At        time.Time
}

type recentGroup struct {
	mu   sync.Mutex
	msgs []recentMsg
}

// recentOf returns the per-group ring (zero-value safe).
func (b *Bot) recentOf(gid int64) *recentGroup {
	if v, ok := b.recent.Load(gid); ok {
		return v.(*recentGroup)
	}
	v, _ := b.recent.LoadOrStore(gid, &recentGroup{})
	return v.(*recentGroup)
}

func (g *recentGroup) pruneLocked(now time.Time) {
	cut := 0
	for cut < len(g.msgs) && now.Sub(g.msgs[cut].At) > recentMsgTTL {
		cut++
	}
	if cut > 0 {
		g.msgs = append(g.msgs[:0], g.msgs[cut:]...)
	}
}

// rememberRecentMessage records a group message for quote resolution.
func (b *Bot) rememberRecentMessage(gid int64, m recentMsg) {
	if gid == 0 {
		return
	}
	if m.At.IsZero() {
		m.At = time.Now()
	}
	g := b.recentOf(gid)
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	g.pruneLocked(now)
	g.msgs = append(g.msgs, m)
	if len(g.msgs) > recentMsgMax {
		g.msgs = append(g.msgs[:0], g.msgs[len(g.msgs)-recentMsgMax/2:]...)
	}
}

func normalizeQuoteText(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// resolveQuotedMessage maps a quote reference back to a real message.
// Order: exact REFIDX match, then author + normalized content (latest wins).
func (b *Bot) resolveQuotedMessage(gid int64, refIdx, authorOID, text string) (recentMsg, bool) {
	g := b.recentOf(gid)
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	g.pruneLocked(now)
	if refIdx != "" {
		for i := len(g.msgs) - 1; i >= 0; i-- {
			if g.msgs[i].RefIdx != "" && g.msgs[i].RefIdx == refIdx {
				return g.msgs[i], true
			}
		}
	}
	want := normalizeQuoteText(text)
	if want == "" && authorOID == "" {
		return recentMsg{}, false
	}
	for i := len(g.msgs) - 1; i >= 0; i-- {
		m := g.msgs[i]
		if authorOID != "" && m.AuthorOID != authorOID {
			continue
		}
		if want != "" && normalizeQuoteText(m.Text) != want {
			continue
		}
		return m, true
	}
	return recentMsg{}, false
}
