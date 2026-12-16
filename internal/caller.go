package nb

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/tidwall/gjson"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// CallAPI implements zero.APICaller: it maps OneBot v11 actions onto the
// official OpenAPI.
func (b *Bot) CallAPI(ctx context.Context, req zero.APIRequest) (zero.APIResponse, error) {
	resp, err := b.dispatch(ctx, req.Action, req.Params)
	if err != nil {
		b.log.Warnf("[api] %s: %v", req.Action, err)
	}
	return resp, err
}

func okData(data interface{}) zero.APIResponse {
	raw, _ := json.Marshal(map[string]interface{}{"status": "ok", "retcode": 0, "data": data})
	res := gjson.ParseBytes(raw)
	return zero.APIResponse{Status: "ok", Data: res.Get("data")}
}

func failResp(code int, wording string) zero.APIResponse {
	raw, _ := json.Marshal(map[string]interface{}{"status": "failed", "retcode": code, "message": wording, "wording": wording})
	res := gjson.ParseBytes(raw)
	return zero.APIResponse{
		Status:  "failed",
		Data:    res.Get("data"),
		Message: wording,
		Wording: wording,
		RetCode: int64(code),
	}
}

func (b *Bot) dispatch(ctx context.Context, action string, p zero.Params) (zero.APIResponse, error) {
	switch action {
	case "send_group_msg":
		gid := asInt64(p["group_id"])
		oid, ok := b.ids.OID(gid)
		if !ok {
			return failResp(1404, "unknown group_id"), fmt.Errorf("unknown group_id %d", gid)
		}
		mid, err := b.SendGroup(ctx, oid, asMessage(p["message"]))
		b.noteSend(err == nil)
		if err != nil {
			return failResp(1200, err.Error()), err
		}
		return okData(map[string]interface{}{"message_id": mid}), nil

	case "send_private_msg":
		uid := asInt64(p["user_id"])
		oid, ok := b.ids.OID(uid)
		if !ok {
			return failResp(1404, "unknown user_id"), fmt.Errorf("unknown user_id %d", uid)
		}
		mid, err := b.SendC2C(ctx, oid, asMessage(p["message"]))
		if err != nil {
			return failResp(1200, err.Error()), err
		}
		return okData(map[string]interface{}{"message_id": mid}), nil

	case "send_msg":
		if mt := asString(p["message_type"]); mt == "private" {
			uid := asInt64(p["user_id"])
			oid, ok := b.ids.OID(uid)
			if !ok {
				return failResp(1404, "unknown user_id"), fmt.Errorf("unknown user_id %d", uid)
			}
			mid, err := b.SendC2C(ctx, oid, asMessage(p["message"]))
			b.noteSend(err == nil)
			if err != nil {
				return failResp(1200, err.Error()), err
			}
			return okData(map[string]interface{}{"message_id": mid}), nil
		}
		gid := asInt64(p["group_id"])
		oid, ok := b.ids.OID(gid)
		if !ok {
			return failResp(1404, "unknown group_id"), fmt.Errorf("unknown group_id %d", gid)
		}
		mid, err := b.SendGroup(ctx, oid, asMessage(p["message"]))
		b.noteSend(err == nil)
		if err != nil {
			return failResp(1200, err.Error()), err
		}
		return okData(map[string]interface{}{"message_id": mid}), nil

	case "send_guild_channel_msg":
		ch := asString(p["channel_id"])
		if ch == "" {
			return failResp(1404, "missing channel_id"), fmt.Errorf("missing channel_id")
		}
		id, err := b.SendChannel(ctx, ch, asMessage(p["message"]))
		if err != nil {
			return failResp(1200, err.Error()), err
		}
		return okData(map[string]interface{}{"message_id": id}), nil

	case "delete_msg":
		mid := asInt64(p["message_id"])
		oid, ok := b.ids.OID(mid)
		if !ok {
			return failResp(1404, "unknown message_id"), fmt.Errorf("unknown message_id %d", mid)
		}
		rt, ok := b.routeOf(mid)
		if !ok && p["group_id"] != nil {
			// 路由表过期/被裁时，允许调用方显式给群，避免长消息流下无法撤回。
			if gid := asInt64(p["group_id"]); gid > 0 {
				if goid, ok2 := b.ids.OID(gid); ok2 {
					rt = route{Scene: SceneGroup, Target: goid}
					ok = true
				}
			}
		}
		if !ok {
			return failResp(1404, "message route expired"), fmt.Errorf("message route expired")
		}
		path := ""
		switch rt.Scene {
		case SceneGroup:
			path = "/v2/groups/" + rt.Target + "/messages/" + oid
		case SceneC2C:
			path = "/v2/users/" + rt.Target + "/messages/" + oid
		default:
			return failResp(1404, "unsupported scene"), fmt.Errorf("unsupported scene %s", rt.Scene)
		}
		// 撤回没有对应的事件推送（官方只提供撤回接口），所以在这里用 WARN 记一笔，
		// 便于回答"这条消息是不是被撤回了"。
		target := rt.Target
		if rt.Scene == SceneGroup {
			target = fmt.Sprintf("%s(gid=%d)", target, b.ids.IID("group", target))
		}
		b.log.Warnf("[撤回] %s 消息 msg_id=%s target=%s", rt.Scene, oid, target)
		if err := b.api.Do(ctx, "DELETE", path, nil, nil); err != nil {
			return failResp(1200, recallErrText(err)), err
		}
		return okData(map[string]interface{}{}), nil

	case "set_group_admin", "set_group_card", "set_group_special_title",
		"set_group_whole_ban", "set_group_sign", "send_group_forward_msg",
		"send_private_forward_msg", "set_group_essence", "delete_group_essence",
		"send_like", "set_message_emoji_like":
		// 官方 QQ Bot API 没有这些 OneBot 能力（管理/名片/头衔/全员禁言/合并转发/
		// 点赞/表情表态）。统一返回"不支持"，插件会把错误回给用户，而不是卡住。
		return failResp(1403, "官方 API 不支持该操作"), fmt.Errorf("action %s is not supported by the official QQ Bot API", action)
	case "get_group_info":
		gid := asInt64(p["group_id"])
		oid, ok := b.ids.OID(gid)
		if !ok {
			return failResp(1404, "unknown group_id"), fmt.Errorf("unknown group_id %d", gid)
		}
		var info GroupInfo
		if err := b.api.Do(ctx, "GET", "/v2/groups/"+oid+"/info", nil, &info); err != nil {
			return failResp(errCodeOf(err), err.Error()), err
		}
		return okData(map[string]interface{}{
			"group_id": gid, "group_name": info.GroupName,
			"member_count": info.GroupMemberNum, "max_member_count": info.GroupMemberNum,
			"union_group_openid": info.UnionGroupOpenID,
			"owner_openid":       info.OwnerOpenID,
			"owner_union_openid": info.OwnerUnionOpenID,
		}), nil

	case "get_group_announces":
		gid := asInt64(p["group_id"])
		oid, ok := b.ids.OID(gid)
		if !ok {
			return failResp(1404, "unknown group_id"), fmt.Errorf("unknown group_id %d", gid)
		}
		cursor := asString(p["cursor"])
		limit := int(asInt64(p["limit"]))
		list, err := b.GroupAnnounces(ctx, oid, cursor, limit)
		if err != nil {
			return failResp(errCodeOf(err), err.Error()), err
		}
		out := make([]map[string]interface{}, 0, len(list.Announces))
		for _, a := range list.Announces {
			out = append(out, map[string]interface{}{
				"content": a.Content, "publish_time": a.PublishTime, "pinned": a.Pinned,
				"publisher_openid": a.PublisherOpenID, "publisher_name": a.PublisherName,
				"read_count": a.ReadCount, "images": a.Images, "type": a.Type,
			})
		}
		return okData(map[string]interface{}{"announces": out, "next_cursor": list.NextCursor}), nil

	case "get_group_member_info":
		gid := asInt64(p["group_id"])
		uid := asInt64(p["user_id"])
		// 该接口需要白名单（无权限返回 40012010），但事件里本来就带着昵称和
		// 群内角色，所以先答缓存。花名册按 (gid, uid) 持久化，重启后仍在；
		// people 只是本进程的事件缓存，重启后是空的，不能作为唯一来源。
		if info, ok := b.CachedMember(gid, uid); ok && (info.Nickname != "" || info.Card != "") {
			return okData(map[string]interface{}{
				"user_id": uid, "nickname": info.Nickname, "role": info.Role,
				"card": info.Card, "sex": "unknown", "age": 0,
				"avatar": b.AvatarOf(uid),
			}), nil
		}
		if info, ok := b.PersonOf(uid); ok {
			return okData(map[string]interface{}{
				"user_id": uid, "nickname": info.Nickname, "role": info.Role,
				"card": info.Card, "sex": "unknown", "age": 0,
				"avatar": b.AvatarOf(uid),
			}), nil
		}
		oid, ok1 := b.ids.OID(gid)
		uoid, ok2 := b.ids.OID(uid)
		if !ok1 || !ok2 {
			return failResp(1404, "unknown id"), fmt.Errorf("unknown id")
		}
		var m GroupMember
		if err := b.api.Do(ctx, "GET", "/v2/groups/"+oid+"/members/"+uoid, nil, &m); err != nil {
			if isNoPermission(err) {
				// 没有白名单不是插件的错：返回空昵称，调用方自行回退。
				b.log.Debugf("[api] get_group_member_info: 无接口权限，返回空昵称")
				return okData(map[string]interface{}{
					"user_id": uid, "nickname": "", "role": "",
					"card": "", "sex": "unknown", "age": 0,
				}), nil
			}
			return failResp(errCodeOf(err), err.Error()), err
		}
		b.rememberPerson(gid, uid, m.Username, "", m.MemberRole, m.Avatar)
		return okData(map[string]interface{}{
			"user_id": uid, "nickname": m.Username, "role": m.MemberRole,
			"card": "", "sex": "unknown", "age": 0,
			"avatar": b.AvatarOf(uid),
		}), nil

	case "get_group_member_list":
		gid := asInt64(p["group_id"])
		oid, ok := b.ids.OID(gid)
		if !ok {
			return failResp(1404, "unknown group_id"), fmt.Errorf("unknown group_id %d", gid)
		}
		list, err := b.GroupMembers(ctx, oid)
		if err != nil {
			// 群成员列表需要白名单（11253/40012010）。没有权限时用"最近在本群
			// 说过话的人"顶上：qqwife 这类插件要的就是活跃成员列表。
			if isNoPermission(err) {
				cached := b.CachedGroupMembers(gid)
				out := make([]map[string]interface{}, 0, len(cached))
				for _, m := range cached {
					role := m.Role
					if role == "" {
						role = "member"
					}
					out = append(out, map[string]interface{}{
						"user_id": m.UID, "nickname": m.Nickname, "card": m.Card,
						"role": role, "last_sent_time": m.Seen.Unix(),
						"avatar": b.AvatarOf(m.UID),
					})
				}
				b.log.Debugf("[api] get_group_member_list: 无接口权限，返回 %d 个本地缓存成员", len(out))
				return okData(out), nil
			}
			return failResp(errCodeOf(err), err.Error()), err
		}
		out := make([]map[string]interface{}, 0, len(list))
		for _, m := range list {
			uid := b.ids.IID("member", m.MemberOpenID)
			out = append(out, map[string]interface{}{
				"user_id":  uid,
				"nickname": m.Username, "role": m.MemberRole, "card": "",
				"avatar": b.AvatarOf(uid),
			})
		}
		return okData(out), nil

	case "set_group_ban":
		gid := asInt64(p["group_id"])
		uid := asInt64(p["user_id"])
		dur := asInt64(p["duration"])
		oid, ok1 := b.ids.OID(gid)
		uoid, ok2 := b.ids.OID(uid)
		if !ok1 || !ok2 {
			return failResp(1404, "unknown id"), fmt.Errorf("unknown id")
		}
		if err := b.SetMute(ctx, oid, []MuteOp{{Op: "add", MemberOpenID: uoid, MuteExpireAt: expireAt(int(dur))}}); err != nil {
			return failResp(errCodeOf(err), err.Error()), err
		}
		return okData(map[string]interface{}{}), nil

	case "set_group_kick":
		gid := asInt64(p["group_id"])
		uid := asInt64(p["user_id"])
		oid, ok1 := b.ids.OID(gid)
		uoid, ok2 := b.ids.OID(uid)
		if !ok1 || !ok2 {
			return failResp(1404, "unknown id"), fmt.Errorf("unknown id")
		}
		if err := b.KickMember(ctx, oid, uoid); err != nil {
			return failResp(errCodeOf(err), err.Error()), err
		}
		return okData(map[string]interface{}{}), nil

	case "set_group_add_request":
		// The official approval needs member_openid, which OneBot's "flag" does
		// not carry. Plugins should call Bot.ApproveJoin directly.
		return failResp(1404, "use Bot.ApproveJoin instead"), fmt.Errorf("set_group_add_request needs member_openid")

	case "get_login_info":
		return okData(map[string]interface{}{"user_id": b.selfID, "nickname": b.Nick()}), nil

	case "get_status":
		return okData(map[string]interface{}{
			"online": true, "good": true, "app_enabled": true,
			"app_good": true, "plugins_good": true, "stat": map[string]int{},
		}), nil

	case "get_version_info":
		return okData(map[string]interface{}{
			"app_name": "nanobot-v2", "app_version": "0.1.0",
			"protocol_version": "v11", "app_full_name": "nanobot-v2/qq-official",
		}), nil

	case "can_send_image", "can_send_record":
		return okData(map[string]interface{}{"yes": true}), nil

	case "get_group_list":
		return okData(b.knownGroups()), nil

	case "mark_msg_as_read", "mark_group_msg_as_read", "mark_private_msg_as_read":
		return okData(map[string]interface{}{}), nil

	case "get_user_avatar", "get_avatar":
		uid := asInt64(p["user_id"])
		return okData(map[string]interface{}{
			"user_id": uid, "url": b.AvatarOf(uid), "avatar": b.AvatarOf(uid),
		}), nil

	case "get_stranger_info", "get_stranger_info_async":
		// 官方 API 没有「查陌生人资料」这个能力；事件里已经带了昵称，
		// 直接答缓存，避免插件（签到卡片等）拿到错误。
		uid := asInt64(p["user_id"])
		var nickname, card string
		if info, ok := b.PersonOf(uid); ok {
			nickname, card = info.Nickname, info.Card
		}
		return okData(map[string]interface{}{
			"user_id": uid, "nickname": nickname, "card": card,
			"sex": "unknown", "age": 0,
		}), nil
	}

	return failResp(1404, "unsupported action: "+action), fmt.Errorf("%w: action %s", ErrUnsupported, action)
}

