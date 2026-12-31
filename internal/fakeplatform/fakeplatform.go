// Package fakeplatform is an in-process stand-in for api.bot.qq.com.
//
// It exists so the bot can be exercised end to end (token, send, upload, group
// management) without real credentials. It is used by the tests and by the
// `nanobot -demo` run.
package fakeplatform

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// Request is one captured call.
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   json.RawMessage
}

// Platform is the fake server.
type Platform struct {
	Server *httptest.Server

	mu   sync.Mutex
	reqs []Request
	// Groups maps a group openid to its display name.
	Groups map[string]string
	// MemberListErr makes GET /members fail with this err_code (0 = normal).
	MemberListErr int

	// MediaQuota 模拟素材库张数上限（0 表示默认 100）。
	MediaQuota int
	// FailDeletes 让删除素材接口返回 40035008（模拟删不掉）。
	FailDeletes bool
	// mediaMu 保护 mediaItems。
	mediaMu    sync.Mutex
	mediaItems []map[string]interface{}

	// Sent receives every successful message send (channel buffered).
	Sent chan Request
	// Acked receives every PUT /interactions/{id} (互动事件响应).
	Acked chan Request
	// ReplyID is the id returned for sends.
	ReplyID string
	// Parts counts uploaded chunks per upload_id.
	Parts map[string][]int
	// BlockParts is how many chunks prepare advertises.
	BlockParts int
	// OneBasedParts makes upload_prepare return part indexes starting at 1,
	// matching the real platform observed in live tests (docs claim 0-based).
	OneBasedParts bool

	// DenyProactive 让 bot_state 返回 allow_proactive_msg=false
	// （模拟群主没给机器人主动消息权限）。
	DenyProactive bool

	// SendInterceptor may short-circuit a message POST. attempts is 1-based.
	// Returning nil lets the normal success path run.
	SendInterceptor func(attempts int, r Request) *SendResult

	sendAttempts int
}

// SendResult lets an interceptor fake an error response.
type SendResult struct {
	Status int
	Body   interface{}
}

// New starts the fake platform.
func New() *Platform {
	p := &Platform{
		Groups:     map[string]string{"G_OPENID_TEST": "测试群"},
		Sent:       make(chan Request, 64),
		Acked:      make(chan Request, 16),
		ReplyID:    "MSG_ROBOT_1",
		Parts:      map[string][]int{},
		BlockParts: 3,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/app/getAppAccessToken", p.token)
	mux.HandleFunc("/presigned/", p.presigned)
	mux.HandleFunc("/interactions/", p.interaction)
	mux.HandleFunc("/v2/groups/", p.group)
	mux.HandleFunc("/v2/users/", p.user)
	mux.HandleFunc("/channels/", p.channel)
	mux.HandleFunc("/v2/media-images/prepare", p.mediaPrepare)
	mux.HandleFunc("/v2/media-images/complete", p.mediaComplete)
	mux.HandleFunc("/v2/media-images", p.mediaList)
	mux.HandleFunc("/v2/media-images/", p.mediaDelete)
	mux.HandleFunc("/presigned-media/", p.presigned)
	p.Server = httptest.NewServer(mux)
	return p
}

// Close stops the server.
func (p *Platform) Close() { p.Server.Close() }

// URL is the base URL to configure the bot with.
func (p *Platform) URL() string { return p.Server.URL }

// Requests returns a copy of everything captured so far.
func (p *Platform) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Request, len(p.reqs))
	copy(out, p.reqs)
	return out
}

// Paths returns the captured request paths (for assertions).
func (p *Platform) Paths() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.reqs))
	for _, r := range p.reqs {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

// Count returns how many captured requests match the predicate.
func (p *Platform) Count(f func(Request) bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.reqs {
		if f(r) {
			n++
		}
	}
	return n
}

// WaitSend blocks until one message send arrives.
func (p *Platform) WaitSend() (Request, bool) {
	select {
	case r := <-p.Sent:
		return r, true
	default:
		return Request{}, false
	}
}

func (p *Platform) record(r *http.Request) []byte {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	rec := Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body}
	p.mu.Lock()
	p.reqs = append(p.reqs, rec)
	p.mu.Unlock()
	return body
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Platform) token(w http.ResponseWriter, r *http.Request) {
	_ = p.record(r)
	writeJSON(w, map[string]interface{}{"access_token": "FAKE_TOKEN", "expires_in": "7200"})
}

