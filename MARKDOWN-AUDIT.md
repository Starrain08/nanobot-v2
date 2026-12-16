# Markdown 发送能力审计

> 审计问题：基座是否有发送 Markdown 消息的能力？
> 方法：**先追代码路径，再对照官方文档，最后用测试证明**——不看"有没有这个函数"，看"发出去的 body 平台收不收"。
> 结论：**有，但原实现有 3 处会在真实平台被拒绝/降级，已修复**；修复后群/单聊/频道三条路径均有测试覆盖。

---

## 一、结论

| 场景 | 修复前 | 修复后 |
|---|---|---|
| 群聊 · 纯 Markdown | ✅ 可用 | ✅ 可用（`msg_type=2` + `markdown.content`） |
| 群聊 · 文本 + Markdown | ❌ **必被平台拒绝**（`content` 与 `markdown` 同时出现） | ✅ 拆成两条：文本 + Markdown |
| 单聊 · 纯 Markdown | ✅ 可用 | ✅ 可用 |
| 频道 · Markdown | ❌ **带非法字段 `msg_type`**，且字段族不对 | ✅ 走频道自己的 payload（无 `msg_type`） |
| 频道 · 图片 | ❌ 走了群/单聊的富媒体上传路径（请求空路径 404） | ✅ 频道只接受公网 URL，非 URL 明确报错 |
| 频道 · 文本 + Markdown | （同上，被 msg_type 污染） | ✅ 允许共存（频道接口不禁止） |

---

## 二、代码路径追踪（修复前）

```
nb.MarkdownSegment("# 标题")
  └─ Segment{Type:"markdown", Data:{"content":"# 标题"}}
      └─ buildPost()  case "markdown":
             post.Markdown = &Markdown{Content: ...}     ← 只设置 markdown
             post.Content  = "…"                         ← ✗ 没有清空
      └─ msg_type 决策：
             case post.Markdown != nil: post.MsgType = 2
      └─ post()  POST /v2/groups/{g}/messages
             {"msg_type":2, "content":"…", "markdown":{…}}   ← ✗ 平台必拒
```

官方原文（发送群聊消息页）：

> `content` … 注意: **传了 markdown 后此字段必须为空**

频道路径的问题更结构性。官方频道发送接口（`POST /channels/{channel_id}/messages`）的通用参数是：

> `content` / `embed` / `ark` / `message_reference` / `image` / `msg_id` / `event_id` / `markdown`
> **content, embed, ark, image/file_image, markdown 至少需要有一个字段**

**没有 `msg_type`。** 而修复前的实现直接复用 `MessagePost`：

```go
post, _, _ := b.buildPost(ctx, SceneChannel, ch, msg)   // ← 带 msg_type / media
b.api.Do(ctx, "POST", "/channels/"+ch+"/messages", post, &out)
```

于是频道消息会带上 `msg_type`、图片会走 `/v2/groups/{g}/files`（频道场景 `filesPath()` 返回空串，请求打到一个空路径）。

---

## 三、修复

| # | 问题 | 修复 | 回归测试 |
|---|---|---|---|
| 1 | `content` 与 `markdown` 同时发送 | `send()` 中判断 `Content != "" && (Media != nil \|\| Markdown != nil)` → 先发文本、再发富内容 | `TestMarkdownWithTextSplitsIntoTwoMessages` |
| 2 | 频道消息带 `msg_type` | 新增 `ChannelPost` 类型 + `buildChannelPost()` + `Bot.SendChannel()`，彻底不复用 v2 结构 | `TestMarkdownChannelHasNoMsgType` |
| 3 | 频道图片走错上传路径 | 频道只接受公网 URL（平台转存）；`base64://`/本地文件直接返回 `ErrUnsupported` | `TestChannelImageRequiresURL` |
| 4 | 频道没有被动窗口 | 入站频道消息记录 5 分钟票据，发送时带 `msg_id` | 代码审查 |
| 5 | `force_verify_image_resource` 无入口 | 新增 `nb.MarkdownSegmentVerify()` | — |

顺带修正了测试里的一个错误预期：`TestEmbedSegment` 原来断言频道 embed 的 `msg_type==4`，而频道根本没有 `msg_type`——**旧测试固化了错误行为**，这才是它一直"通过"的原因。

---

## 四、修复后的实测输出

`go run ./cmd/nanobot -demo`：

```
[platform] markdown#1 -> {"msg_type":0,"content":"markdown 示例（这一条是文本）","msg_id":"MSG_4","msg_seq":3}
[platform] markdown#2 -> {"msg_type":2,"markdown":{"content":"## 标题\n\n- 列表项 1\n- 列表项 2"},"msg_id":"MSG_4","msg_seq":4}
```

