# 官方机器人能否获取 QQ 群号：文档核查 + 第三方方案统计

> 调研时间：2026-11-13。**未修改基座任何代码**。
> 结论先行：**拿不到**。官方 API 与事件里没有任何字段返回 QQ 群号，所有第三方官方机器人项目都用 `group_openid` 当群标识。

---

## 一、官方文档逐项核查

### 1. 群相关接口

| 接口 | 响应字段 | 含群号？ |
|---|---|---|
| `GET /v2/groups/{group_openid}/info`（获取群基本信息，**白名单 11253**） | `group_openid` `group_name` `group_finger_memo` `group_class_text` `group_tags` `group_member_num` | ❌ |
| `GET /v2/groups/{group_openid}/bot_state` | `member_openid` `joined_at` `allow_proactive_msg` `recv_msg_setting` `member_role` | ❌ |
| `GET /v2/groups/{group_openid}/join_request_list` | `join_request_id` `risk_tips` `union_openid` `member_openid` `username` `apply_at` `apply_source` | ❌ |
| `GET /v2/groups/{group_openid}/members` | `member_openid` `username` `member_role` `bot` `joined_at` `union_openid` | ❌ |
| `GET /v2/groups/{group_openid}/members/{member_openid}` | 同上 | ❌ |

路径参数本身就是 `group_openid`——**平台只认 openid，不认群号**。

### 2. 群相关事件

| 事件 | 事件体字段 | 含群号？ |
|---|---|---|
| `GROUP_ADD_ROBOT`（机器人入群） | `timestamp` `group_openid` `op_member_openid` | ❌ |
| `GROUP_DEL_ROBOT` | 同上 | ❌ |
| `GROUP_MEMBER_ADD` / `GROUP_MEMBER_REMOVE` | `timestamp` `group_openid` `member_openid` | ❌ |
| `GROUP_AT_MESSAGE_CREATE` / `GROUP_MESSAGE_CREATE` | `id` `author{openid…}` `content` `group_openid` `timestamp` | ❌ |
| `GROUP_JOIN_REQUEST` | `group_openid` `join_request_id` `member_openid` `union_openid`… | ❌ |

### 3. 变更记录

`changelog` 页面全文检索：**"群号" 0 次、"group_id" 0 次**。也就是说从 2024 到 2026 的更新里，
平台从未提供过群号字段。

### 4. 官方 SDK

`tencent-connect/botpy` 的群消息示例：

```python
async def on_group_at_message_create(self, message: GroupMessage):
    await message._api.post_group_message(
        group_openid=message.group_openid, ...
```

SDK 只透传 `group_openid`。

---

## 二、第三方官方机器人项目统计

| 项目 | 群标识来源 | 能否拿到群号 | 证据 |
|---|---|---|---|
| NoneBot `adapter-qq` | `GroupInfoReturn.group_openid` | ❌ | `models/qq.py` 只有 `group_openid: str` |
| AstrBot | `group.group_id` 就是 openid | ❌ | `qqofficial_group_info.py`：`group_openid=group.group_id` |
| LangBot | `group_id = event.group_openid`（回退 guild/channel） | ❌ | `event_converter.py` |
| Satori / Koishi QQ 适配器 | 会话 id = `group_openid` | ❌ | `adapters/qq/src/internal/group.ts` 签名全是 `group_openid` |
| 官方 botpy | `message.group_openid` | ❌ | 示例代码 |
| ZeroBot-Plugin | 真实 QQ 号（OneBot v11） | ✅ 但**不是官方通道** | 由协议端（NapCat/Lagrange 等）提供 |

**统计：走官方 API 的 5 个实现，全部只能拿到 `group_openid`，没有一个能拿到群号。**
能拿到群号的那一个（ZeroBot-Plugin）走的是 OneBot 协议端，不属于官方机器人体系。

---

## 三、可行的解决办法（按可行性排序）

| 方案 | 做法 | 可行性 | 代价 |
|---|---|---|---|
| **A. 把 openid 当群 id** | 现状；插件内部一律用 openid | ✅ 已在用 | 与旧 QQ 号数据不互通 |
| **B. 人工绑定群号** | 群管在群里发 `/绑定群号 123456789`，机器人记录 `openid → 群号` | ✅ 立即可用 | 每个群一次人工操作 |
| **C. 申请群信息接口白名单** | `11253` 权限 | ⚠️ 只多出群名/人数/标签/分类 | **仍然没有群号**，不解决问题 |
| **D. 申请 union_openid** | 邮件绑定 QQ 互联 APPID | ⚠️ 用户维度统一标识 | 与群号无关，不解决 |
| **E. 换协议端**（NapCat / Lagrange / LLOneBot） | 走 OneBot v11 | ✅ 能拿到真实 QQ 号 | 放弃官方通道，有合规/封号风险 |
| **F. 旧数据迁移** | 用 B 得到的映射，把旧库表名 `group<QQ>` 改成 `group<openid哈希>`、主键改写 | ✅ | 依赖 B 的映射齐全 |

### 对 cybercat 旧数据的具体影响

上一轮实测确认：旧库 173 张表 `group<QQ号>`、主键是 QQ 号，基座 id 是 `crc64(openid)`，
**格式兼容但不可寻址**。

要恢复老用户的猫，唯一路径是 **B → F**：

1. 群管在群里发 `/绑定群号 <QQ群号>`，建立 `group_openid ↔ QQ群号`；
2. 迁移脚本按映射把 `group<QQ>` 表改名为 `group<新id>`，并把 `User` 列从 QQ 号改成对应用户的哈希 id
   （用户维度也要 `openid ↔ QQ` 映射，可由 `/我的ID` + 用户自己报 QQ 号得到）。

---

## 四、建议

1. **短期**：接受 openid 作为群标识（方案 A），文档里写清楚"官方机器人拿不到群号"，避免用户误以为是 bug。
2. **需要群号时**：加一个 `/绑定群号` 命令（方案 B），只对群管开放，映射存本地；
   这个映射同时可用于旧数据迁移（方案 F）。
3. **不建议**为了群号去换协议端——那等于放弃官方通道，风险远大于收益。

---

## 五、复验方式

```bash
# 官方接口字段
curl "https://bot.q.qq.com/wiki/develop/api-v2/autogen/api/v2_groups_group_openid_info.get.html"

# 第三方实现
#   nonebot/adapter-qq  nonebot/adapters/qq/models/qq.py
#   AstrBotDevs/AstrBot astrbot/core/platform/sources/qqofficial/qqofficial_group_info.py
#   langbot-app/LangBot src/langbot/pkg/platform/adapters/qqofficial/event_converter.py
#   satorijs/satori     adapters/qq/src/internal/group.ts
```