// interaction 处理互动事件响应 PUT /interactions/{id}。
func (p *Platform) interaction(w http.ResponseWriter, r *http.Request) {
	body := p.record(r)
	rec := Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body}
	select {
	case p.Acked <- rec:
	default:
	}
	writeJSON(w, map[string]interface{}{})
}

// presigned accepts the chunk PUTs.
func (p *Platform) presigned(w http.ResponseWriter, r *http.Request) {
	_ = p.record(r)
	w.WriteHeader(http.StatusOK)
}

func (p *Platform) group(w http.ResponseWriter, r *http.Request) {
	body := p.record(r)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/upload_prepare"):
		var req struct {
			FileType int    `json:"file_type"`
			FileSize string `json:"file_size"`
			FileName string `json:"file_name"`
			MD5      string `json:"md5"`
			SHA1     string `json:"sha1"`
			MD5S     string `json:"md5_10m"`
		}
		_ = json.Unmarshal(body, &req)
		size, _ := strconv.Atoi(req.FileSize)
		n := p.BlockParts
		block := size / n
		if block*n < size {
			block++
		}
		parts := make([]map[string]interface{}, 0, n)
		for i := 0; i < n; i++ {
			idx := i
			if p.OneBasedParts {
				idx = i + 1
			}
			parts = append(parts, map[string]interface{}{
				"index":         idx,
				"presigned_url": fmt.Sprintf("http://%s/presigned/%d", r.Host, idx),
				"block_size":    strconv.Itoa(block),
			})
		}
		writeJSON(w, map[string]interface{}{
			"upload_id":     "upload_fake_1",
			"block_size":    strconv.Itoa(block),
			"parts":         parts,
			"upload_config": map[string]interface{}{"concurrency": 1, "retry_timeout": 300, "retry_delay": 1},
		})

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/upload_part_finish"):
		var req struct {
			UploadID  string `json:"upload_id"`
			PartIndex int    `json:"part_index"`
			BlockSize string `json:"block_size"`
			MD5       string `json:"md5"`
		}
		_ = json.Unmarshal(body, &req)
		p.mu.Lock()
		p.Parts[req.UploadID] = append(p.Parts[req.UploadID], req.PartIndex)
		p.mu.Unlock()
		writeJSON(w, map[string]interface{}{})

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/files"):
		var req struct {
			FileType int    `json:"file_type"`
			URL      string `json:"url"`
			FileName string `json:"file_name"`
			UploadID string `json:"upload_id"`
			FileData string `json:"file_data"`
		}
		_ = json.Unmarshal(body, &req)
		switch {
		case req.UploadID != "":
			p.mu.Lock()
			n := len(p.Parts[req.UploadID])
			p.mu.Unlock()
			if n < p.BlockParts {
				writeJSON(w, map[string]interface{}{"err_code": 40093001, "message": "missing parts"})
				return
			}
			writeJSON(w, map[string]interface{}{
				"file_uuid": "uuid_chunked", "file_info": "FILE_INFO_CHUNKED", "ttl": 300,
			})
		case req.URL != "":
			writeJSON(w, map[string]interface{}{
				"file_uuid": "uuid_url", "file_info": "FILE_INFO_URL", "ttl": 300,
			})
		default:
			writeJSON(w, map[string]interface{}{
				"file_uuid": "uuid_direct", "file_info": "FILE_INFO_DIRECT", "ttl": 300,
			})
		}

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/messages"):
		rec := Request{Method: r.Method, Path: path, Body: body}
		p.mu.Lock()
		p.sendAttempts++
		n := p.sendAttempts
		hook := p.SendInterceptor
		p.mu.Unlock()
		if hook != nil {
			if res := hook(n, rec); res != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(res.Status)
				_ = json.NewEncoder(w).Encode(res.Body)
				return
			}
		}
		writeJSON(w, map[string]interface{}{"id": p.ReplyID, "timestamp": "2026-11-12T18:00:00+08:00",
			"ext_info": map[string]interface{}{"ref_idx": "REFIDX_OUT"}})
		select {
		case p.Sent <- rec:
		default:
		}

	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusOK)

	case strings.HasSuffix(path, "/announces"):
		cur := r.URL.Query().Get("cursor")
		if cur == "" {
			writeJSON(w, map[string]interface{}{
				"announces": []map[string]interface{}{
					{"content": "入群须知测试", "publish_time": "2026-12-03T16:20:34+08:00", "pinned": false,
						"publisher_openid": "PUB1", "publisher_name": "管理员", "read_count": 0, "images": []string{}, "type": "instruction"},
					{"content": "公告测试", "publish_time": "2026-12-03T16:31:08+08:00", "pinned": true,
						"publisher_openid": "PUB1", "publisher_name": "管理员", "read_count": 2,
						"images": []string{"https://example.invalid/a.png"}, "type": "announcement"},
				},
				"next_cursor": "CUR2",
			})
			return
		}
		writeJSON(w, map[string]interface{}{
			"announces": []map[string]interface{}{
				{"content": "旧公告", "publish_time": "2026-12-01T10:00:00+08:00", "pinned": false,
					"publisher_openid": "PUB1", "publisher_name": "管理员", "read_count": 1, "images": []string{}, "type": "announcement"},
			},
			"next_cursor": "",
		})

	case strings.HasSuffix(path, "/info"):
		writeJSON(w, map[string]interface{}{
			"group_openid": "G_OPENID_TEST", "group_name": "测试群",
			"group_member_num": 3, "group_tags": []string{}, "group_class_text": "",
			"union_group_openid": "UG_TEST", "owner_openid": "OWNER_TEST", "owner_union_openid": "UOWNER_TEST",
		})

	case strings.HasSuffix(path, "/bot_state"):
		writeJSON(w, map[string]interface{}{
			"member_openid": "BOT_OPENID", "allow_proactive_msg": !p.DenyProactive,
			"recv_msg_setting": "all", "member_role": "admin",
			"admin_permissions": []map[string]interface{}{
				{"permission": "remove_member", "group_authorized": true},
				{"permission": "recall_others_message", "group_authorized": true},
				{"permission": "at_all_members", "group_authorized": false},
			},
		})

	case strings.HasSuffix(path, "/members"):
		// MemberListErr simulates the whitelist rejection real bots get
		// (40012010 / 11253), so tests can exercise the local fallback.
		if p.MemberListErr != 0 {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"err_code": p.MemberListErr, "message": "应用无接口访问权限",
			})
			return
		}
		writeJSON(w, map[string]interface{}{
			"members": []map[string]interface{}{
				{"member_openid": "U1", "username": "甲", "member_role": "member"},
				{"member_openid": "U2", "username": "乙", "member_role": "owner"},
			},
			"next_cursor": "",
		})

	case strings.HasSuffix(path, "/restrict_chat_setting"):
		if r.Method == http.MethodGet {
			writeJSON(w, map[string]interface{}{"global_rule": map[string]string{"mode": "none"}, "members": []interface{}{}})
			return
		}
		w.WriteHeader(http.StatusOK)

	case strings.HasSuffix(path, "/join_request_list"):
		writeJSON(w, map[string]interface{}{
			"join_requests": []map[string]interface{}{
				{"join_request_id": "J1", "member_openid": "U9", "username": "丙", "apply_source": "self_apply"},
			},
			"next_cursor": "",
		})

	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (p *Platform) user(w http.ResponseWriter, r *http.Request) {
	body := p.record(r)
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
		// 好友信息接口（GET /v2/users/{openid}/info）
		oid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/users/"), "/info")
		// 只有"好友"（openid 含 FRIEND）才能查到，其余按官方错误码返回
		if !strings.Contains(oid, "FRIEND") {
			writeJSON(w, map[string]interface{}{
				"err_code": 40184001, "message": "无好友关系",
			})
			return
		}
		writeJSON(w, map[string]interface{}{
			"username": "好友" + oid, "avatar": "https://example.invalid/avatar.png",
			"allow_proactive_msg": true,
		})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stream_messages"):
		var req struct {
			Index    int    `json:"index"`
			State    int    `json:"input_state"`
			StreamID string `json:"stream_msg_id"`
			Content  string `json:"content_raw"`
		}
		_ = json.Unmarshal(body, &req)
		id := req.StreamID
		if id == "" {
			id = "stream_fake_1"
		}
		writeJSON(w, map[string]interface{}{"id": id, "timestamp": "2026-11-12T18:00:00+08:00"})

	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/files"):
		// C2C 富媒体直传占位响应（file_info 与群聊返回值区分，便于验证缓存按场景隔离）。
		writeJSON(w, map[string]interface{}{
			"file_uuid": "uuid_c2c_direct", "file_info": "FILE_INFO_DIRECT_C2C", "ttl": 300,
		})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
		rec := Request{Method: r.Method, Path: r.URL.Path, Body: body}
		p.mu.Lock()
		p.sendAttempts++
		n := p.sendAttempts
		hook := p.SendInterceptor
		p.mu.Unlock()
		if hook != nil {
			if res := hook(n, rec); res != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(res.Status)
				_ = json.NewEncoder(w).Encode(res.Body)
				return
			}
		}
		writeJSON(w, map[string]interface{}{"id": p.ReplyID, "timestamp": "2026-11-12T18:00:00+08:00",
			"ext_info": map[string]interface{}{"ref_idx": "REFIDX_OUT"}})
		select {
		case p.Sent <- rec:
		default:
		}

	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (p *Platform) channel(w http.ResponseWriter, r *http.Request) {
	body := p.record(r)
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages") {
		rec := Request{Method: r.Method, Path: r.URL.Path, Body: body}
		writeJSON(w, map[string]interface{}{"id": "CH_MSG_1"})
		select {
		case p.Sent <- rec:
		default:
		}
		return
	}
	w.WriteHeader(http.StatusOK)
}

