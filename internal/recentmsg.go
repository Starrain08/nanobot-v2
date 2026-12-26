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

// quoteQuery is the information a quote event gives us for finding its target.
type quoteQuery struct {
	RefIdx      string
	AuthorOID   string
	Text        string
	Attachments []Attachment
	ForwardSig  string
}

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
	// OrigType is the gateway message_type (0 text/image, 102 forward, 103 quote).
	OrigType int
	// Attachments lets a quote of an image/file resolve back to the original
	// message even when the platform reissues rkey URLs or the ref_idx differs.
	Attachments []Attachment
	// ForwardSig is the normalized top-level node signature for type 102 forwards;
	// a quote of a merged-forward card uses a TMP ref_idx and reformatted text,
	// so this signature is the reliable fallback.
	ForwardSig string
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

// c2cRecentKey isolates C2C recent messages from group gids in the shared map.
func c2cRecentKey(uid int64) int64 {
	if uid > 0 {
		return -uid
	}
	return uid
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

func attachmentMatches(a, b Attachment) bool {
	if a.ContentType == "" || b.ContentType == "" || !strings.EqualFold(a.ContentType, b.ContentType) {
		return false
	}
	if a.Filename != "" && b.Filename != "" {
		return a.Filename == b.Filename
	}
	return a.Size > 0 && a.Size == b.Size && a.Width == b.Width && a.Height == b.Height
}

func quotedAttachmentsMatch(got, have []Attachment) bool {
	for _, q := range got {
		for _, m := range have {
			if attachmentMatches(q, m) {
				return true
			}
		}
	}
	return false
}

// resolveQuotedMessage maps a quote reference back to a real message.
// Order: exact REFIDX → attachment fingerprint (images/files) → forward node
// signature (quotes of a merged-forward card) → author + normalized content.
func (b *Bot) resolveQuotedMessage(gid int64, q quoteQuery) (recentMsg, bool) {
	g := b.recentOf(gid)
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	g.pruneLocked(now)
	if q.RefIdx != "" {
		for i := len(g.msgs) - 1; i >= 0; i-- {
			if g.msgs[i].RefIdx != "" && g.msgs[i].RefIdx == q.RefIdx {
				return g.msgs[i], true
			}
		}
	}
	if len(q.Attachments) > 0 {
		for i := len(g.msgs) - 1; i >= 0; i-- {
			if len(g.msgs[i].Attachments) > 0 && quotedAttachmentsMatch(q.Attachments, g.msgs[i].Attachments) {
				return g.msgs[i], true
			}
		}
	}
	if q.ForwardSig != "" {
		for i := len(g.msgs) - 1; i >= 0; i-- {
			if g.msgs[i].ForwardSig != "" && g.msgs[i].ForwardSig == q.ForwardSig {
				return g.msgs[i], true
			}
		}
	}
	want := normalizeQuoteText(q.Text)
	if want == "" && q.AuthorOID == "" {
		return recentMsg{}, false
	}
	for i := len(g.msgs) - 1; i >= 0; i-- {
		m := g.msgs[i]
		if q.AuthorOID != "" && m.AuthorOID != q.AuthorOID {
			continue
		}
		if want != "" && normalizeQuoteText(m.Text) != want {
			continue
		}
		return m, true
	}
	return recentMsg{}, false
}