两条都带同一个被动凭据 `MSG_4`，序号 3、4 递增——文本没有被吞掉，markdown 消息里也没有 `content`。

频道（测试断言）：

```json
{"markdown":{"content":"## 频道 md"},"msg_id":"..."}   // 无 msg_type，字段族正确
```

---

## 五、能力矩阵（修复后）

| 能力 | 群聊 | 单聊 | 频道 |
|---|---|---|---|
| 纯 Markdown | ✅ `msg_type=2` | ✅ `msg_type=2` | ✅ 顶层 `markdown` |
| 文本 + Markdown | ✅ 拆两条 | ✅ 拆两条 | ✅ 同一请求（频道不禁止） |
| Markdown + 键盘 | ✅ | ✅（单聊键盘能力以平台为准） | ❌ 频道无 keyboard 字段 |
| Markdown 内嵌图片（公网 URL） | ✅ 平台转存 | ✅ | ✅ |
| Markdown 内嵌 `qqbot-media://` | ✅ `ResolveMediaImage` | ✅ | ✅ |
| 接收 Markdown | ✅ | ❌ 官方文档：单聊"收"不支持 | ❌ |

---

## 六、能力补全（第二轮）

审计后按"补齐到闭环"又做了一轮：

| 补全项 | 实现 | 测试 |
|---|---|---|
| **素材管理 4 个接口** | `ResolveMediaImage`（prepare→PUT→complete，按 MD5 缓存）、`ListMediaImages`、`DeleteMediaImage` | `TestUploadMediaImage`、`TestMediaImageCacheSkipsReupload`、`TestMediaImageRejectsOversizeAndBadType`、`TestListAndDeleteMediaImages` |
| **Markdown 模板消息** | `nb.MarkdownTemplate(id, params...)` + `nb.MarkdownParamKV`，`markdown.custom_template_id` / `params` | `TestMarkdownTemplateSegment` |
| **原生语法与模板互斥** | `validateMarkdown`：两者都空、或都填，直接报错（对应平台 50057） | `TestMarkdownRejectsContentAndTemplate`、`TestMarkdownEmptyIsRejected` |
| **图片语法辅助** | `nb.MarkdownImage(alt, url, w, h)` → `![图表 #320px #160px](url)` | `TestMarkdownImageSnippet` |
| **素材端到端** | 本地图 → 上传 → `qqbot-media://` → 写进 markdown → 发送 | `TestMarkdownReferencesUploadedMaterial` |

实测（`-demo`）：

```
[platform] markdown#1 -> {"msg_type":0,"content":"markdown 示例（这一条是文本）","msg_seq":3}
[platform] markdown#2 -> {"msg_type":2,"markdown":{"content":"## 标题\n\n- 列表项 1\n- 列表项 2"},"msg_seq":4}
[platform] markdown+material -> {"msg_type":2,"markdown":{"content":"## 素材图\n\n![图表 #320px #160px](qqbot-media://image/v1/fake_token)"},"msg_seq":5}
```

### 仍然存在的边界（平台限制，非实现缺陷）

| 边界 | 说明 |
|---|---|
| 单聊不能**接收** Markdown | 官方消息类型表：单聊 Markdown "发 ✅ / 收 ❌" |
| 频道 Markdown 需内邀 | 文档：群/单聊已全量开放，频道场景目前需内邀开通 |
| Markdown 长度上限未前置校验 | 官方只给了错误码 `50042`（列表长度达最大值），没给具体数值；编一个数字反而会误伤，先透传平台错误 |
| 键盘组合校验 | `keyboard` 单独出现时按 `msg_type=0` 发送，是否符合平台预期需真机验证 |

---

## 七、测试

```bash
go test ./internal/ -run 'TestMarkdown|TestChannelImage' -v
```

| 测试 | 断言 |
|---|---|
| `TestMarkdownGroupOnly` | `msg_type=2`、`markdown.content` 正确、无 `content` |
| `TestMarkdownWithTextSplitsIntoTwoMessages` | 两条：先 `msg_type=0` 文本，后 `msg_type=2`；序号 1/2 |
| `TestMarkdownC2C` | 单聊同样 `msg_type=2` |
| `TestMarkdownChannelHasNoMsgType` | 频道 body 不含 `msg_type`，`markdown.content` 正确 |
| `TestChannelImageRequiresURL` | 非 URL 图片返回 `ErrUnsupported`，不发出非法请求 |

*审计日期：2026-11-12 · 全部 47 个测试通过*
