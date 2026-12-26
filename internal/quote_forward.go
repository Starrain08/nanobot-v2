package nb

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ForwardNode is one top-level message parsed from the platform's pre-rendered
// merged-forward transcript (message_type=102) or from the transcript carried
// in a quoted forward card. It is best-effort structure: the official gateway
// only gives the text transcript, so id/openid/attachments per node are not
// available and nested quote details remain in HasQuote/the raw text.
type ForwardNode struct {
	Index       int                 `json:"index"`
	Content     string              `json:"content"`
	Sender      string              `json:"sender,omitempty"`
	HasQuote    bool                `json:"has_quote,omitempty"`
	Attachments []ForwardAttachment `json:"attachments,omitempty"`
}

// ForwardAttachment is one [附件N] line in a merged-forward transcript.
// Real captures: images carry a signed URL + 尺寸/大小/文件名; files carry only
// 文件名/大小 (no URL) in the transcript. Signed URL query values are temporary.
type ForwardAttachment struct {
	Index      int    `json:"index"`
	Kind       string `json:"kind,omitempty"` // image/file/video/voice/原样
	Filename   string `json:"filename,omitempty"`
	Size       string `json:"size,omitempty"`
	Dimensions string `json:"dimensions,omitempty"`
	URL        string `json:"url,omitempty"`
}

func forwardAttachmentKind(raw string) string {
	switch strings.TrimSpace(raw) {
	case "图片":
		return "image"
	case "文件":
		return "file"
	case "视频":
		return "video"
	case "语音":
		return "voice"
	default:
		return strings.TrimSpace(raw)
	}
}

// parseForwardAttachment parses one pre-rendered attachment line:
//
//	[附件1] 类型:图片 文件名:a.png 尺寸:1493x1000 大小:202.0KB URL:https://...
//	[附件1] 类型:文件 文件名:a.txt 大小:49B
func parseForwardAttachment(line string) (ForwardAttachment, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "[附件") {
		return ForwardAttachment{}, false
	}
	end := strings.IndexByte(line, ']')
	if end < 0 {
		return ForwardAttachment{}, false
	}
	a := ForwardAttachment{}
	if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line[:end], "[附件"))); err == nil {
		a.Index = n
	}
	rest := strings.TrimSpace(line[end+1:])
	keys := []string{"类型:", "文件名:", "尺寸:", "大小:", "URL:"}
	type kvpos struct {
		key string
		pos int
	}
	var found []kvpos
	for _, k := range keys {
		if p := strings.Index(rest, k); p >= 0 {
			found = append(found, kvpos{k, p})
		}
	}
	if len(found) == 0 {
		return ForwardAttachment{}, false
	}
	sort.Slice(found, func(i, j int) bool { return found[i].pos < found[j].pos })
	for i, kv := range found {
		from := kv.pos + len(kv.key)
		to := len(rest)
		if i+1 < len(found) {
			to = found[i+1].pos
		}
		val := strings.TrimSpace(rest[from:to])
		switch kv.key {
		case "类型:":
			a.Kind = forwardAttachmentKind(val)
		case "文件名:":
			a.Filename = val
		case "尺寸:":
			a.Dimensions = val
		case "大小:":
			a.Size = val
		case "URL:":
			a.URL = val
		}
	}
	return a, true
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
		case strings.HasPrefix(ln, "[附件"):
			if a, ok := parseForwardAttachment(ln); ok {
				if a.Index == 0 {
					a.Index = len(out[cur].Attachments) + 1
				}
				out[cur].Attachments = append(out[cur].Attachments, a)
			}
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
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	// Group cards use "[群聊的聊天记录]"; C2C cards use "[<A>和<B>的聊天记录]";
	// some clients send the "[聊天记录]" placeholder.
	wrapper := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.Contains(t, "[聊天记录]") || strings.HasPrefix(t, "[消息内容] [") && strings.HasSuffix(t, "聊天记录]") {
			wrapper = true
			break
		}
	}
	if !wrapper {
		return nil
	}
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
		case strings.HasPrefix(ln, "    [附件"):
			if a, ok := parseForwardAttachment(strings.TrimPrefix(ln, "    ")); ok {
				if a.Index == 0 {
					a.Index = len(out[cur].Attachments) + 1
				}
				out[cur].Attachments = append(out[cur].Attachments, a)
			}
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
		for _, a := range n.Attachments {
			// Signed URL query values rotate; they are not part of the identity.
			b.WriteByte('\x1d')
			b.WriteString(normalizeForwardField(a.Kind))
			b.WriteByte('\x1f')
			b.WriteString(normalizeForwardField(a.Filename))
			b.WriteByte('\x1f')
			b.WriteString(normalizeForwardField(a.Size))
			b.WriteByte('\x1f')
			b.WriteString(normalizeForwardField(a.Dimensions))
		}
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