// isNoPermission reports the whitelist errors of the group-info endpoints.
//
//	40012010 应用无接口访问权限
//	11253    应用无接口访问权限（部分接口用这个码）
//
// recallErrText 把撤回接口的错误码映射成可读原因（2026-11-27 起平台区分
// 40064009 已被其他成员撤回 / 40064010 已被本机器人撤回）。
func recallErrText(err error) string {
	if ee, ok := err.(*EmbeddedError); ok {
		switch ee.ErrCode {
		case 40064004:
			return "已超出消息撤回时限（发送超过 2 分钟）"
		case 40064009:
			return "消息已被其他成员撤回"
		case 40064010:
			return "消息已被本机器人撤回，无法重复操作"
		case 40062003:
			return "无操作权限（机器人需要是群管理员）"
		case 50065001:
			return "消息撤回失败，请稍后重试"
		}
	}
	return err.Error()
}

func isNoPermission(err error) bool {
	ee, ok := err.(*EmbeddedError)
	if !ok {
		return false
	}
	return ee.ErrCode == 40012010 || ee.ErrCode == 11253
}

func errCodeOf(err error) int {
	if ee, ok := err.(*EmbeddedError); ok {
		return ee.ErrCode
	}
	return 1200
}

func expireAt(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	return timeNowAdd(seconds)
}

// param coercion helpers -----------------------------------------------------

func asInt64(v interface{}) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		// A 64-bit id that went through JSON into interface{} is already
		// approximate; refuse it instead of silently sending to a different id.
		if x > 1<<53 || x < -(1<<53) || x != float64(int64(x)) {
			return 0
		}
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

func asString(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asMessage(v interface{}) message.Message {
	switch m := v.(type) {
	case message.Message:
		return m
	case *message.Message:
		if m == nil {
			return nil
		}
		return *m
	case []message.Segment:
		return message.Message(m)
	case message.Segment:
		return message.Message{m}
	case string:
		return message.Message{message.Text(m)}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	// Array form: [{"type":"text","data":{...}}]
	return message.ParseMessage(raw)
}