// MediaImageURL is what mediaComplete hands back.
const MediaImageURL = "qqbot-media://image/v1/fake_token"

func (p *Platform) mediaPrepare(w http.ResponseWriter, r *http.Request) {
	body := p.record(r)
	var req struct {
		FileName    string `json:"file_name"`
		FileSize    int    `json:"file_size"`
		ContentType string `json:"content_type"`
		MD5         string `json:"md5"`
		SHA1        string `json:"sha1"`
	}
	_ = json.Unmarshal(body, &req)
	if req.MD5 == "" || req.SHA1 == "" || req.ContentType == "" {
		writeJSON(w, map[string]interface{}{"err_code": 40035001, "message": "bad prepare"})
		return
	}
	p.mediaMu.Lock()
	quota := p.MediaQuota
	if quota <= 0 {
		quota = 100
	}
	full := len(p.mediaItems) >= quota
	p.mediaMu.Unlock()
	if full {
		writeJSON(w, map[string]interface{}{"err_code": 40035007, "message": "图片数量超过上限"})
		return
	}
	writeJSON(w, map[string]interface{}{
		"upload_id":     "upload_img_1",
		"presigned_url": "http://" + r.Host + "/presigned-media/1",
		"expires_in":    3600,
	})
}

func (p *Platform) mediaComplete(w http.ResponseWriter, r *http.Request) {
	body := p.record(r)
	var req struct {
		UploadID string `json:"upload_id"`
		MD5      string `json:"md5"`
	}
	_ = json.Unmarshal(body, &req)
	if req.UploadID == "" || req.MD5 == "" {
		writeJSON(w, map[string]interface{}{"err_code": 40035003, "message": "bad complete"})
		return
	}
	p.mediaMu.Lock()
	id := fmt.Sprintf("img_%d", len(p.mediaItems)+1)
	p.mediaItems = append(p.mediaItems, map[string]interface{}{
		"image_id": id, "url": MediaImageURL, "file_name": "uploaded.png",
		"created_at": 1792051409, "expires_at": 1792051409 + len(p.mediaItems),
	})
	p.mediaMu.Unlock()
	writeJSON(w, map[string]interface{}{
		"image_id": id,
		"url":      MediaImageURL,
		"ttl":      7776000,
	})
}

