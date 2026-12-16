package nb_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

// TestMemberListCursorIsURLEncoded 守住分页 cursor 的 query 编码。
//
// 官方 cursor 是不透明字符串，可能带 '+' '/' '=' 等字符。以前直接拼进
// "?cursor=" + cursor：'+' 会被服务端解码成空格，翻页从第二页起就错位
// （表现为"成员列表只拿到前一页"或 400）。这里用 httptest 造一个带特殊字符的
// next_cursor，断言服务端 Query().Get("cursor") 能还原原值。
func TestMemberListCursorIsURLEncoded(t *testing.T) {
	const wantCursor = "a+b/c=="
	var seen []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/getAppAccessToken":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "tok", "expires_in": "7200",
			})
		case strings.HasSuffix(r.URL.Path, "/members"):
			cur := r.URL.Query().Get("cursor")
			seen = append(seen, cur)
			next := ""
			if cur == "" {
				next = wantCursor
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"members":     []interface{}{},
				"next_cursor": next,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	bot, err := nb.New(nb.Config{
		AppID: "9701", Secret: "s", BaseURL: srv.URL,
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer bot.Close()

	if _, err := bot.GroupMembers(context.Background(), "G_OPENID"); err != nil {
		t.Fatalf("GroupMembers: %v", err)
	}
	if len(seen) != 2 {
		t.Fatalf("requests = %d, want 2 (first page + cursor page): %v", len(seen), seen)
	}
	if seen[0] != "" || seen[1] != wantCursor {
		t.Fatalf("server decoded cursors = %q, want [\"\" %q]（未转义时 '+' 会变成空格）", seen, wantCursor)
	}
}
