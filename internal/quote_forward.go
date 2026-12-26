package nb

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// ForwardNode is one top-level message parsed from the platform's pre-rendered
// merged-forward transcript (message_type=102) or from the transcript carried
// in a quoted forward card. It is best-effort structure: the official gateway
// only gives the text transcript, so id/openid/attachments per node are not
// available and nested quote details remain in HasQuote/the raw text.
type ForwardNode struct {
	Index    int    `json:"index"`
	Content  string `json:"content"`
	Sender   string `json:"sender,omitempty"`
	HasQuote bool   `json:"has_quote,omitempty"`
}

func parseForwardTranscript(content string) []ForwardNode {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []ForwardNode
	cur := -1
	for _, ln := range lines {
		if ln == strings.TrimLeft(ln, " \t") && strings.HasPrefix(ln, "=== 消息 ") && strings.HasSuffix(strings.TrimSpace(ln), " ===") {
			out = append(out, ForwardNode{Index: len(out) + 1})
			cur = len(out) - 1
			continue
		}
		if cur < 0 || ln != strings.TrimLeft(ln, " \t") {
			continue // nested quote lines are indented; keep them in raw transcript only
		}
		switch {
		case strings.HasPrefix(ln, "[消息内容]"):
			if out[cur].Content == "" {
				out[cur].Content = strings.TrimSpace(strings.TrimPrefix(ln, "[消息内容]"))
			}
		case strings.HasPrefix(ln, "[发送者]"):
			out[cur].Sender = strings.TrimSpace(strings.TrimPrefix(ln, "[发送者]"))
		case strings.TrimSpace(ln) == "[关联消息]":
			out[cur].HasQuote = true
		}
	}
	return out
}

// quotedForwardTranscript parses the associated-message list that the platform
// puts in msg_elements[0].content when the user quotes a merged-forward card:
//
//	=== 消息 1 ===
//	[消息内容] [群聊的聊天记录]
//	[关联消息]
//	--- 第1条 ---
//	    [消息内容] ...
//	    [发送者] ...
func quotedForwardTranscript(content string) []ForwardNode {
	if !strings.Contains(content, "[群聊的聊天记录]") && !strings.Contains(content, "[聊天记录]") {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []ForwardNode
	cur := -1
	for _, ln := range lines {
		if ln == strings.TrimLeft(ln, " \t") && strings.HasPrefix(ln, "--- 第") && strings.HasSuffix(strings.TrimSpace(ln), "---") {
			out = append(out, ForwardNode{Index: len(out) + 1})
			cur = len(out) - 1
			continue
		}
		if cur < 0 {
			continue
		}
		switch {
		case strings.HasPrefix(ln, "    [消息内容]"):
			if out[cur].Content == "" {
				out[cur].Content = strings.TrimSpace(strings.TrimPrefix(ln, "    [消息内容]"))
			}
		case strings.HasPrefix(ln, "    [发送者]"):
			out[cur].Sender = strings.TrimSpace(strings.TrimPrefix(ln, "    [发送者]"))
		case ln == "    [关联消息]":
			out[cur].HasQuote = true
		}
	}
	return out
}

func normalizeForwardField(s string) string { return strings.Join(strings.Fields(s), " ") }

func forwardNodesSignature(nodes []ForwardNode) string {
	var b strings.Builder
	for _, n := range nodes {
		b.WriteString(normalizeForwardField(n.Content))
		b.WriteByte('\x1f')
		b.WriteString(normalizeForwardField(n.Sender))
		b.WriteByte('\x1e')
	}
	// recentMsg 里只存定长摘要，避免为每条转发缓存重复保存整份转录文本。
	return fmt.Sprintf("%x", sha256.Sum256([]byte(b.String())))
}

// forwardSignatureFromMessage returns a stable signature for a 102 forward event.
// Only type 102 is treated as a real forward (a user typing the same prefix as a
// normal text message must not be cached as one).
func forwardSignatureFromMessage(msgType int, content string) string {
	if msgType != 102 {
		return ""
	}
	nodes := parseForwardTranscript(content)
	if len(nodes) == 0 {
		return ""
	}
	return forwardNodesSignature(nodes)
}

func quotedForwardSignature(content string) string {
	nodes := quotedForwardTranscript(content)
	if len(nodes) == 0 {
		return ""
	}
	return forwardNodesSignature(nodes)
}

func quotedOriginalType(ev *MessageEvent) (int, bool) {
	if ev == nil || ev.ParallelMessage == nil {
		return 0, false
	}
	for _, n := range ev.ParallelMessage.MsgNodes {
		if n.MessageType != 0 || strings.TrimSpace(n.Content) != "" {
			return n.MessageType, true
		}
	}
	return 0, false
}