func (p *Platform) mediaList(w http.ResponseWriter, r *http.Request) {
	_ = p.record(r)
	p.mediaMu.Lock()
	items := append([]map[string]interface{}(nil), p.mediaItems...)
	p.mediaMu.Unlock()
	writeJSON(w, map[string]interface{}{
		"images":      items,
		"next_cursor": "",
		"total":       len(items),
	})
}

func (p *Platform) mediaDelete(w http.ResponseWriter, r *http.Request) {
	_ = p.record(r)
	// /v2/media-images/{id}/delete
	if p.FailDeletes {
		writeJSON(w, map[string]interface{}{"err_code": 40035008, "message": "图片不存在"})
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v2/media-images/"), "/")
	id := parts[0]
	p.mediaMu.Lock()
	found := false
	for i, it := range p.mediaItems {
		if it["image_id"] == id {
			p.mediaItems = append(p.mediaItems[:i], p.mediaItems[i+1:]...)
			found = true
			break
		}
	}
	p.mediaMu.Unlock()
	if !found {
		writeJSON(w, map[string]interface{}{"err_code": 40035008, "message": "图片不存在"})
		return
	}
	writeJSON(w, map[string]interface{}{})
}

// Event builds a GROUP_AT_MESSAGE_CREATE payload with the sender as a normal
// member.
func Event(groupOpenID, memberOpenID, content, msgID string) []byte {
	return EventAs(groupOpenID, memberOpenID, "member", content, msgID)
}

// EventUnion builds a group at-message that also carries union_openid.
func EventUnion(groupOpenID, memberOpenID, unionOpenID, role, content, msgID string) []byte {
	ev := EventAs(groupOpenID, memberOpenID, role, content, msgID)
	if unionOpenID == "" {
		return ev
	}
	var m map[string]interface{}
	if err := json.Unmarshal(ev, &m); err != nil {
		return ev
	}
	if d, ok := m["d"].(map[string]interface{}); ok {
		if a, ok := d["author"].(map[string]interface{}); ok {
			a["union_openid"] = unionOpenID
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return ev
	}
	return out
}

// C2CEventUnion builds a private message that carries union_openid.
func C2CEventUnion(userOpenID, unionOpenID, content, msgID string) []byte {
	ev := C2CEvent(userOpenID, content, msgID)
	if unionOpenID == "" {
		return ev
	}
	var m map[string]interface{}
	if err := json.Unmarshal(ev, &m); err != nil {
		return ev
	}
	if d, ok := m["d"].(map[string]interface{}); ok {
		if a, ok := d["author"].(map[string]interface{}); ok {
			a["union_openid"] = unionOpenID
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return ev
	}
	return out
}

// EventAs builds a group at-message with an explicit sender role
// (member / admin / owner).
func EventAs(groupOpenID, memberOpenID, role, content, msgID string) []byte {
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_" + msgID,
		"op": 0,
		"s":  7,
		"t":  "GROUP_AT_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id":           msgID,
			"content":      content,
			"group_openid": groupOpenID,
			"timestamp":    "2026-11-12T18:00:00+08:00",
			"message_type": 0,
			"author": map[string]interface{}{
				"id": memberOpenID, "member_openid": memberOpenID,
				"username": "测试用户", "member_role": role,
			},
		},
	})
	return raw
}

