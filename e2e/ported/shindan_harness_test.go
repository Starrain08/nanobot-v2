package ported_test

import (
	"encoding/json"
	"time"
)

// next 取 harness 收到的下一条消息（不带超时失败，交给调用方判断）。
func (h *harness) next() (reply, bool) {
	h.t.Helper()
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