// EventFull builds a GROUP_MESSAGE_CREATE payload: 开启「接收全量消息」后，
// 群里任何一条普通发言都会推送给机器人（没有 at 段）。
func EventFull(groupOpenID, memberOpenID, content, msgID string) []byte {
	return EventFullAs(groupOpenID, memberOpenID, "member", content, msgID)
}

// EventFullAs 同 EventFull，可指定群成员角色（admin / owner / member）。
func EventFullAs(groupOpenID, memberOpenID, role, content, msgID string) []byte {
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_" + msgID,
		"op": 0,
		"s":  9,
		"t":  "GROUP_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id":           msgID,
			"content":      content,
			"group_openid": groupOpenID,
			"timestamp":    "2026-11-12T18:00:00+08:00",
			"message_type": 0,
			"author": map[string]interface{}{
				"id": memberOpenID, "member_openid": memberOpenID,
				"username": "测试用户", "member_role": role,
			},
		},
	})
	return raw
}

// C2CEvent builds a C2C_MESSAGE_CREATE payload.
func C2CEvent(userOpenID, content, msgID string) []byte {
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_" + msgID,
		"op": 0,
		"s":  8,
		"t":  "C2C_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id":        msgID,
			"content":   content,
			"timestamp": "2026-11-12T18:00:00+08:00",
			"author": map[string]interface{}{
				"id": userOpenID, "user_openid": userOpenID, "username": "私聊用户",
			},
		},
	})
	return raw
}

// String renders a request for logging.
func (r Request) String() string {
	return fmt.Sprintf("%s %s body=%s", r.Method, r.Path, string(r.Body))
}
