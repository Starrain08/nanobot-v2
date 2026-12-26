# nanobot-v2

QQ 官方机器人（API v2）→ ZeroBot 内核的进程内适配基座。

它把官方的 WSS/Webhook 事件合成为 OneBot v11 事件喂给 ZeroBot，再把 ZeroBot 的
`send_group_msg` 等 action 翻译回 `api.bot.qq.com`。因此**按 ZeroBot API 写的插件
零源码改动即可运行**——`plugin/testmode` 就是同一份代码在 OneBot 和官方平台上都能跑的证明。

```
QQ 开放平台 (WSS / Webhook)
        │ payload {op,t,d,s}
        ▼
┌──────────────────────────────┐
│ internal/                    │
│  ws.go / webhook.go          │  双通道 + zero.Driver/APICaller
│  event.go   官方事件 → OneBot │  openid → int64、@/emoji/附件 → 消息段
│  send.go    发送管线          │  被动窗口 / msg_seq / 主动 / 降级
│  caller.go  APICaller        │  OneBot action → 官方接口
│  idmap.go   ID 双射           │  openid ↔ int64，持久化
│  client.go / auth           │  access_token + HTTP 客户端
└──────────────┬───────────────┘
               ▼
   github.com/wdvxdr1123/ZeroBot  (unchanged)
               ▼
        plugin/*  (ZeroBot API)
```

## 首次启动

`zbputils/control` 的 `init()` 会同步下载 6 个素材（2 张卡片图 + 4 个字体，约 40MB）。
上游 floatbox 的流程是：**先试 GitHub 原始地址，超时 1 分钟**才退到镜像，而且 6 个素材
串行——国内网络下首次启动经常要 6 分钟，期间只有一串 `i/o timeout` 警告。

基座在 `internal/bootstrap`（在 `control` 之前初始化）里改成：

1. 直接走镜像（`file.SkipOriginal = true`），省掉每个素材最多 60 秒的 GitHub 等待；
2. 6 个素材**并行**下载，总时间从"6 个串行之和"降到"最慢的那一个"；
3. 5 分钟拿不到就放弃，缺的素材交给 control 自己的流程兜底。

| 环境变量 | 作用 |
|---|---|
| `NB_MIRROR_ONLY=0` | 恢复上游"先试 GitHub"的行为（排查镜像问题时用） |
| `NB_PREFETCH=0` | 关闭并行预取，退回串行下载 |

素材齐了之后启动是秒级（实测 1 秒内进入事件循环）。

## 快速开始

**一条命令启动**

```bash
start.bat              # Windows：双击即可启动机器人
./start.sh             # Linux/macOS/Git Bash
```

| 命令 | 作用 |
|---|---|
| `start.bat`（双击 / 无参数） | **直接启动机器人**；首次会从模板生成 `bots.yaml` 并提示填写 |
| `start.bat -check` | 运行内置自检（字体素材 → 事件链路 → Webhook 验签），通过打印 `[check] PASS` |
| `start.bat <参数>` | 参数直通给二进制，例如 `-appid X -secret Y` |

`./start.sh` 行为完全一致（`./start.sh -check`）。

脚本会自动完成：检查 Go（缺 Go 时回退到已编译的 `bin/`）→ 同步插件优先级表 →
编译 → 缺依赖时自动 `go mod tidy` 安装 → 检查 `bots.yaml` 占位符。

双击运行时，窗口在进程结束后会停住，不会一闪而过。

**手动启动**

```bash
go run ./cmd/nanobot -check                     # 自检
go run ./cmd/nanobot -appid 1020xxxx -secret xx # 单机器人
go run ./cmd/nanobot -config bots.yaml          # 多机器人 / Webhook
```

## 已实现能力

| 能力 | 状态 | 说明 |
|---|---|---|
| access_token | ✅ | `/app/getAppAccessToken`，7200s，提前 60s 刷新 |
| WSS 网关 | ✅ | op10/2/1/6/7/9/11，断线指数退避，session resume |
| Webhook | ✅ | ed25519 验签（op13）、op12 ACK、端口白名单告警 |
| 群 @ 消息 | ✅ | `GROUP_AT_MESSAGE_CREATE`，自动补 at 段以驱动 `IsToMe` |
| 群全量消息 | ✅ | `GROUP_MESSAGE_CREATE`，需群主开启"接收全部消息" |
| 单聊消息 | ✅ | `C2C_MESSAGE_CREATE`，60 分钟 / 4 次窗口 |
| 频道消息 | ✅ | `AT_MESSAGE_CREATE` 等，交给 ZeroBot 自带的 guild 处理 |
| 被动回复窗口 | ✅ | 群 60 分钟、单聊 60 分钟/4 次，`msg_seq` 自动递增；群被动次数本地按官方上界 50 预留，实际 5/50 由平台判定（超限 40034128 → `ErrNoReplyWindow`） |
| 群消息私聊回复 | ✅ | 官方 2026-11-17：`Bot.SendC2CByGroupMsg(ctx, groupMsgID, msg)` / `nb.ReplyC2CFromGroup(ctx, msg)`，用群消息 `msg_id` 私聊回复发送者；与群内回复共用同一 `msg_id` 次数上限；非好友返回 `ErrNotFriend` |
| 主动消息 | ✅（需授权） | 授权来自 `bot_state.allow_proactive_msg`（白名单）；发送被拒（40034100/40034105）时自动撤销 |
| 全量消息开关 | ✅ | `GROUP_MSG_RECEIVE`/`GROUP_MSG_REJECT` 事件 + `GROUP_MESSAGE_CREATE` 到达，`nb.Bot.RecvAll(gid)` 查询 |
| 用户头像 | ✅ | 事件 `author.avatar` / `mentions[].avatar` 自动缓存；缺失时按 `thirdqq.qlogo.cn/qqapp/{appid}/{openid}/{size}` 拼接，`nb.Bot.AvatarOf(uid)`；OneBot 动作 `get_user_avatar` |
| 文本 / @ / 表情 | ✅ | `<@openid>`、`<qqbot-at-everyone />`、`<emoji:id>` |
| 图片/语音/视频/文件 | ✅ | 三条路径：URL 转存、≤5MB base64 直传、>5MB 四步分片上传；结果按 `(scene, file_type, file_name, bytes)` 分键 TTL 缓存（群/单聊 file_info 不互通，缓存上限 256 条自动淘汰最早过期项）。实测 upload_prepare 的 part index 可能是 1 起始（与文档 0 起始不一致），已按 index 排序并顺序消费数据分片；语音 SILK v3 若为普通 `#!SILK_V3` 头自动补腾讯 `0x02` 头（否则平台 40034002）；`message.File(file, name)` 的展示文件名会作为上传 `file_name` 保留 |
| 结构化附件/引用附件 | ✅ | 事件字段 `attachments` 为顶层附件列表；`quoted_attachments` 为被引用消息的附件列表（递归包含嵌套元素）；`nb.MessageAttachments(ctx)` / `nb.QuotedAttachments(ctx)` 返回 `[]nb.Attachment`（url/filename/content_type/size/voice_wav_url/asr_refer_text）。`quoted` 消息段 `data["attachments"]` 同步携带 JSON。被引用旧消息/群文件即使从未给机器人发过原事件，平台也会在 `msg_elements[].attachments[]` 重新下发 URL；`raw_message` 同时保留 `[CQ:file/image,...]` 摘要兼容旧插件 |
| 引用消息 / 合并转发（仅接收） | ✅ | 实测 `message_type=103` 引用、`message_type=102` 合并转发（群聊与 C2C 均同构；C2C 转录标题是 `[A和B的聊天记录]`）。事件新增 `orig_message_type`（0 文本/图片、102 合并转发、103 引用）、`is_forward`（仅 102 为 true）、`parallel_message`（原样透出 `parallel_message.msg_nodes`）；`forward_nodes` 为从 102 预渲染转录尽力解析出的顶层节点 `{index,content,sender,has_quote,attachments}`。转录中的 `[附件N] 类型:图片 文件名:… 尺寸:… 大小:… URL:…` / `类型:文件 文件名:… 大小:…` 会解析到 `attachments`（`kind`: image/file，filename/size/dimensions/url；图片转录带签名 URL，文件转录无 URL）；平台未提供每条转发的 openid/msg_idx，嵌套引用仍保留在原始 `content`/`raw_message`。`quoted` 段保留 `resolved/id/msg_id/author/time/attachments`，新增 `orig_type`（来自 `parallel_message` 的原消息类型，文本 0、图片 7）、`is_forward`、`forward_nodes`（JSON）；引用正文只取匹配 `ref_msg_idx` 的那个 `msg_elements` 元素；引用摘要 `quote_summary` 文本段上限 2000 runes（超出截断并在 `quoted` 标 `text_truncated=1`、`text_length`），`raw_message`/日志引用摘要上限 300 runes。群聊和 C2C 的引用目标回查顺序：`ref_msg_idx` 精确 → 附件指纹（文件名/尺寸/类型，适配图片 rkey 重签、ref_idx 不一致）→ 合并转发节点+附件签名（适配引用卡片使用 `TMP_` ref、群/私聊转录标题不同、图片 URL rkey 轮换）→ 作者+正文；C2C 与群聊的入站消息、C2C 的机器人出站消息都会写入本地 recentMsg（5 分钟/200 条，C2C 按用户隔离）。超期或从未收到原事件时 `resolved=0`，但正文/附件/`quote_summary` 仍可用；官方无合并转发发送接口。**仅 @ 接收模式**（`GROUP_BOT_RECV_SCOPE_CHANGE` → `recv_msg_setting=only_mention`）：只下发 `GROUP_AT_MESSAGE_CREATE`（@文本为 `message_type=0`），不带 @ 的纯 `message_type=102` 合并转发不会到达；但用户 **@机器人并引用合并转发卡片** 时，平台会以 `GROUP_AT_MESSAGE_CREATE + message_type=103` 下发完整关联转录到 `msg_elements[0].content`，基座照常解析为 `quoted.is_forward=1`、`quoted.forward_nodes`、`quote_summary`（原转发未到达时 `resolved=0`，内容仍可用）。**获取@机器人的最近10条消息**（`mention_and_context`）：@触发事件外层也是 `GROUP_AT_MESSAGE_CREATE/type=103`，`msg_elements` 携带最近上下文转录——纯文本为 `=== 消息 N === / [消息内容]`，最近卡片为 `[消息类型] 合并转发消息` 的转录，且无 `parallel_message`；基座输出为引用正文或 `forward_nodes`，这类上下文不是真实引用目标所以通常 `resolved=0`，纯文本上下文不会误标 `is_forward` |
| Markdown / 键盘 | ✅ | `nb.MarkdownSegment` / `nb.MarkdownSegmentVerify` / `nb.KeyboardSegment`；群/单聊走 `msg_type=2`，频道走独立字段（无 `msg_type`） |
| 素材库配额管理 | ✅ | 主动水位清理（85%→70%）+ 撞 `40035007` 强制清理（→60%）重试 + `/素材用量` 观测 |
| Markdown 内嵌图片 | ✅ | `nb.MarkdownImage("说明", url, 800, 600)` / `Bot.MarkdownImageFromBytes(...)`；公网 URL 由平台转存，本地图片上传换 `qqbot-media://` 引用后内嵌，**文字与图片同一条消息**；**不支持 base64 / data URI**。QQ 图片语法要求 alt 带 `#宽px #高px` 尺寸提示，缺尺寸时部分客户端只显示 alt 文本；`MarkdownImageFromBytes` 在宽高为 0 时自动按真实图片尺寸补齐，插件也可用 `nb.MarkdownImageSize(data, maxWidth)` |
| ARK 结构化卡片 | ✅（需申请） | `nb.ArkSegment`，msg_type=3，模板 23/24/37，需平台运营开通 |
| Embed 卡片 | ✅（仅频道） | `nb.EmbedSegment`，频道顶层 `embed` 字段（频道接口没有 `msg_type`） |
| 素材（`media-images`） | ✅ | 本地图 → `qqbot-media://` 引用 → Markdown 内链；按 MD5 缓存，10MB/100 张限制。`ResolveMediaImage` 会按真实字节自动纠正 `file_name` 扩展名（`nb.MaterialFileName`，PNG/JPEG/GIF/WebP），避免缓存/远程资源固定 `.png` 实为 JPEG 等导致上传被拒 |
| 流式消息 | ✅ | `nb.StreamSend` 一次性发完整内容；`nb.NewStream` + `Append`/`Finish` 做增量 |
| 撤回 | ✅ | 2 分钟内，按消息路由选择群/单聊端点 |
| 群禁言 | ✅ | 映射到 `restrict_chat_setting`，需机器人是管理员 |
| 入群审批 | ✅ | `ApprovalJoin` 直接调用；`set_group_add_request` 需 member_openid，见下 |
| 群成员列表/信息 | ⚠️ 白名单 | 平台标注 11253 + 内邀，未获资格时返回错误 |
| 踢人 / 黑名单 | ⚠️ 白名单 | 同上 |
| `bot_state` | ⚠️ 白名单 | 可查 `allow_proactive_msg` / `recv_msg_setting` |
| 发送戳一戳接口 / 合并转发 / 点赞 / 群文件 / 好友列表 | ❌ | 官方无对应发送接口，返回 `retcode 1404`；但群友戳机器人的事件可接收（`message_type=104 / nudge`，见下文聊天插件说明） |

> 未实现不是"忘了"，是平台没有：这些 action 一调用就返回
> `1404 unsupported action`，插件可以用 `zero.RequireCap` 提前规避。

## 内置插件

| 插件 | 来源 | 主要命令 |
|---|---|---|
| `guard` | 自研 | 前置能力检查（`guard.RequireFullMemberList` 群成员列表、`guard.RequireRecvAll` 全量消息、`guard.RequireProactive` 主动消息）；`能力检查` 查看状态 |
| `buckshot` | 上游移植 | 恶魔轮盘.创建游戏 / 加入游戏 / 开始游戏 / 对战信息 / 道具说明 / 结束游戏；禁言设置（管理员） |
| `manage` | 自研 | `/插件列表` `/服务列表` `/插件状态` `/我的ID` `/用法 服务` `/启用 插件` `/禁用 插件` `/还原 插件` |
| `feedback` | 自研 | `反馈 内容` `反馈补充 编号 内容` `我的反馈`；管理员（`super_openids`）：`反馈列表` `反馈详情` `反馈处理` `反馈修复` `反馈关闭` `反馈追问`（带按钮）、`设置反馈收集群 [查看|关闭]` |
| `manager` | 上游移植 | 禁言/解禁/自闭、踢出、私聊转发、定时提醒、欢迎语/告别辞、`开启入群退群提示` `关闭入群退群提示` |
| `chat` | 上游移植 | @机器人 打招呼、`戳一戳BOT`（其他群友戳机器人时回复）、`空调开` `空调关` `群温度` `设置温度25` |
| `aifalse` | 上游移植 | `自检`（本机 CPU/内存/磁盘/开机时长 + 基座收发统计，背景优先 pic.re，连不上时用随包素材兜底） `检查身体` `系统状态`（本机 CPU/内存/磁盘/开机时长 + 基座收发统计，背景用上游的 pic.re 随机图，按天缓存） |
| `cpstory` | 上游移植 | `组cp @甲 @乙` / `组cp 甲 乙`、`磕cp 名字1 名字2`（普通群需先 @机器人） |
| `breakrepeat` | 上游移植 | 打断复读 |
| `choose` | 上游移植 | `选择 A B C` |
| `chrev` | 上游移植 | 汉字翻转 |
| `qqwife` | 上游移植 | `娶群友` `群老婆列表` `好感度列表` `闹离婚` `允许/禁止自由恋爱` |
| `mcfish` | 上游移植 | `进行钓鱼` `钓鱼背包` `钓鱼商店` `装备xx竿` `合成`（默认单日上限 1000，超管可用 `设置钓鱼次数 N` 修改并持久化） |
| `xiaotu` | 上游移植 | `抽小土` `今日小土` `抽取今日小土`（同一人当天结果固定） |
| `robbery` | 上游移植 | `打劫 @某人`（成功率 40%，每日一次，失败罚 1000；普通群需先 @机器人） |
| `roulette` | 上游移植 | `创建轮盘赌` `加入轮盘赌` `开始轮盘赌` `开火` `终止轮盘赌` |
| `score` | 上游移植 | `/签到` `/查看等级排名` `/获得签到背景` |
| `vuln` | 自研 | 漏洞 CVE-xxx / 漏洞搜索 关键词 / 依赖漏洞 npm lodash 4.17.20（cve.now / NVD / CVETodo / OSV 聚合） |
| `wallet` | 上游移植 | `/查看钱包余额` `/钱包转账` `/查看钱包排名` |
| `httpcat` | 上游移植 | `http 404`（返回 http.cat 对应状态码猫图） |
| `runcode` | 上游移植（改接口） | `runcode python print(1)`、`runcode go help`（Judge0 CE 执行，支持 20+ 语言） |
| `tarot` | 上游移植 | `抽塔罗牌` `抽3张塔罗牌` `解塔罗牌 愚者` `塔罗牌阵 圣三角`（牌面图按需下载，缩到 600px 再发） |
| `wife` | 上游移植 | `抽老婆`（每人每天固定）、`猜老婆`（模糊图猜名字，3 次机会） |
| `base16384` | 上游移植 | 编码/解码 |
| `cybercat` | 上游移植 | 买猫、喂猫、猫猫状态、竞技场 |
| `testmode` | 测试模式 | `测试模式` |

**命令前缀**：`/签到` 和 `签到` 都能用。基座在事件层剥掉一个前导 `/`，
再把 `CommandPrefix` 置空，所以 `OnCommand`（`/插件列表`）和上游常用的
`OnPrefix` / `OnRegex` / `OnFullMatch`（`签到`）会被同一套规则命中。

## 插件管理

管理面刻意保持很小：`plugin/manage` 只做上游缺的那几条命令（启停、服务清单的
降级渲染、诊断入口），响应/沉默等仍沿用 `zbputils/control`（重复实现会撞命令名）。

### plugin/manage（本仓库）

| 命令 | 权限 | 说明 |
|---|---|---|
| `/插件列表` | 群管 | 本群插件 + ✅/⛔ 启停状态 |
| `/服务列表` | 所有人 | 服务清单卡片（与 ZeroBot 同款渲染，插件条目按英文名 A–Z 排序，见下） |
| `/插件状态 插件名` | 群管 | 简介 / 帮助 / 本群启用 / 是否被封禁 |
| `/我的ID` | 所有人 | 自己的 openid 与数字 id |
| `/用法 服务` | 所有人 | 单个服务的简介 + 帮助文本 |
| `/启用` `/禁用` `/还原` | 群管 | 按群启停 control 托管的插件 |
| `/管理菜单` | 群管 | 命令一览（markdown + 按钮） |

`服务列表` 是**覆盖**上游同名命令：`FirstPriority + SetBlock` 让上游的图片版不再执行。

![服务列表卡片](docs/service-card.png)

渲染分三档，逐级降级：

1. **插件 ≥ 10**：直接调用 `rendercard.RenderServerPic`，与 ZeroBot-Plugin 像素级一致。
2. **插件 < 10**：`rendercard` 的分页算法会把块大小算成 0（`(ceil(n/3)/4)*3`），
   导致空块 → `DrawImage(nil)` panic。这时改用自绘网格：同样的横幅、Torus/Glow 字体、
   绿/红状态，但不留空位。
3. **素材缺失**（`data/Font`、`data/Control` 未下载）：退化为本地字体的简化卡片，
   再不行退化为文本。任何一步失败都不会 panic。

## 字体与绘图

`internal/render` 把文本/列表渲染成 PNG，再走正常的图片管线（上传 → `msg_type=7`）。
解析顺序：

1. 环境变量 `NB_FONT`（指向 .ttf/.ttc）
2. `data/Font/*.ttf|*.ttc|*.otf`
3. 系统字体（Windows `simhei/msyh`；Linux `DejaVuSans/NotoSansCJK`；macOS `PingFang`）

**找不到字体时返回错误，绝不 panic**；`服务列表` 会退化成文本。

```bash
nanobot -fontcheck     # 打印字体与 control 素材的解析结果
```

> ⚠️ 注意：`zbputils/control` 自己的 `init()` 会拉取 `data/Control/kanban.png`、
> `zbpuwu.png` 和 4 个字体（约 17MB），这一步发生在 main 之前。失败会直接 panic，
> 所以机器人**必须联网运行**。
>
> 仓库版本已把这些素材随包发布，init 阶段本地命中、不联网；若你删掉了 `data/`，
> 它们会走镜像下载（`internal/fastdata` 保证不用先白等 GitHub 一分钟）。

### 首次启动为什么慢，以及怎么优化

对比上游 ZeroBot-Plugin 的启动流程：

| 阶段 | ZBP | 本仓 |
|---|---|---|
| 优先级 | `abineundo` 包 init 注入 | `plugin/prio` 从 main.go 导入顺序推导，同样在 init |
| 数据源 | `file.GetLazyData`，**默认 GitHub 优先**，超时 1 分钟才退镜像；`-mirror` 开关可切镜像 | 默认**直接走镜像**（`file.SkipOriginal = true`），`-github` 可切回 GitHub 优先 |
| 控制台素材 | `zbputils/control` 的 init **同步**下载 6 个文件（约 17MB），失败直接 panic | 这 6 个文件随包发布到 `data/`，init 阶段本地命中，**不联网** |
| 其余字体 | 各插件首次用到时各自下载，串行 | `-prefetch` 主动并行预热（3 并发、多镜像竞速），启动脚本会在启动前跑一次 |
| 镜像 | 单一镜像（gitea.seku.su） | 4 个镜像竞速：gh-proxy.com / ghproxy.net / gitea / jsDelivr，谁快用谁 |

结论：**首启的大头不是我们的代码，而是 `zbputils/control` 在 init 里同步下载 17MB 素材，并且默认先等 GitHub 一分钟**。
实测（11.9MB 字体）：`gh-proxy.com` 约 437KB/s、`ghproxy.net` 约 278KB/s、`gitea.seku.su` 常常 60 秒都下不完。

现在的首启路径：

```
start.bat
  ├─ go generate ./plugin/prio && go build
  ├─ nanobot -prefetch      # 首次：并行下载缺失字体（约 40s，带进度）
  └─ nanobot -config bots.yaml   # 此时全部本地命中，秒开
```

想换镜像顺序或排查网络，可以单测探针：

```bash
DIAG_MIRRORS=1 go test ./internal/prefetch -run TestDiagMirrors -v
```

### Markdown 图片不支持 base64

官方《Markdown 消息》对图片只给出两种引用方式：

1. **公网 URL**：`![说明 #800px #600px](https://example.com/a.png)`，平台会下载转存；
2. **`qqbot-media://`**：先走[素材管理](https://bot.q.qq.com/wiki/develop/api-v2/server-inter/message/material-management.html)
   上传（prepare → PUT → complete），再写进 markdown。

`data:image/png;base64,...` 这种内联写法**不在支持范围内**——平台没有可下载的东西可转存，
渲染端也不会解析 data URI。腾讯自己的 `openclaw-qqbot` 插件也是这么处理的：
「HTTP URL 以内嵌 markdown 发送，**Base64/本地文件走富媒体上传**」。

所以本地图片的正确路径是：

```go
// 一步到位：上传素材 + 拼出可内嵌的 markdown 图片片段
snippet, err := bot.MarkdownImageFromBytes(ctx, pngBytes, "cat.png", "猫", 320, 240)
// ![猫 #320px #240px](qqbot-media://image/v1/...)
```

> 说明：该结论来自官方文档 + 官方插件行为；我们无法在离线环境对线上机器人做 A/B 实测，
> 若哪天平台开始接受 data URI，这条文档需要更新。

### 全群成员能力检查

有些指令（`娶群友` 这种随机抽群友的）必须能枚举群成员。官方 API 下只有两条路：

| 途径 | 条件 | 基座如何利用 |
|---|---|---|
| `get_group_member_list` | 需要白名单（11253 / 40012010） | 直接给全量成员 |
| 接收全量消息 | 群主在机器人资料页勾选「接收所有消息」 | 把发言者记进成员池（SQLite: `data/roster.db`） |

成员池以前是 `data/roster.json`（每 30 秒全量重写），现在存进 SQLite：

```
roster(gid, iid, nickname, card, role, seen, PRIMARY KEY(gid, iid))
```

- 只在成员信息有变化时增量 upsert，不再整份序列化；
- 每个群保留最近活跃的 500 人（`maxRosterPerGroup`），按 `seen` 裁剪；
- 老版本升级：启动时若发现 `data/roster.json`，自动导入数据库并把原文件改名成
  `roster.json.imported` 留档（不删）。

`plugin/guard` 排在所有插件之前，命令由插件**自己声明**（guard 不预设列表）：

```go
// 在你的插件 init() 里
guard.RequireFullMemberList(`^娶群友\s*$`)
```


- **任一条可用 → 返回 false，事件继续传给它后面的插件**（不打扰、不拦截）；
- **两条都不可用 → 回复提示并阻断**，避免 qqwife 回一句让人摸不着头脑的"群里没有单身了"。

成员列表权限探测结果按群缓存 10 分钟，不会每条指令都打接口。

### 群戳一戳事件（message_type=104 / nudge）

官方 BOT 能接收群友戳机器人的事件，以普通群消息事件（`GROUP_AT_MESSAGE_CREATE` 或全量模式下的 `GROUP_MESSAGE_CREATE`）下发，带 `message_type: 104` 与 `nudge.from/nudge.to`（可为 `id/member_openid/user_openid`、`is_you`、`bot` 等）。基座处理规则：

- 只把**其他群友戳机器人**的事件转成 OneBot 风格的 `notice/notify/poke`（`notice_type=notify`、`sub_type=poke`、`target_id=self_id`），使 `zero.OnlyToMe` 成立；
- 目标判定：`to.is_you == true`；`GROUP_AT_MESSAGE_CREATE` 下若缺少 `is_you`，按该事件只会因机器人被选中而下发视为戳机器人；
- 忽略：自己戳自己（`from.id == to.id` / `from.is_you == true`）、戳其他群友（`to.is_you == false`）、`from.bot == true`、以及 C2C 戳一戳；被忽略的戳一戳不会落成空正文消息（避免 chat 的 @ 空正文反应误触发）；
- 戳一戳事件携带的 `id` 虽然可以作为 `msg_id` 被动回复（实测接口接受），但平台**会在客户端自动在回复前面加上戳人者的 @**（请求体本身不含 @）。基座为戳一戳建立带 `PreferProactive` 标记的被动票据，并在通知里携带内部 `message_id`；
- `chat` 插件恢复上游「戳一戳BOT」反应，使用与上游一致的令牌桶：5 分钟 8 块，优先一次消耗 3 块回复 `请不要戳{bot} >_<`，否则消耗 1 块回复 `喂(#\`O′) 戳{bot} 干嘛！`，耗尽则忽略；
- **回复走正常消息通道**：chat 只做令牌桶与主动权限预热/失败冷却，然后用标准 `ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(reply))` 发送，和其他插件一样经过 ZeroBot `send_group_msg` 正常通道（成功日志 `[api] 发送群消息(...)`、失败 `[api] send_group_msg` 警告、发送统计等统一由正常通道处理，插件不再直接调用基座直发方法）；
- 基座普通发送路径处理带 `PreferProactive` 标记的票据：**群允许主动消息时优先主动发送**（请求不携带 `msg_id`/`event_id`/`message_reference`，不带 @）；**群未允许主动消息或主动发送失败时自动用原戳一戳票据被动兜底**（请求体正文不含 @，QQ 客户端可能按平台行为自动加 @戳人者）；
- `Reply(ctx.Event.MessageID)` 会把请求精确绑定到原戳一戳票据：即使处理期间又来了普通消息覆盖了「会话最新票据」，也不会把戳一戳回复串到别的消息下面；主动发送成功不消耗被动配额（只归还本地预占序号）；
- chat 对主动权限做 5 分钟失败冷却：未允许/查询失败/主动被平台拒绝（40034100/40034105 由基座撤销缓存）后冷却期内直接被动兜底，不再反复等 `bot_state` 或撞主动接口；若平台下发 `allow_proactive_msg` 变更事件置为允许，则立即恢复主动优先。

### 主动消息能力门控

需要机器人主动发消息的功能（群管定时提醒、入群验证等）在群主未打开「允许主动发送」时无法工作。
`plugin/guard` 现在提供第三道前置门控，统一复用 `bot_state.allow_proactive_msg` 检查（缓存优先，查询失败按未授权处理）：

```go
// 在你的插件 init() 里声明依赖主动消息的命令（纯文本正则，已剥离 @ 前缀和前导 /）
guard.RequireProactive(`^开启入群验证$`, `^在.*提醒大家`)

// 事件驱动（入群/退群、定时器、按钮回调）的发送处由插件自行检查：
if !guard.ProactiveAllowed(ctx) {
    // 跳过或提示，不向平台发起必然失败的主动请求
}
```

- `RequireProactive` 登记的命令在进入目标 control 插件前由 guard 检查；当前群未允许主动消息（或 `bot_state` 查询失败）时，统一回复提示并阻断；
- `ProactiveAllowed(ctx)` 供事件驱动发送的插件复用，当前群允许主动消息时返回 `true`，否则返回 `false`；
- `能力检查` 会同时显示群成员列表、接收全量消息、主动消息、管理员权限四类状态；
- 当前已接入：`manager`（定时提醒创建、`开启入群退群提示` 命令登记为 `RequireProactive`；真实入群欢迎/退群提醒在 handler 内用 `ProactiveAllowed` 判断）、`joinverify`（开启/测试命令登记为 `RequireProactive`；入群/退群/超时/按钮刷新等事件路径在 `sendChallenge`、`sendText` 内用 `ProactiveAllowed` 检查）；
- `feedback` 的异步通知仍按其自身设计尝试主动发送并回退/排队，不登记为消息命令门控（提交反馈本身被动回执可用）。

```
能力检查
→ 群成员能力检查
  群成员列表接口：❌ 不可用
  接收全量消息：❓ 未确认（收到一条群消息或开关事件后才有结论）
```

### 群管入群/退群提示开关

群管（`manager`）支持按群开启/关闭入群欢迎与退群告别提示（群管理员/群主/超管可用；默认开启）：

| 指令 | 说明 |
|---|---|
| `开启入群退群提示` | 开启本群入群/退群提示；需要本群允许主动消息，未授权时由 guard 直接提示开启「允许主动发送」并拦截 |
| `关闭入群退群提示` | 关闭本群入群/退群提示；不依赖主动消息权限，关闭后仅屏蔽 manager 的欢迎语/告别辞，不影响入群验证等其他插件 |

> 仅支持以上两个规范指令；不提供顿号、斜杠、加“消息”等别名，以免指令混乱。

开关保存在 `data/manager/config.db` 的 `notice_setting` 表，按群持久化；旧数据没有记录时默认开启。

### 权限模型：群管 + 超管

官方平台用 `member_role`（owner / admin / member）表达群内身份，群管命令直接用它判定。

超管按 **openid** 配置即可，只需要一条：

```yaml
super_openids:
  - "0123456789ABCDEF0123456789ABCDEF"
```

openid 在群内发 `/我的ID` 就能看到。实测同一个 openid 在**所有群**和**私聊**里都指向同一个人，
所以一个条目覆盖全部场景，不需要按群登记。

> 注意：`/封禁`、`/解封` 由群管使用，作用于**本群**；超管命令（`/全局沉默`、`/全局禁用` 等）
> 由 zbputils 提供，按 `SuperUsers` 判定。

### 上游 `zbputils/control` 提供（引入即生效）

| 命令 | 说明 |
|---|---|
| `/响应` / `/沉默` | 本群响应开关（群管或私聊本人，需 @机器人） |
| `/全局响应` / `/全局沉默` | 所有群与私聊的响应开关（仅超管，需 @机器人） |
| `/启用` / `/禁用` / `/还原` 插件名 | 本群启停与恢复默认 |
| `/此处启用所有插件` / `/此处禁用所有插件` | 批量 |
| `/全局启用` / `/全局禁用` 插件名 | gid=0 |
| `/禁止` / `/允许`、`/全局禁止` / `/全局允许`、`/封禁` / `/解封` | 用户黑白名单 |
| `/改变默认启用状态` 插件名 | 翻转默认值 |
| `/用法` 插件名 | 单个插件的帮助（ZeroBot 同款标题卡） |

**所有指令都带 `/` 前缀**，与 ZeroBot-Plugin 一致。`ping`、`选择…`、`翻转…` 这类
`OnFullMatch` / `OnPrefix` / `OnRegex` 匹配器不受影响，仍然是裸文本。

### 身份模型（openid 不是全局 QQ 号）

官方平台没有 QQ 号，只有 openid，而 openid 是**按场景**发放的：

| 字段 | 作用域 | 说明 |
|---|---|---|
| `member_openid` | 群 | 群成员标识，不同群的取值不同 |
| `user_openid` | 单聊 | C2C 会话里的用户标识 |
| `union_openid` | 跨应用 | **需要申请**（邮件绑定 QQ 互联 APPID），默认可能为空 |

因此：

- **实测（2026-11-13）**：同一个 bot 下，同一个人的 openid 在**两个不同群**和**私聊**里
  完全一致（`0123456789ABCDEF0123456789ABCDEF`），即 openid 是 **(bot × 人)** 作用域；
- 基座的数字 ID 是 `crc64(kind + openid)`，`kind` 区分 member/user/guild_user，
  所以群聊 id 与私聊 id 目前不同——**这是基座内部的选择，不是平台限制**；
- 跨 AppID（不同机器人）的 openid 不同，需要 `union_openid` 打通。

> 私聊说明：托管插件的开关由上游 `newctrl` 用 `Handler(ctx.Event.GroupID, …)` 判定，
> 而私聊的 GroupID 是 0——所以**私聊里的托管插件跟的是全局开关**，首次收到私聊时会提示
> 发送 `/全局响应`。裸插件（`testmode`、管理命令）不受此限制。

### 超管命令（plugin/manager）

移植自 ZeroBot-Plugin 的 `manager`，只保留能在官方平台落地的部分：

| 命令 | 说明 |
|---|---|
| `/群列表` | 已知群与其群号、openid |
| `/群聊转发 群号 内容` | 跨群转发（走 `send_group_msg`，群号会被还原成 openid） |
| `/私聊转发 openid 内容` | 主动私聊（`send_c2c_msg`） |
| `/封禁 @某人` | 全局封禁，按 openid 展开到群/单聊/频道三种 id |
| `/解封 @某人` | 解除封禁 |
| `/管理帮助` | 命令一览 |

**无法移植**（平台没有对应接口，已写进 `/管理帮助`）：
`升为管理`、`取消管理`、`退出群聊`。

关于封禁有两点和上游不同，都是基座差异导致的：

1. 上游按 **QQ 号** `ParseInt` 解析目标，官方平台不存在 QQ 号，永远匹配不上哈希后的 id。
   这里改为从 **@提及** 或 openid 解析，并覆盖上游同名命令（`FirstPriority + SetBlock`）。
2. 同一个人在不同场景的 id **不同**（群 `member`、单聊 `user`、频道 `guild_user`）。
   封禁会经 `nb.ExpandScenes` 展开成三个 id 一起封，否则群里封了、私聊还能用。

### 加一个插件：写一行 import 就行

1. 把插件包放进 `plugin/<名字>/`；
2. 在 `cmd/nanobot/main.go` 对应优先级区加一行：

```go
_ "github.com/FloatTech/NanoBot/v2/plugin/<名字>"
```

3. 双击 `start.bat`（或 `./start.sh`）。

启动脚本会依次做三件事：

- `go generate ./plugin/prio` —— 按导入顺序重算优先级表；
- `go build` —— 编译；
- 如果编译报 `no required module provides package`（即插件用了 go.mod 里没有的依赖），
  自动执行 `go mod tidy` 下载安装后重编一次。

不需要手工 `go get`，也不用改别的地方。注释掉那一行 import 就等于停用该插件。

### 插件优先级：由 main.go 的导入顺序决定

和 ZeroBot-Plugin 一样，插件在 **`cmd/nanobot/main.go`** 里按区域导入，顺序即优先级：

```go
// ----------------------------高优先级区---------------------------- //
_ "github.com/FloatTech/NanoBot/v2/plugin/manage"
_ "github.com/FloatTech/NanoBot/v2/plugin/manager"

// ----------------------------中优先级区---------------------------- //
_ "github.com/FloatTech/NanoBot/v2/plugin/breakrepeat"
...

// ----------------------------低优先级区---------------------------- //
_ "github.com/FloatTech/NanoBot/v2/plugin/testmode"
```

`plugin/prio` 内嵌一份 main.go 副本并解析出 `服务 → (序号+1)*10` 的表，在插件注册前
调用 `control.LoadCustomPriority`。改顺序 = 改优先级；注释掉一行 = 停用该插件。

副本与源文件必须一致，`TestRefInSync` 会检查，更新只需：

```bash
go generate ./plugin/prio
```

### 默认行为：新群首次发言自动开启响应

`zbpctrl` 在新数据库下默认「沉默」，什么都不回。直接调用 `control.Response(0)`
（全局响应）看似能解决，但它的 `CanResponse` **先查全局再看单群**，一旦写入
`gid=0 响应`，单群 `沉默` 就永久失效且不报错。

所以基座改为**按会话授予**：每个群/私聊的第一条消息时自动 `Response(gid)`。
效果是机器人开箱即用，同时 `沉默 / 响应 / 全局沉默` 都保持正确语义。

「全局沉默」会把**已经自动开启过的会话一并关掉**（`plugins.SilenceAll`），
并在关闭期间不再自动开启新会话——否则只写 `gid=0` 压不住每群自己的记录。

### 边界

- **启停/封禁只作用于 `control.AutoRegister` 注册的插件**。自带 `testmode` 和 `plugin/manage`
  是裸 ZeroBot 插件，不受管理——管理面与数据面分离，避免「把自己禁用后无法恢复」。
- **全局响应会让单群沉默失效**（`CanResponse` 先查全局），要全关请用 `全局沉默`。
- **私聊的响应开关就是全局开关**（control 层收到的是 `GroupID=0`），所以私聊里的
  `/响应` `/沉默` 只对超管开放，普通用户会收到说明。
- **多机器人共享 ZeroBot 全局权限**：`SuperUsers` / `NickName` 是进程级单例，
  多个 bot 只能取并集——任一 bot 配置的超管对所有 bot 生效（启动时会打印提示）。

## 目录

```
cmd/nanobot/            入口（-demo / -config / 单 bot 参数）
internal/
  types.go              官方 API 数据模型
  client.go             HTTP 客户端 + token 管理
  idmap.go              openid ↔ int64 持久化双射
  event.go              官方事件 → OneBot 事件
  send.go               发送管线（窗口 / msg_seq / 段转换）
  caller.go             OneBot action → 官方接口
  ws.go / webhook.go    双通道
  ws.go                 zero.Driver（事件注入 + APICaller）
  bot.go                装配与群管 API
  fakeplatform/         假平台（测试与 demo 用）
plugin/                 插件
  testmode/             测试模式菜单（ping/echo/whoami，标准 ZeroBot API）
  choose/ chrev/        从 ZeroBot-Plugin 原样移植（0 行修改）
  base16384/ breakrepeat/
  plugins.go            聚合包（blank import + 打开 control 响应开关）
e2e/                    端到端测试（真实 ZeroBot 引擎 + 不改动的插件）
e2e/ported/             移植插件的行为测试
PORTED.md               移植报告：3 个生态集成坑与修法
```

## 作为插件开发者

直接写 ZeroBot 插件即可：

```go
engine := zero.New()
engine.OnPrefix("echo ", zero.OnlyToMe).SetBlock(true).
    Handle(func(ctx *zero.Ctx) {
        ctx.SendChain(message.Text(ctx.State["args"].(string)))
    })
```

需要的官方专属能力（群管、白名单接口）通过注入的 `*nb.Bot` 调用，例如：

```go
bot.ApproveJoin(ctx, groupOpenID, memberOpenID, true, "")
bot.SetMute(ctx, groupOpenID, []nb.MuteOp{{Op: "add", MemberOpenID: m, MuteExpireAt: t}})

// 用当前群消息的 msg_id 私聊回复发送者（与群内回复共享被动次数）
nb.ReplyC2CFromGroup(ctx, message.Message{message.Text("详细内容已私聊发送")})
// 或显式指定某条群消息的内部 message_id：
bot.SendC2CByGroupMsg(ctx, groupMsgID, message.Message{message.Text("...")})
```

## 边界与注意事项

1. **idmap 必须备份**。openid 不可逆，映射表丢失 = 所有群/用户 id 重排，插件数据库全部错位。
2. **被动窗口是硬约束**。群内回复与「群 msg_id 私聊回复」共用同一 `msg_id` 的被动次数
   （普通 5 次；官方特定开发者身份下 50 次但无接口可查，真机实测 bot_state 为 admin 时仍是 5 次）；
   超限返回 `ErrNoReplyWindow`，不会静默改发主动消息，请合并消息而不是连发。
3. **群主开关不可控**。主动推送取决于群主设置，`GROUP_MSG_REJECT/RECEIVE` 事件会实时更新
   能力表；未授权时请降级。
4. **白名单接口**。成员列表 / `bot_state` / 踢人 / 黑名单需向平台申请（错误码 11253）。
5. Webhook 只接受 80/443/8080/8443 端口，其余需反向代理；回调默认要求
   `X-Signature-Ed25519` 验签（本地自测可开 `webhook.skip_verify`）。
6. `文本 + 图片` 会拆成两条消息发送，消耗 2 个被动额度——富媒体消息不能携带文本。
7. 已知缺陷与遗留项见 [FIXES.md](FIXES.md)。

## 移植验证

4 个真实 ZeroBot 插件（`choose` / `chrev` / `base16384` / `breakrepeat`）**整份拷入、0 行修改**即可运行，
覆盖了 `OnPrefix` / `OnRegex` / `On(message/group)` / `ctx.State` / 多插件优先级 / 状态型插件。
过程中踩到 3 个生态集成问题（版本组合、sqlite 驱动名、control 默认沉默），修法与证据见
[PORTED.md](PORTED.md)。

## 日志

格式：`HH:MM:SS LEVEL 消息 key=value`，不同等级用不同颜色，长时间挂机时一眼能看出状态。

| 等级 | 颜色 | 典型场景 |
|---|---|---|
| `DEBUG` | 灰 | 事件原文（需 `debug: true`） |
| `INFO` | 绿 | 启动、README、连接成功、收发概要 |
| `WARNING` | 黄 | 重连、降级、丢弃 |
| `ERROR` | 红 | 致命关闭码、接口失败 |
| `FATAL` | 洋红加粗 | 启动失败 |

- Windows 下自动开启控制台 VT 模式，`cmd` / PowerShell 都能显示颜色；
- `NO_COLOR=1` 关闭颜色（输出到文件时默认就不带转义符）；
- `CLICOLOR_FORCE=1` 强制带颜色（比如重定向到日志文件后仍保留颜色）；
- 基座与 ZeroBot/zbputils 共用同一套格式，不会出现两种风格的日志混排。

## 测试

```bash
go test ./...    # 340+ 个测试：单元 + 端到端 + 移植插件 + 缺陷回归（假平台，无需凭据）
```

端到端测试会启动一个真实的 ZeroBot 引擎、加载未改动的 testmode 插件，并断言平台收到的
HTTP body（`content` / `msg_id` / `msg_seq`）。

## 关于「必须 @机器人」的指令

官方 QQ Bot API 下，机器人只有在两种情况下能收到群消息：

1. 用户 **@了机器人**（`GROUP_AT_MESSAGE_CREATE`）；
2. 群主在机器人资料页勾选了 **接收所有消息**（`GROUP_MESSAGE_CREATE`）。

所以 `打劫 @某人`、`组cp @甲 @乙` 这类"正文里 @别人"的指令，在**没开全量消息**的群里
必须写成 `@机器人 打劫 @某人` / `@机器人 组cp @甲 @乙`。这两个指令在**明确关闭**全量消息的群里会被 `plugin/guard` 拦下并提示群主去开启
（状态未知时放行，避免误伤已开启的群；收到过全量消息事件即视为已开启）。基座会：

- 把 `@机器人` 产生的 at 段在解析目标时跳过（不会被当成目标）；
- `打劫` 插件改为用 `textutil.Plain(ctx)` 去掉所有 at 段后匹配 `^打劫`（不再直接锚定含 `[CQ:at,...]` 的 CQ 字符串），所以按钮填入的 `@机器人 打劫 123456` 和手打的 `@机器人 打劫 @某人` 都能正常触发；
- 打劫成功/保险赔付的通知改用 Markdown 的 `<qqbot-at-user id="openid" />` 真正 @ 人（文本消息的旧式 `message.At`/`<@openid>` 在官方群聊里只会原样显示成 `<@...>`）；
- 忘了 @ 时给出明确提示。

## Markdown 消息挂按钮（互动事件）

官方接口里按钮**不是写在 markdown 文本里的**，而是和 markdown 平级的一个
`keyboard` 字段，`msg_type` 仍然是 `2`：

```go
kb := nb.SimpleKeyboard([]string{"打卡", "排行榜"})          // 指令按钮（type=2）
seg := nb.KeyboardSegment(kb)
ctx.SendChain(nb.MarkdownSegment("# 今日签到\n欢迎来打卡"), seg)
```

按钮结构（官方文档「消息按钮」）：

| 字段 | 说明 |
| --- | --- |
| `render_data.label` / `visited_label` | 按钮文字 / 点击后文字，**都必填** |
| `render_data.style` | 0 灰色线框，1 蓝色线框 |
| `action.type` | 0 跳转，1 **回调**（后台收到 INTERACTION_CREATE），2 指令（自动插入 `@bot data`） |
| `action.data` | 跳转 URL / 回调数据 / 指令文本 |
| `action.permission.type` | 0 指定用户，1 仅管理者，2 所有人，3 身份组（仅频道） |
| `action.unsupport_tips` | 客户端不支持时的 toast，必填 |

限制：最多 5 行 × 5 列。

**可用性（2026-11-30 实测确认）**：群聊场景的自定义按钮、以及回调按钮的完整链路
（发按钮 → 收到 `INTERACTION_CREATE` → `PUT /interactions/{id}` 确认 → 点击不再转圈）
在本机器人上全部正常，不需要额外申请。官方「消息按钮」页仍标着"内邀开通"，
属文档滞后；原始说法见 [消息按钮](https://bot.q.qq.com/wiki/develop/api-v2/server-inter/message/trans/msg-btn.html)
与 [FAQ](https://bot.q.qq.com/wiki/bot_FAQ/)（后者才是最新：已开放到所有机器人）。

**回调按钮的完整链路**：

1. 用户点按钮 → 平台推送 `INTERACTION_CREATE`（intent `INTERACTION` = 1<<26），
   `d.id` 是 interaction_id，`d.data.resolved.button_data` 是按钮的 `action.data`；
2. 机器人**必须**调 `PUT /interactions/{interaction_id}`，body `{"code": 0}`，
   否则客户端一直 loading 到超时。code：0 成功 / 1 失败 / 2 频繁 / 3 重复 /
   4 无权限 / 5 仅管理员；
3. 只有 `type=11`（消息按钮）、`type=12`（快捷菜单）需要回应，其余（消息反馈、
   清空会话、授权）不需要；同一个 id 只能回应一次。

本框架已经做的部分：

```go
// 收到 INTERACTION_CREATE 会自动回应 code=0（避免客户端卡 loading）
b.RespondInteraction(ctx, id, nb.InteractionOK)   // 手动回应
b.InteractionID(gid)                              // 本群最近一次的 interaction_id
```

插件侧看到的是 `notice_type=interaction` 的 notice 事件，
`event.button_id` / `event.data`（= 按钮的 action.data）可用。

## 入群验证（手性碳验证题）

`plugin/joinverify` 是「入群后验证」：新人进群先做题，通过留下，超时/连错移出。

```
/开启入群验证      开启（默认关闭）
/关闭入群验证      关闭
/入群验证状态      查看启用、入群禁言、时限、次数、待验证人数
/入群验证禁言 开启|关闭  开启/关闭入群禁言（仅管理员；开启后新成员入群先禁言，验证通过自动解除）
/入群验证超时 秒数  设置验证时限（仅管理员；1~2592000 秒，默认 600，对新入群成员生效）
```

流程（对应 <<手性碳 CAPTCHA>> 那种形式）：

1. `GROUP_MEMBER_ADD` → 机器人发一张 `A1..E3` 网格 + **真实的 PubChem 分子 2D 结构图**，`*` 标出含手性碳的位置；
2. 4 行按钮：3 行格子（点选/取消）+「换一题 / 重置 / 提交」；
3. 按钮只允许被验证的那个人点：`permission.type=0` + `specify_user_ids` 填他的 openid，
   基座还有一层服务端校验（回调里的人不是被验证者就直接忽略），别人点不会有任何反应；
4. 通过 → “验证通过，用时 X 秒”；超时或 3 次机会用完 → `batch_remove_members` 移出群聊。

与截图效果的差异（平台限制，不是实现取舍）：

- **群消息没有编辑接口**，所以点格子不会像参考图那样把“当前已选择”刷在同一张卡片里；
  选中状态体现在按钮文案（`A1 ✓`）上，提交后才回结果；
- 图片走 **base64 直传**（`msg_type=7`），不依赖公网图床；
- 入群/按钮回调都没有 `msg_id`，消息一律用 **`event_id` 被动回复**（`nb.EventReplySegment`）；
- 踢人需要机器人是群管理员，且群主在机器人设置里开了「移除群成员」，否则只会发提示；
- 题面没发出去（图片/文字任一失败）时**作废本次验证**，60 秒后自动重发，连续失败 3 次才放弃，
  不会让用户面对一个"没有题"的验证，也不会计入答题次数。

分子数据：用 PubChem 的 `fastsubstructure` 检索（`[C@]` / `[C@@]`）拿到 10 万条候选 CID，
再按 500 条一批取 2D SDF，过滤出 **10,085 个含 2~9 个手性碳的真实分子**，
固化成 `plugin/joinverify/molecules.json.gz`（4.1 MB，运行时解压一次、**不联网**）。

手性碳用「sp3 碳且四个邻居子图签名（3 轮 WL 细化）互不相同」近似判定。
题面是**手绘风格**：米白纸底、带抖动的笔触、随包手写体（FOT-Yuruka）标元素与格子编号、
手绘星号标手性碳；键级按单/双/三键画平行线。

参考来源：NeoAuthBot（Telegram 上的手性碳验证机器人）、
[chiral-carbon-captcha](https://github.com/leafLeaf9/chiral-carbon-captcha)（Java 生成 API，用 PubChem 的 .mol 库 + 网格）。

## Intents 与入群/退群事件

官方把群成员相关事件放在 **`GROUP_MEMBER_EVENT`（1<<24）** 下：`GROUP_MEMBER_ADD`（入群）、
`GROUP_MEMBER_REMOVE`（退群）、`GROUP_JOIN_REQUEST`（入群申请）。默认 intents 现在包含它：

```go
IntentGuilds | IntentGuildMembers | IntentPublicGuildMsg |
IntentDirectMessage | IntentGroupMember | IntentGroupAndC2C |
IntentInteraction | IntentMessageAudit
```

两点保障：

- `bots.yaml` 里手写 `intents:` 但漏了这一位时，`New()` 会**自动补上**；
- 万一平台没给这个权限（网关 4013/4014），会**退掉这一位重连一次**并打 WARNING，
  至少保证消息收发不中断（代价是入群/退群事件收不到）。

启动日志会把 intents 解码打印出来，例如：

```
[启动] selfID=… transport=ws intents=2037643297 (guilds guild_members direct_message group_member group_c2c interaction message_audit)
```

少了 `group_member` 就说明入群/退群不会推送。

## 关于「群成员加入/退出事件」的核实结论（2026-11-30）

官方文档在这块**自相矛盾**，所以不能只按一页写代码：

| 出处 | 说法 |
| --- | --- |
| [群成员加入](https://bot.q.qq.com/wiki/develop/api-v2/autogen/event/group_member_add.html)（2026-11-16 更新） | 事件 `GROUP_MEMBER_ADD`，Intent = `GROUP_MEMBER_EVENT (1<<24)` |
| [事件订阅与通知](https://bot.q.qq.com/wiki/develop/api-v2/dev-prepare/interface-framework/event-emit.html)（2026-09-11 更新） | intents 枚举里**没有** `1<<24`；群相关事件只有 `GROUP_AND_C2C_EVENT (1<<25)`；且「传了无权限的 intents，websocket 会报错并直接关闭连接」 |
| [变更记录 20261116](https://bot.q.qq.com/wiki/develop/api-v2/changelog.html) | 提到「群成员增减」事件新增 `union_group_openid` —— 说明这类事件**确实存在** |
| [第三方整理文档](https://docs.mi65.cn/develop/api-v2/server-inter/group/manage/event.html)（2026-11-14） | 成员加减：intents `1<<24`，权限要求「暂无」；但 `GROUP_JOIN_REQUEST` 写的是 **`1<<25`**（官方那页写 1<<24） |

实测修正（2026-11-30 12:4x）：`/事件诊断` 里出现了 `GROUP_JOIN_REQUEST`、
`GROUP_MEMBER_ADD`、`GROUP_MESSAGE_CREATE` —— **平台确实在推群成员事件**，
之前"收不到"是旧构建的 intents 问题。

结论：

1. 文档对 intents 位的描述不可靠（两页互相冲突，连 `GROUP_JOIN_REQUEST` 的位都不一致）；
2. 但只要 intents 里带 `GROUP_MEMBER_EVENT(1<<24)`，事件就会正常下发
   （之前"收不到"是旧构建的 intents 缺这一位）；
3. 排查手段用 `/事件诊断`，未识别事件类型按 WARNING 打印，不再靠猜。

## 事件被动回复兜底（入群欢迎发不出去的原因）

入群/退群是 notice 事件，**没有 msg_id**；早期实现只会用 msg_id 票据，
于是欢迎语被当成主动消息，群主没授权就报：

```
nb: no passive reply window left and active push unavailable
```

现在 `deliver()` 在"没有票据"时会自动退回**最近一次事件 id**（同一群、5 分钟内有效）
做被动回复，所以 manager 的欢迎语/告别辞、入群验证的消息都能发出去，无需主动消息权限。

判定依据：官方把这类消息叫「被动消息（响应事件）」，事件里带 `id`，
回复时把它放进 `event_id` 字段即可。

## 入群/退群事件（2026-11-30 实测确认可用）

`/事件诊断` 实测能看到 `GROUP_MEMBER_ADD` / `GROUP_JOIN_REQUEST`，说明平台确实推送；
之前收不到是旧构建的 intents 缺 `GROUP_MEMBER_EVENT(1<<24)`。

欢迎语/告别辞发不出去曾是因为 "notice 没有 msg_id"，现在 `deliver()` 会自动用
**最近一次事件 id** 做被动回复（5 分钟有效期），所以不需要成员列表轮询兜底，
也不需要群主授权主动消息。

排查手段：`/事件诊断`（最近 20 条网关事件类型）+ 未识别事件按 WARNING 打印。

## 2026-11-30 修复：事件被动回复与入群验证

按官方文档核实后（[发送群聊消息](https://bot.q.qq.com/wiki/develop/api-v2/autogen/api/v2_groups_group_openid_messages.post.html)）修正：

| 项 | 之前 | 现在 |
| --- | --- | --- |
| 群被动回复有效期 | 5 分钟 | **60 分钟**（官方 20261117 变更） |
| 每消息回复次数 | 固定 5 | 普通 5；机器人是该群管理员/群主时 **50**（查 `bot_state.member_role`） |
| 事件被动回复白名单 | 所有事件都借 event_id | 只允许 `INTERACTION_CREATE` / `GROUP_ADD_ROBOT` / `GROUP_MSG_RECEIVE`（+ `FRIEND_ADD` / `C2C_MSG_RECEIVE`） |
| 事件回复的 `msg_seq` | 兜底路径漏传（默认 1，第二条必 40054005） | 统一 `nextEventSeq` 分配，撞 40054005 自动 +1 重试一次 |
| 网关关闭码 | 4011 当 fatal、4914 未处理 | 4011 清 session 重连；4914/4915 fatal |

**入群验证**因此改为**主动消息**：

- 入群/退群事件不能用 `event_id` 回复（实测 `40034027 请求参数event_id对应事件不能回复消息`），
  所以题面只能走主动消息，`/开启入群验证` 会先做两项前置检查：
  1. 本群是否允许机器人主动消息（`bot_state.allow_proactive_msg`），不允许则拒绝开启并提示；
  2. 机器人是否群管理员（否则提示"验证失败无法自动移出"）。
- session 内部状态（题目、已选、次数、定时器）全部加锁，修掉连点导致的
  `concurrent map read and map write` 崩溃。

## 群管插件（manager）功能可用性核对（2026-11-30）

按官方 v2 能力逐条核对，结论：

| 指令 | 结论 | 依赖 |
| --- | --- | --- |
| `/禁言 @某人 1分钟` | ✅ 可用 | `set_group_ban`；机器人需是管理员且群主允许禁言 |
| `/解除禁言 @某人` | ✅ 可用 | 同上 |
| `/我要自闭 1分钟` | ✅ 可用 | 同上 |
| `/踢出群聊 123` | ✅ 可用，**失败会明确报错** | `batch_remove_members`；需管理员 + 群主开「移除群成员」 |
| `/私聊转发 QQ 内容` | ✅ 可用 | 单聊接口；目标需与机器人是好友 |
| `/在…提醒大家…`（日/周/cron、取消、列表） | ⚠️ 需**主动消息**权限 | 定时到点主动推送；没有权限时创建阶段就会被拒绝并提示 |
| `/翻牌` | ⚠️ 需**群成员列表**权限 | 拉不到成员时按名单为空处理 |
| `/设置欢迎语`、`/测试欢迎语` | ✅ 设置/测试可用 | 测试走命令消息（有 msg_id）；**真实入群欢迎需要主动消息权限**，没有就静默跳过 |
| `/设置告别辞`、`/测试告别辞` | ✅ 同上 | 同上 |
| `/对信息回复: 撤回` | ❌ **已移除** | 官方只允许撤回机器人自己的消息，成员消息拿不到 message_id，做不了 |

改动：删掉撤回指令与帮助行；踢人改为按接口结果回复；定时提醒创建前、入群欢迎/退群提醒发送前都先查
`bot_state.allow_proactive_msg`，不满足就提示/跳过（不再等平台报 40034027）。

## 入群验证：单条 markdown 消息（图文混排 + 按钮）

之前题面要发两条（图片消息 + 文字按钮消息），群里刷屏。现在合并成**一条**：

```go
imgMD, _ := bot.MarkdownImageFromBytes(ctx, pngBytes, "joinverify.png", "题面", 660, 457)
content := "欢迎 <qqbot-at-user .../> 加入本群…\n\n" + imgMD + "\n\n提示：共有 2 个正确区域。"
ctx.SendGroupMessage(gid, []message.Segment{
    nb.MarkdownSegment(content),   // 文字 + ![题面](qqbot-media://...)
    nb.KeyboardSegment(kb),        // 15 个格子 + 换一题/重置/提交
})
```

- 图片走**素材管理**上传，拿 `qqbot-media://` 引用（本地 PNG 不能直接 base64 塞进 markdown）；
- 同一批次还会检查素材库配额（撞 100 张上限会自动清理旧素材）；
- 一条消息 = 一次主动消息配额，显著降低刷屏与频率占用。

## 制图插件（gif）

移植自 **ZeroBot-Plugin 的 `plugin/gif`**（早期独立仓库 [FloatTech/ZeroBot-Plugin-Gif]
已归档并合并进主仓库，这里用的是合并后的维护版，含社区修过的 panic/素材问题）。

- 命令 100+ 条：`搓 冲 摸 拍 丢 吃 敲 啃 蹭 爬 撕`、`灰度 上翻 下翻 左翻 右翻 反色 浮雕 打码 负片`
  、`旋转 变形 亲 结婚登记 阿尼亚喜欢 像只 我永远喜欢 像样的亲亲 国旗` 等；
- 目标可以写 `@某人`、纯数字 ID，或者**直接在消息里带一张图**；
- 素材包按需从 `gitea.seku.fu/fumiama/ImageMaterials`（实际域名 `gitea.seku.su`）下载，首次使用某条命令时会拉取对应模板；
- 渲染走 `gg/factory`，输出 PNG 后 `message.Image` 发送。

**移植时改的部分**（官方 API 与 OneBot 的差异）：

| 上游 | 我们 |
| --- | --- |
| 正则解析 `[CQ:at,qq=123456]` / `[CQ:image,file=<md5>]` | 规则只认命令词，目标从 `at` / `image` **消息段**里取 |
| 头像 `https://q4.qlogo.cn/g?b=qq&nk=<QQ号>&s=640` | `bot.AvatarOf(uid)` → `thirdqq.qlogo.cn/qqapp/{appid}/{openid}/{size}` |
| 用户发的图走 `gchat.qpic.cn` 转换 | 直接用图片段的 URL 下载 |
| 命令长度/QQ 号位数校验 | 内部 ID 是 openid 映射的 19 位数字 |

## 测定插件（shindan）与「刷新 cookie 时发生错误」的根因

### 根因

上游 `AnimeAPI/shindanmaker` 的工作方式是：GET 测定页 → **必须拿到 `Set-Cookie` 里的 `_session`**
→ 再从 `#shindanForm` 取 `_token`；拿不到就返回 `刷新 cookie 时发生错误`。

2026 年起 shindanmaker 站点前面加上了 **Cloudflare 人机验证**：

```
HTTP/1.1 403 Forbidden
Cf-Mitigated: challenge
<title>Just a moment...</title>
```

挑战页**不会下发 `_session`**，于是上游必然报那句话。这不是 cookie 逻辑写错，是站点要求浏览器 JS
（+ `cf_clearance`）才能通过。实测：直连 403；`cn.shindanmaker.com` 在国内被墙；
常见 CORS 代理（allorigins / codetabs / corsproxy）对本站分别返回 502/522/403。

### 本仓库的处理

`plugin/shindan` 重写了客户端：

1. **每个客户端自带 cookiejar**，不再用全局变量（并发安全）；
2. 明确识别挑战（`Cf-Mitigated: challenge` 或 `Just a moment` / `_cf_chl_opt`），
   返回 `ErrChallenge` 并提示**怎么解决**，而不是含糊的 "刷新 cookie 时发生错误"；
3. **支持注入浏览器 cookie**：
   - 环境变量 `NB_SHINDAN_COOKIE`
   - 或 `data/shindan/cookie.txt`（推荐：把浏览器里 `shindanmaker.com` 的 Cookie 整条粘进去，关键是 `cf_clearance`）
4. 结果按 `(id, 名字, 日期)` 缓存 6 小时，减少请求；
5. `_token` 解析兼容新旧页面结构（`input[name=_token]` 与 `#shindanForm/input`）。

### 命令

`异世界转生` `今天是什么少女` `卖萌` `今日老婆` `黄油角色`，以及 **`测定诊断`**
（直接告诉你当前是"正常 / 被挑战 / cookie 过期 / 站点结构变化"，不用真抽一次）。

### 现状

在没有配置 cookie 的国内网络环境下，站点的 Cloudflare 挑战无法用纯 HTTP 客户端通过——
这是站点的反爬策略，不是代码缺陷。想让它真正可用，只有两条路：

1. 配 `data/shindan/cookie.txt`（浏览器过一次验证后复制，cookie 有效期有限，过期需更新）；
2. 服务器上跑一个能过验证的代理（如 FlareSolverr），由它转发请求。

### shindanmaker 访问方案调研（2026-12-01）

实测各条路都可能不通，结论按成本从低到高：

| 方案 | 实测结果 | 结论 |
| --- | --- | --- |
| 直连 HTTP（UA/头全仿） | 403 `Cf-Mitigated: challenge` | ✗ 挑战页不下发 `_session` |
| TLS 指纹伪装（curl_cffi impersonate chrome131/safari/firefox） | 全部 403 + `Just a moment` | ✗ 站点要执行 JS，不只是 TLS 指纹 |
| `www/m/api/shindanmaker.jp` 等备用域名 | 301/000，无可用 | ✗ |
| `cn.shindanmaker.com` | 大陆被墙 | ✗ |
| CORS 代理（allorigins/codetabs/corsproxy） | 502/522/403 | ✗ |
| Google 翻译代理 `*.translate.goog` | 403 `Just a moment` | ✗（站点也拦代理 ASN） |
| 真实浏览器（ego/Chrome headless） | 卡在"正在进行安全验证"转圈，3 分钟不通过 | ✗ 本网络无法完成挑战 |
| FlareSolverr 自建 | 需能完成挑战的网络（同上一条） | △ 需海外/干净 IP 才有意义 |
| 第三方抓取 API（ScraperAPI/ScrapingBee/2Captcha） | 需注册 + 付费额度 | △ 可用但花钱 |

**因此插件留了三个可插拔开关**，任一具备即可打通，无需改代码：

```bash
# 1) 走代理（http/https/socks5 均可）
set NB_SHINDAN_PROXY=http://user:pass@host:port
# 2) 指向自建镜像 / FlareSolverr 网关
set NB_SHINDAN_BASE=https://your-mirror.example.com
# 3) 或者放一份浏览器 cookie（含 cf_clearance，与出口 IP 绑定，会过期）
data/shindan/cookie.txt
```

`/测定诊断` 会直接告诉你当前是「直连/走代理」+「正常/被挑战/cookie 过期/结构变化」。


### 实现方式：常驻浏览器会话（等价"拿一次 cookie 反复用"）

实测过"导出 cookie 走纯 HTTP"这条路：

```
GET  + cf_clearance cookie + 完整头   → 200，能拿到表单
POST + 同样的 cookie                 → 200，但返回的还是表单页（没有结果）
```

原因是表单里的 `_token` / `_form_elapsed` / `randname` 在 HTML 里都是空值，由页面 JS
在加载后填充——纯 HTTP 提交必然被服务端当成无效请求。所以**cookie 只能复用 GET，
不能复用 POST**。

改成复用**浏览器会话**，效果正是"拿一次、一段时间内反复用、过期重建"：

| | 首次 | 复用 |
| --- | --- | --- |
| 耗时 | 27–35 秒（启动 + 过挑战） | **5–6 秒** |
| 失效条件 | — | 空闲 10 分钟 / 任何一次出错 → 自动重建 |

实现要点（`plugin/shindan/browser.go`）：

- 进程内单例 `browserSession`，启动一次 Edge（headless）后常驻；
- 每次测定只做 `Page.navigate` + 填名字 + 真鼠标点提交 + 读 `#shindanResult`；
- 启动参数必须同时有：`--user-agent=<真实 Edge UA>` 和
  `--disable-features=UserAgentClientHint,Translate,OptimizationHints`
  （否则 UA 与 Sec-CH-UA 不一致，WAF 直接拦）；
- **不要**注入自制 `navigator.webdriver` 补丁，反而会被识别；
- 结果仍按 `(id, 名字, 日期)` 缓存 6 小时。

命令侧行为：没有会话时会先回一句「测定中…（首次需要过一下站点验证，约 30 秒）」。

### 让流程"无感知"：预热 + 保活 + 会话复用 + 缓存

目标是最接近原版的体验：用户发指令 → 几秒内收到结果。四层手段：

| 手段 | 作用 | 实测 |
| --- | --- | --- |
| **开盘预热** | 插件 init 后 20 秒在后台启动浏览器并过挑战 | 用户第一条命令不再等 30 秒 |
| **定期保活** | 每 5 分钟打开一次页面，cookie 保持新鲜，挑战在空闲时被吸收 | 用户几乎不会撞上挑战 |
| **会话复用** | 复用同一个标签页；测完把页面退回测定页，下一条走"不导航"快速路径 | 连续两条 **3.9s / 4.5s** |
| **结果缓存** | 同 `(id, 名字, 日期)` 直接返回 | 秒回 |

空闲 30 分钟自动关闭浏览器释放内存（`sessionIdle`），下次命令重建；
profile 持久化在 `data/shindan/profile`，重建时通常能跳过挑战。

实测时间线（`-tags live`）：

```
预热              3–24s（取决于 cookie 是否还有效）
预热后第 1 条命令   3.9s
预热后第 2 条命令   4.5s
关掉会话后重建      8–23s（后台保活会把这部分吃掉）
```

可用 `NB_SHINDAN_NOWARM=1` 关闭预热（测试/离线环境）。

### 2026-12-01 服务器上「CF 绕过失败」的排查结论

**症状**：本地能跑通，部署到服务器后日志稳定出现

```
WARNING [shindan] 浏览器取结果失败: 等待 Cloudflare 挑战超时（{"t":"请稍候…","u":"…Chrome/158.0.0.0 … Edg/158.0.0.0"}）
```

**Cloudflare 官方文档列出的挑战循环成因**（[Challenge solve issues](https://developers.cloudflare.com/cloudflare-challenges/troubleshooting/challenge-solve-issues/)）：

- `cf_clearance` 与 **IP + User-Agent** 绑定，UA 中途变化即失效；
- 官方明确「不支持会修改 User-Agent 值或 Canvas/WebGL 等 Web API 的扩展」；
- 提交挑战的 IP 与取得挑战的 IP 不一致 → 循环；
- Challenge Passage 默认只有 **30 分钟**，过期就要重新过。

对照我们的实现，命中两条：

1. **UA 写死** `Chrome/158.0.0.0 Edg/158.0.0.0`。开发机 Edge 正好是 158，服务器装的若是别的版本，
   浏览器真实 UA 与声明不一致 → 循环。
2. **`--disable-features=UserAgentClientHint`**：把 `Sec-CH-UA` 一族请求头整个关掉，
   UA 与客户端提示对不上（甚至缺失本身就是异常特征）→ 循环。

**修复**：

- UA 改为**运行时探测本机浏览器版本**生成（`msedge --version`），并在启动日志打印：
  `INFO [shindan] 浏览器 UA 按本机版本生成: …`；
- 去掉 `--disable-features=UserAgentClientHint`，只保留 `--disable-features=Translate`。

本地复测（同一份代码）：

```
UA = …Chrome/158.0.0.0 Safari/537.36 Edg/158.0.0.0   （探测所得）
第 1 次: 3.893s
第 2 次: 4.580s
```

服务器上跑起来后，日志里那行「浏览器 UA 按本机版本生成」会直接告诉我们服务器 Edge 的真实版本。

### 2026-12-01 服务器端「挑战过不去」的实测排查（UU 远程终端）

在服务器上逐项取证（PowerShell）：

| 检查项 | 结果 | 结论 |
| --- | --- | --- |
| Edge 版本 | `158.0.4370.45` | 与本机**完全一致**，UA 版本不一致的猜测被否定 |
| 系统时钟 | `06:57:12` vs HTTP `Date: 06:57:12 GMT` | 时钟正确，排除 200100（时钟错误） |
| headless Edge 能否启动 | `alive=True devtools=200` | 浏览器可用 |
| `challenges.cloudflare.com/turnstile/v0/api.js` | 200，86,968 字节 | 挑战脚本**可下载**，不是网络被墙 |
| 打开测定页 40s 后的标题 | `请稍候…`（未变） | 挑战**没有通过** |
| 出口 IP | `203.0.113.10` | 中国联通，非海外 |

同时本机（同版本 Edge、同参数）15–20 秒内即可通过，说明差异来自**环境指纹/信誉**而非代码：

- 服务器是 **Windows Server SKU**（浏览器日志：`Edge LLM: Not supported on non Desktop SKU`），
  经 RDP/UU 远控访问、无独立 GPU；
- CF 的 managed challenge 会综合判定（WebGL/Canvas 指纹、渲染器、IP 信誉），
  这类环境容易被判为高风险并**永不自动放行**（官方文档也写明「Turnstile 怀疑机器人时会反复挑战」）。

**因此**：`--disable-features=UserAgentClientHint` 的修正（已改）是本机必须的，但**不足以**让服务器通过。
要让服务器可用，只能改变出口或换方案：

1. **给浏览器配代理**：已支持 `NB_SHINDAN_PROXY`，现在浏览器也会加 `--proxy-server`（与 HTTP 同源，
   保证 `cf_clearance` 与出口 IP 一致）。推荐海外/住宅代理。
2. 在该机器上**有头浏览器手动过一次**（把 cookie 写进同一个 profile），但 cf_clearance 默认仅 30 分钟，
   之后仍需重过，维护成本高。
3. 用付费过盾服务 / 自建镜像，配 `NB_SHINDAN_BASE`。
4. 或退回「本地题库」版测定，不依赖外网。

### 2026-12-01（续）真正的原因：managed challenge 需要「真人行为信号」

服务器上用 PowerShell + CDP 做了对照矩阵（每次打开页面等 30–40 秒看标题）：

| 启动方式 | 结果 |
| --- | --- |
| `--headless=new` + 全套反检测参数 | ❌ `请稍候…`（挑战不通过） |
| 有头 + 仅 `--user-data-dir`/端口，无任何输入 | ❌ `请稍候…` |
| 有头 + `--user-agent` 等参数，无输入 | ❌ `请稍候…` |
| **有头 + OS 级光标移动（SetCursorPos 抖动）** | ✅ **`你的二次元少女化形象`** |

也就是说：CF 给这台机器下发的是 **managed challenge**，它需要「行为信号」——
光有正确的 UA/客户端提示不够，必须让页面看到真实的鼠标活动。

网友结论一致：

- [Headless 下 Turnstile 为什么失败](https://zerocaptcha.io/blog/cloudflare-turnstile-headless-browser)：
  Cloudflare 明说自动化测试套件会被识别；
- [DrissionPage #297](https://github.com/g1879/DrissionPage/issues/297)、
  [#329「动作链无法绕过 5s 盾」](https://github.com/g1879/DrissionPage/issues/329)：
  纯 CDP 动作经常不够，需要拟人化鼠标轨迹；
- [pydoll #424](https://github.com/autoscrape-labs/pydoll/issues/424)：
  `expect_and_bypass_cloudflare_captcha()` 对全页 managed challenge 无效；
- [patchright-difz](https://github.com/Difz25x/patchright-difz)、[ghost-cursor](https://github.com/Hanivan/nestjs-browser-action/blob/main/docs/features/ghost-cursor.md)：
  主流做法就是「有头 + 拟人鼠标」。

**因此插件改成**：

1. **默认有头启动**（`NB_SHINDAN_HEADLESS=1` 可强制 headless）；
2. 等挑战期间每 ~900ms 做一次 **OS 级光标抖动**（`user32!SetCursorPos`，Windows 专用，
   其他平台空操作），提供行为信号；
3. 保留 UA 跟随真实版本、`--proxy-server` 支持。

本地实测（有头 + 抖动）：连续两条 **4.3s / 3.6s**。

### 2026-12-01（三）无头方案找到了：缺的是 WebGL

在服务器上继续做对照（同样的 code path，只改参数）：

| 启动参数 | 结果 |
| --- | --- |
| `--headless=new`（默认，无 WebGL） | ❌ `请稍候…` |
| 有头、无输入 | ❌ `请稍候…` |
| 有头 + 光标抖动 | ✅ 通过 |
| **`--headless=new` + `--enable-unsafe-swiftshader --use-gl=angle --use-angle=swiftshader`** | ✅ **通过** |

原因：新版 headless Chromium **默认不提供 WebGL**，而 Cloudflare 的 managed challenge 会读
WebGL/Canvas 指纹，拿不到就一直循环。用 SwiftShader 补上软件 WebGL 即可，**不需要弹窗、也不需要动鼠标**。

最终实现：

- 默认 **headless + 软件 WebGL**（不弹窗、不影响桌面）；
- `NB_SHINDAN_HEADFUL=1` 可退回"有头 + 光标抖动"（保留作为兜底）；
- 光标抖动只在有头模式下执行。

本地实测：连续两条 **4.6s / 3.4s**。

### 2026-12-01（四）插件代码复查与优化

复查发现并修掉的问题：

| 问题 | 影响 | 处理 |
| --- | --- | --- |
| 存在两份启动函数（`launchBrowser` / `launchWithProfile`），参数不一致 | 旧那份还带 `--headless=new` 硬编码和 `--disable-features=UserAgentClientHint`（正是导致挑战循环的参数），谁被用到全看运气 | 合并为唯一来源 `browserArgs()`，删掉重复实现 |
| 重试无深度限制（`probeDevTools` 失败递归调用自己） | 端口异常时可能无限递归 | 改成 `attempt` 计数，最多重试 1 次 |
| `FetchViaBrowser` 忽略调用方 `ctx` | 命令超时/关停时仍会跑满 75 秒 | 等待循环里检查 `ctx.Err()`，立刻返回 |
| 浏览器失败一律变成 `ErrChallenge` | 没装浏览器/端口起不来 也被误报成"被挑战" | `fmt.Errorf("%w: %v", ErrChallenge, err)` 保留原因 |
| 多群同时触发会各自拉起浏览器 | 内存/端口压力，队列越排越长 | 加单飞闸门 `measureSem`：排队最多 45 秒，超时回"前面还有人正在测定" |
| `/测定诊断` 信息太少 | 线上难判断是模式、代理还是 cookie 的问题 | 增加"模式 / 代理 / 会话 / Cookie"四项 |
| 遗留 `var _ = io.ReadAll`、`var _ = filepath.Join` | 死代码 | 清掉 |

新增单元测试（不需要网络）：

- `TestBrowserArgsHeadlessDefaults`：默认必须带 `--headless=new` + SwiftShader，且**不许**出现 `UserAgentClientHint`；
- `TestBrowserArgsHeadfulAndProxy`：有头模式不带 headless、代理正确拼进 `--proxy-server`；
- `TestFetchViaBrowserHonorsContext`：ctx 取消立即返回；
- `TestCloseSessionIdempotent`：重复关闭不 panic；
- `TestAcquireMeasure`：单飞闸门行为；
- `TestProxyAddr`：代理地址去空格。

live 回归（真实站点）：**4.5s / 3.5s**，`go vet`、`gofmt` 干净。

### `/测定诊断` 改版：直接跑一次真实流程

之前它只发一个 HTTP GET，必然 403 挑战页，结论没有意义。现在**按插件真实流程**执行一次测定
（启动/复用浏览器 → 过 Cloudflare → 取结果），只回报结果与耗时，回复控制在两行：

```
✅ 通过 · 5s
headless · 无代理
```

失败时多给一条建议：

```
❌ 未通过 · 26s（挑战超时）
headless · 无代理
可试：设 NB_SHINDAN_HEADFUL=1 再启动
```

实现：`Client.SelfCheck(ctx)` → `FetchViaBrowser(162207, "自检")`，
错误经 `shortReason()` 压成「挑战超时 / 未找到浏览器 / 浏览器启动失败 / 超时」等短语。

真实环境实测：`ok=true cost=18.47s mode=headless`（首次含启动浏览器）。

### 2026-12-01（五）移除「黄油角色」＋预热失败的原因

- **命令调整**：按需求移除 `黄油角色`（1115465），保留 `今天是什么星球`… 修正：保留
  `今天是什么少女` / `异世界转生` / `卖萌` / `今日老婆` 四个；帮助文本同步删除。

- **首次预热失败但命令正常**：日志里 `[shindan] 预热失败（首次命令会慢一点）` 属于**冷启动抖动**，
  不是功能坏了。原因：
  1. 新解压/重启后 `data/shindan/profile` 是空的，Edge 首次创建 profile 比平时慢；
  2. 开机瞬间磁盘/CPU 忙，`DevToolsActivePort` 25 秒内没出现；
  3. 之后用户发指令时环境已经稳定，于是**自检和命令都能成功**。

  改进：
  - 预热改为**最多重试 3 次**（间隔 20/40/60 秒）：**每次失败都打 WARN**，三次全失败打 **ERROR**：
  - 启动等待从 25 秒放宽到 **35 秒**，覆盖首次创建 profile 的慢启动。

### 预热日志级别（按需求调整）

```
WARNING [shindan] 预热第 1/3 次未成功（浏览器没有开放调试端口），20 秒后重试
WARNING [shindan] 预热第 2/3 次未成功（…），40 秒后重试
WARNING [shindan] 预热第 3/3 次未成功（…），60 秒后重试
ERROR   [shindan] 预热连续 3 次失败，浏览器可能无法启动（命令仍会重试）: …
```

- 单次失败 = WARN（要能看见，但不至于判定为故障）；
- 三次全失败 = ERROR（浏览器确实起不来，需要人介入排查）；
- 成功时仍是一行 INFO：`浏览器会话已预热`。

### 2026-12-01（六）稳定性改造：凭证缓存 + 轻保活 + 主动续期

**现象**：启动预热能过，过一段时间保活失败、又回到"验证中"。

**查到的成熟做法**（都指向同一个模式：缓存 clearance、少触发挑战、到期前主动续期）：

| 项目 | 关键做法 |
| --- | --- |
| [flaresolverr-go](https://github.com/Rorqualx/flaresolverr-go) | `CLEARANCE_CACHE_ENABLED` + `CLEARANCE_TTL=25m`：按域名/出口缓存 `cf_clearance`（含 UA）复用；`PROXY_STRATEGY=sticky-domain` 保证同站点同一出口 IP；另有 "Two-Phase CDP Bypass"——用**不带 CDP** 的干净浏览器解挑战 |
| [FlareSolverr](https://github.com/FlareSolverr/FlareSolverr) | `sessions.create` + `sessions.keepalive` + `SESSION_TTL=30m`，会话过期就重建 |
| [Byparr](https://github.com/ThePhaseless/Byparr) | FlareSolverr 兼容接口，仅负责"产出可用 cookie 与 headers" |
| [Camoufox](https://camoufox.com/) | 反检测 Firefox 内核，每次启动生成一致的设备指纹 |
| [2026 评测](https://scalebrowser.net/blog/flaresolverr) | 纯等待型方案能过"无交互"挑战，遇到交互式 Turnstile 需要额外手段 |

**我们原来的问题**：保活每 5 分钟就 `Page.navigate` 一次，等于主动把挑战"招"回来；
又没有凭证缓存，重启/重建会话就得重新解一次。

**改造后**：

1. **凭证缓存**（`clearance.go`）：过挑战成功就把 `cf_clearance` 等 cookie + UA 落到
   `data/shindan/clearance.json`，TTL 30 分钟；进程重启也能直接复用。
2. **轻保活**：凭证新鲜（<20 分钟）时，只用**同源 fetch 探活**，不导航 —— 实测一次 **1.1 秒**；
   只有探活发现挑战、或凭证接近过期时才真正导航续期。
3. **主动续期**：凭证年龄 ≥20 分钟时，在保活周期里主动重过一次挑战，把过期风险挡在用户请求之外。
4. **cookie 注入**：新会话启动时先 `Network.setCookies` 注入缓存凭证，省一次挑战。

如果还想更稳，可以把 `NB_SHINDAN_BASE` 指向自建的
[FlareSolverr](https://github.com/FlareSolverr/FlareSolverr) /
[Byparr](https://github.com/ThePhaseless/Byparr) 网关，由它们专门负责过挑战。

### 外部过盾网关适配（FlareSolverr / Byparr）

```bash
set NB_SHINDAN_SOLVER=http://127.0.0.1:8191
```

配置后测定不再自己启动浏览器，而是把过挑战交给网关（`plugin/shindan/solver.go`）：

| 步骤 | 命令 |
| --- | --- |
| 建持久会话（复用 cookie） | `sessions.create {session:"shindan", session_ttl_minutes:120}` |
| 打开测定页（由网关解挑战） | `request.get {url, session}` |
| 提交表单 | `request.post {url, postData, session}` |

- 失败会自动 `ResetSession()` 下次重建；连续失败则**回退本地浏览器**，不会让指令直接失败；
- `/测定诊断` 会显示 `外部过盾 http://…`；
- 兼容 FlareSolverr 与 [Byparr](https://github.com/ThePhaseless/Byparr)（后者是 Rust/Go 风格的高性能替代实现）。

### 入群验证：验证过程中退群会怎样（2026-12-01 修复）

排查结论（修复前）：

1. joinverify **没有处理 `group_decrease`**，某人退群后验证会话不会结束；
2. 定时器到点触发 `onTimeout` → `fail()` → 调 `KickMember` 踢一个**已经不在群里**的人 →
   失败后还在群里发「验证超时，自动移出失败…请管理员手动处理」，属于误导信息；
3. 更危险的是：此人若**重新入群**，`start()` 会替换会话，但**旧定时器仍然指向旧会话对象**，
   触发时按 `key` 找到的是**新会话** → 直接把刚进群的人按"超时"踢掉。

修复：

- 新增 `group_decrease` 处理 → `p.cancel(ctx, gid, uid)`：取消会话（不踢人），
  并在群里提示「某某在验证期间退出了群聊，本次验证已自动取消。」（日志降为 Debug）；
- 定时器闭包改为携带具体会话对象，`onTimeout` 做**身份校验**（`cur != want` 直接返回），
  旧定时器再也伤不到新会话；
- 踢人失败的提示补一句「若对方已自行退群，可忽略此提示」。

单测：`TestCancelOnLeaveAndStaleTimer`（退群取消 + 旧定时器不误伤新会话）。

退群提示示例：

```
测试用户在验证期间退出了群聊，本次验证已自动取消。
```

（取不到昵称时显示"验证对象在验证期间退出了群聊…"）

端到端用例：`TestJoinVerifyLeaveCancelsWithNotice`（入群出题 → 退群 → 断言群里收到"退出了群聊"）。

### aifalse 自检卡片：磁盘改条状 + 新增 GPU 状态（2026-12-01）

- 环形带只保留 **CPU / 内存**（有 `nvidia-smi` 时再加一个 GPU 利用率环）；
- **磁盘分区改成横向条**：`C:` 名称 + 进度条 + `218G / 320G · 68%`，分区多时卡片自动变高；
- 新增 **GPU 段落**：
  - 信息表新增「显卡」（型号）与「GPU 状态」（显存 / 温度 / 驱动）；
  - 采集顺序：`nvidia-smi` → Windows `wmic Win32_VideoController` → PowerShell `Get-CimInstance` → Linux `lspci`；
  - 自动过滤 `Virtual Display` / `Microsoft Basic` / `Parsec` 这类虚拟显卡；
  - 每条采集命令都带超时（3–6 秒），采不到就不显示，不影响卡片生成。
- 已知限制：Windows 的 `AdapterRAM` 是 32 位字段（>4G 会失真）且不给"已用显存"，
  所以非 N 卡只显示总显存，不显示 `0B/…`。

### 非 N 卡（Intel / AMD）怎么读 GPU 状态

`nvidia-smi` 只服务 N 卡；Intel 核显、AMD 显卡没有等价的通用命令行。Windows 上有一条
**对所有 WDDM 显卡都有效**的路子：系统性能计数器（任务管理器显示 GPU 使用率用的就是它）。

| 计数器 | 含义 |
| --- | --- |
| `\GPU Engine(*)\Utilization Percentage` | 各引擎利用率，取**最大值**≈任务管理器的「GPU 使用率」 |
| `\GPU Adapter Memory(*)\Dedicated Usage` | 专用显存已用 |
| `\GPU Adapter Memory(*)\Dedicated Limit` | 专用显存上限 |

本机实测（AMD Radeon 核显，Windows 11）：

```
util_max=2.8   vram_used=456MB
→ 卡片上 GPU 环显示 3%，显存 456M/512M
```

采集顺序（`plugin/aifalse/gpu.go`）：

1. `nvidia-smi`（N 卡，含利用率/温度/驱动）
2. Windows：`wmic`/PowerShell 读型号与驱动 → **PDH 计数器补利用率与显存**
3. Linux：`lspci` 读型号（利用率需要 `intel_gpu_top` / `amdgpu` 的 sysfs，未实现）

**温度**：Intel/AMD 在 Windows 上没有公开的通用接口（WMI 的 `MSAcpi_ThermalZoneTemperature`
是主板温区，不是 GPU）。要读 GPU 温度需要额外依赖：
`LibreHardwareMonitor`（跑起来后可通过 WMI 命名空间 `root/LibreHardwareMonitor` 读）
或厂商 SDK。本插件在拿不到温度时不显示该项，不会瞎猜。

### GPU 温度/利用率：不装第三方程序也能读（2026-12-01 实测）

**Windows 自带两条路，覆盖 Intel/AMD/NVIDIA：**

| 数据 | 来源 | 单位/说明 |
| --- | --- | --- |
| GPU 利用率 | `\GPU Engine(*)\Utilization Percentage` | 取所有引擎最大值 ≈ 任务管理器读数 |
| 显存已用/上限 | `\GPU Adapter Memory(*)\Dedicated Usage / Dedicated Limit` | 字节 |
| **GPU 温度** | `\Thermal Zone Information(*)\Temperature` | **开尔文**，热区名含 `gfx`/`gpu` 的是显卡 |
| CPU 温度 | 同上，热区名含 `cpuz`/`cpu` | 开尔文 |

本机实测（AMD 核显 + Windows 11）：

```
\_tz.batz=294  \_tz.chgz=0  \_tz.cpuz=329  \_tz.extz=302
\_tz.gfxz=298  \_tz.locz=306
→ GPU 24.9°C，CPU 68.9°C，util 2.5%，显存 456M/512M
```

注意：这组热区是**主板 ACPI 固件上报**的（[同类讨论](https://stackoverflow.com/questions/21815510/whats-the-temperature-returned-by-performancecounter-thermal-zone-information)），
多数笔记本/品牌机有独立的 `gfxz`；个别台式机只给一个笼统热区，此时**不显示温度**，绝不会瞎猜。

**Linux**：走 hwmon —— `/sys/class/drm/card*/device/hwmon/hwmon*/temp1_input`（毫摄氏度），
AMD 在 [内核文档](https://docs.kernel.org/gpu/amdgpu/thermal.html) 里有完整说明。

**实现取舍**（`plugin/aifalse/gpu.go`）：

- 把"型号/驱动/利用率/显存/温度"合并成**一次 PowerShell 调用**（约 2–5 秒，原来分三次要 10 秒+）；
- 结果缓存 **20 秒**，重复自检第二次只需 0.2 秒；
- 用 `Get-CimInstance Win32_VideoController` 读型号时过滤 `Virtual`/`Basic`/`Parsec`/`Docker` 等虚拟显卡；
- 想要更高精度（多传感器、功耗、风扇）才需要 `LibreHardwareMonitor` 之类常驻程序——目前不需要。

### 2026-12-02 首次预热流程复查 + 头像清晰度

**预热复查发现的问题**：

1. `Warmup()` 里"已有会话就直接 return nil"，不校验会话是否还活着 —— 如果它已经掉进挑战，
   后面的保活会一直失败，而预热却以为一切正常。现在改成**先 probe 一次**，失效就重建。
2. 三次预热全用同一种模式，headless 过不去时就只能认输。现在：
   - 第 1、2 次按默认模式；
   - 第 3 次若还没成功且当前是 headless，**自动切有头 + 光标抖动**再试（运行期 `forceHeadful`，
     不改用户配置）；日志会写 `预热改用有头模式做最后一次尝试`。
3. `成功时`仍只打一行 `浏览器会话已预热`；单次失败 WARN、三次全失败 ERROR。

**头像清晰度**：

- `AvatarOf` 默认尺寸从 **100 → 640**；事件里给的 `/100` 小图也会被 `upgradeAvatarSize()`
  改写成 `/640`（只处理 `thirdqq.qlogo.cn/qqapp/{appid}/{openid}/{size}` 这种形状）。
- 群成员列表补的全员头像同样走 640。
- 欢迎语模板 `{avatar}` 的 markdown 显示尺寸由 100 提到 160，源图 640，缩放后不再糊。

实测（本地）：连续两条 4.0s / 3.4s；保活 331ms。

### `/素材用量` 一直显示"尚未校准"（2026-12-02 修复）

**原因**：`MediaUsage()` 只是读本地缓存，而本地缓存（`mediaTotal`）只在
**上传素材**时由 `ensureMediaHeadroom` 校准。刚启动、或从没上传过图，
缓存就是未知 → 永远显示"尚未校准（下一次上传时会向平台查询）"。

**修复**：新增 `Bot.RefreshMediaUsage(ctx)`，`/素材用量` 直接向平台查一次
（`GET /v2/media-images`，10 秒超时）：

```
素材库用量
· 已用：12 / 100（12%，剩余 88 张）
· 主动清理：达到 85 张时清理到 70 张
· 强制清理：撞上限时清理到 60 张再重试
· 本次运行累计淘汰：0 张
· 上次校准：12-02 12:40
```

查询失败时不会假装有数据，而是照实说：

```
⚠ 本次向平台查询失败：<原因>（显示的是上次缓存）
```

端到端用例：`TestMediaUsageQueriesPlatform`（断言不再出现"尚未校准"、且显示真实 `0 / 100`）。

### 素材库清理与"累计淘汰"审查（2026-12-02）

逐条核对 `mediaquota.go`，找出并修掉 4 个真问题：

| # | 问题 | 后果 | 修复 |
| --- | --- | --- | --- |
| 1 | **清理没有互斥** | 并发上传时两边都判定"超额"，各删一轮；4 个并发能把 100 张删到个位数 | 新增 `mediaSweepMu`，清理串行化 |
| 2 | **`sweepMedia` 又减一次 total** | `DeleteMediaImage` 内部已 `bumpMediaTotal(-1)`，清理再减一次 → **双扣**，用量显示比实际小 | 删除后不再动 total，只记录日志（本轮自查发现，差点写成新 bug） |
| 3 | **单轮 40 张上限，超了就不管** | 用量远超上限时（如 105 张清到 60）一轮清不完，重试上传仍 40035007 | 新增 `sweepToTarget`：分轮清理，最多 16 轮，无进展即退出 |
| 4 | **强制清理复用上传的 ctx** | 上传链路 ctx 快到期时删除半途而废 | 强制清理用独立 30 秒 ctx（`context.WithoutCancel`） |

另外两处措辞/语义修正：

- 「本次运行累计淘汰」只统计**真正删除成功**的张数；平台侧已不存在的（40035008）单独记日志，不计入淘汰；
- 跳过清理的判断要求本地 total **刚校准过**（`!mediaTotalStale()`），避免拿过期小数字误判为"已经够低"。

新增测试：

```
TestConcurrentSweepDoesNotOverDelete   4 个并发只会删一次（50→40，删 10 张）
TestSweepKeepsConcurrentUploadCount    删除不双扣（31 张删 2 张 → 28）
TestSweepToTargetRunsMultipleRounds    单轮上限 5 时 60→10 分多轮完成，淘汰计数 50
```

顺带修掉两个因头像尺寸从 100 改 640 而失效的旧断言。

### shindan：不 @ 别人时"意外报错"（2026-12-02 修复）

**原因**：处理器里用了 `ctx.NickName()`。ZeroBot 的这个方法有两个坑：

1. 第一行 `ctx.State["args"].(string)` 是无检查的类型断言；
2. 取昵称时会读 `ctx.Event.Sender.NickName` —— 而 **Sender 是 `*User`，可以是 nil**。
   群里"只发指令、不 @ 任何人"的消息一旦走到这条分支，就是 **nil 指针 panic**，
   被引擎 recover 后只留一行日志，用户侧表现为"没有回复/意外报错"。

**改法**：不再用 `ctx.NickName()`，自己解析目标（`measureTarget`）：

```
1. 消息里 @ 了别人（跳过机器人和自己） → 用那个人的昵称
2. 指令后面跟了文字（「今天是什么少女 张三」） → 用这段文字
3. 都没有 → 触发指令的人自己（Sender 昵称 → 事件缓存昵称 → "无名"）
```

顺带：

- `personName()` 全程判空，永不 panic；
- 测的是别人时，结果前面用 `at` 指向对方，群里一眼能看出是谁的测定；
- 新增 `NB_SHINDAN_OFFLINE=1`（仅测试用）：不发网络、不开浏览器，直接返回固定结果，
  端到端用例靠它跑通完整链路。

**用例**：

```
TestMeasureTarget                    只发指令/Sender 为 nil 不 panic；@别人/@自己/文本参数各自正确
TestTrimName                         去掉引号与 @ 残留
TestShindanUsesSenderWhenNoAt        只发指令 → 用发送者昵称
TestShindanUsesArgumentName          「今天是什么少女 张三」→ 用张三
TestShindanAtSomeoneElse             @别人 → 结果以 at 指向对方
```

### 告别辞 `{nickname}` 在"没发过言的人退群"时为空（2026-12-02 修复）

**原因**：`{nickname}` 走的是 `ctx.CardOrNickName(uid)`，它的数据来自
`get_group_member_info`。而基座对这个 action 的实现是"**先查事件缓存，再查接口**"：
说过话的人有缓存（`PersonOf`），**从没发过言的成员缓存是空的**，
接口又需要白名单（40012010），于是昵称返回空串 → 模板渲染成 `" 走好"`。

**改法**：

1. 基座新增 `Bot.MemberNickname(ctx, gid, uid)`：缓存 → **主动查 `/v2/groups/{oid}/members/{uoid}`** → 空串；
2. manager 新增 `displayName()`，回退链：`MemberNickname` → `CardOrNickName` → Sender 昵称 → **`"该成员"`**，
   保证 `{nickname}` 永远不会渲染成空白；
3. 退群提醒的兜底文案、踢人提示也统一用 `displayName`；
4. 顺手修掉 `welcomeMarkdown` 在没有机器人实例时仍去查群名导致的空指针（`{groupname}` 留空即可）。

**用例**：

```
TestMemberNicknameFallback      缓存命中返回昵称；未知成员/uid=0 返回空且不 panic
TestDisplayNameNeverEmpty       无 Sender、他人无缓存 → "该成员"
TestWelcomeMarkdownNicknameFilled   {nickname} 被替换且非空
```

### 查证：官方文档确认 + 新增两条不用白名单的路（2026-12-02）

查了官方 wiki，结论明确：

| 来源 | 是否带昵称 | 前置条件 |
| --- | --- | --- |
| [群成员加入/退出事件](https://bot.q.qq.com/wiki/develop/api-v2/autogen/event/group_member_add.html) | ❌ 只有 `member_openid` | — |
| [获取群成员信息](https://bot.q.qq.com/wiki/develop/api-v2/autogen/api/v2_groups_group_openid_members_member_openid.get.html) | ⚠️ 有 `username` | **内邀接入中**，错误码 11253「该接口仅白名单机器人可用」 |
| [用户申请加群事件](https://bot.q.qq.com/wiki/develop/api-v2/autogen/event/group_join_request.html) | ✅ **带 `username`** | 机器人是群管理员（不需要白名单） |
| [入群申请列表](https://bot.q.qq.com/wiki/develop/api-v2/autogen/api/v2_groups_group_openid_join_request_list.get.html) | ✅ 带 `username` | 机器人是群管理员（不需要白名单） |

所以补了两条**不需要白名单**的路径：

1. **入群申请事件直接缓存昵称**：`GROUP_JOIN_REQUEST` 里的 `username` 在
   `rememberPerson()` 存下来 —— 申请（含自动审批）那一刻就拿到了名字，
   之后欢迎语/告别辞的 `{nickname}` 自然有值，哪怕这个人一句话都没说过。
2. **入群申请列表兜底**：`MemberNickname` 在成员接口失败或返回空时，
   再查 `GET /v2/groups/{oid}/join_request_list`，按 `member_openid` 匹配取 `username`。

剩下的场景（机器人入群前就在的老成员、没有走过入群申请的人）官方确实没有
非白名单的读法，`displayName` 会兜底成「该成员」。

用例：

```
TestJoinRequestCachesNickname         入群申请事件 → 缓存 "沉默的人"
TestMemberNicknameFromJoinRequestList 成员接口不可用 → 从申请列表取到 "丙"
TestMemberNicknameFallback            缓存命中 / 未知成员返回空且不 panic
```

### 昵称补全（2）：好友信息接口 + 群名片 member_nickname（2026-12-02）

在原有「入群申请缓存」之上，又接了两条官方口子：

**① 群名片 `member_nickname`（2026-11-16 新增字段）**

群消息事件的 `author` 与 `mentions[]` 都带 `member_nickname`（群内昵称）。
基座现在同时记住两套名字：

- `Nickname` ← `username`（QQ 昵称）
- `Card` ← `member_nickname`（群名片，**显示优先**）

好处：群里显示的称呼更贴合语境；**被别人 @ 过的人**也会被顺手缓存——
这是"没发过言但被 @ 过"的人唯一的数据来源。

**② 好友信息接口 `GET /v2/users/{openid}/info`**

- 不需要白名单，只要对方是机器人好友；
- 返回 `username` + 头像原图；
- 基座会记住单聊 `user_openid`（C2C 事件里拿到），查昵称时依次尝试
  `user_openid` → 群 `member_openid`（两者是不同命名空间，都试一遍）。

`MemberNickname` 的完整回退链现在是：

```
事件缓存（含群名片/被@/入群申请）
  → GET /v2/groups/{gid}/members/{oid}      （白名单）
  → GET /v2/groups/{gid}/join_request_list  （管理员即可）
  → GET /v2/users/{openid}/info             （好友即可）
  → "" （调用方兜底成「该成员」）
```

用例：

```
TestMemberNicknamePrefersGroupCard   说话者用群名片；被 @ 的人也进了缓存
TestMemberNicknameFromUserInfo       好友信息接口兜底生效
TestMemberNicknameFromJoinRequestList 申请列表兜底
TestMemberNicknameFallback           都没命中时返回空（不 panic）
```

### Cloudflare 绕过的全网调研结论 + shindan 稳定化改造（2026-12-02）

查了当前（2026-12）主流方案，结论一致：**能不能过不取决于"更聪明的自动化库"，
取决于浏览器"像不像真人浏览器"**。

| 方案 | 核心手段 | 对我们的适用性 |
| --- | --- | --- |
| [patchright](https://github.com/Kaliiiiiiiiii-Vinyzu/patchright) | 1) 不用 `Runtime.enable`（最大 CDP 泄漏点），改用隔离执行上下文；2) 关掉 Console 域；3) 默认加 `--disable-blink-features=AutomationControlled`、去掉 `--enable-automation`；4) **官方建议 headed + persistent context + 不设 viewport/UA** | 思路直接可用（我们本来就没开 Runtime/Console） |
| [Camoufox](https://camoufox.com/) | 反检测 Firefox，每次启动生成一致的设备指纹 | 需 Python 旁车，服务器没装 |
| [FlareSolverr](https://github.com/FlareSolverr/FlareSolverr) / [Byparr](https://github.com/ThePhaseless/Byparr) | 专门服务做挑战，clearance 缓存 | 已适配 `NB_SHINDAN_SOLVER` |
| [curl_cffi](https://github.com/lexiforest/curl_cffi) | 只复制 TLS/JA3 指纹，**不执行 JS** | 过不了 JS 挑战，只能省掉"TLS 指纹可疑"这一项 |
| patchright 维护者原话 | **headless 无法真正隐藏**（UA 带 HeadlessChrome），服务器建议 headed + Xvfb | 我们提供 headed 模式 |

**关键洞察**：我们之前的"无头 + SwiftShader 软件 WebGL"其实**自带机器人特征**——
WebGL renderer 会报 `Google SwiftShader`，而真机是 `ANGLE (...)`。这就是"时好时坏"的根源之一。

#### 改造内容

1. **默认模式改为「无头 + 真实 GPU」**（`headless-gpu`），不再注入 SwiftShader：

   ```
   NB_SHINDAN_MODE=headless-gpu  默认，实测 5/5 成功，稳定后约 9 秒
                  headless-sw   无头 + 软件 WebGL（老方案，约 20 秒）
                  headed        有头 + 真实 GPU（窗口移到屏幕外 -2400,-2400）
                  headed-sw     有头 + 软件 WebGL
   ```

2. **运行期自动降级**：预热/测定连续失败时 `headless-gpu → headless-sw → headed`，
   每次都关闭旧会话重建（日志会写 `模式降级：headless-gpu → headless-sw`）。

3. **去掉 `Emulation.setDeviceMetricsOverride`**：视口伪造是可检测指纹，
   改成直接用 `--window-size`，DOM 坐标与真实窗口一致。

4. **有头模式不再覆盖 UA**：真实浏览器自带真实 UA 才是最优；只有无头才需要覆盖（否则带 HeadlessChrome）。

5. **挑战等待先看 cookie**：轮询 `cf_clearance`（`Network.getAllCookies`，不执行页面 JS），
   出现后再用一次 `Runtime.evaluate` 确认表单 —— 减少挑战期间的 JS 执行痕迹。

#### 实测数据（每次全新 profile，强制过挑战）

```
模式           成功   平均耗时
headless-gpu   2/2    9.2s
headless-sw    2/2    20.4s（首轮 31.9s）
headed-sw      2/2    15.0s
headed         1/2    9.1s（有一轮拿不到结果页）

稳定性（headless-gpu 连续 5 轮冷启动）：5/5 成功，冷启动 23s，之后 8.6–9.3s
保活探活：502ms；连续两条测定：4.8s / 4.6s
```

### 保活通过率低：找到真凶是"过度导航"（2026-12-03）

**现象**：首次过挑战基本没问题，但保活（每 5 分钟）通过率低。

**实测过程**：在已有会话上连续做 5 次 `warmPage`（每次一个新导航）：

```
第 1-4 轮 ok  耗时 1.8s / 2.2s / 1.9s / 2.0s
第 5 轮  失败  耗时 1m17s（挑战超时）
之后整条会话被打成"高风险"，连冷启动都要 79s 才失败
```

**结论**：Cloudflare 会按**导航频率**给会话/出口打分。我们之前每 20 分钟主动导航一次
"续期"，加上失败后立刻重试，等于反复撞墙——越撞越糟。

**改造**：

1. **保活永不主动导航**：每次保活只做一次同源 `fetch` 探活（约 0.5s）；
   只有探活失败才重新过挑战。
2. **挑战冷却（指数退避）**：失败后 1 分钟 → 3 分钟 → 10 分钟，冷却期内不再撞；
   `/测定诊断` 会显示 `冷却中：X 后再试`。
3. **失败两次就换干净 profile**：冷启动 5/5 通过，比在"被打脏"的 profile 上反复重试有效。
4. **行为信号**：导航后做几秒随机鼠标移动 + 小幅滚动（`humanWarmup`），
   挑战迟迟不过时每 7 秒补一次；若页面上出现 Turnstile 组件，用**真实鼠标事件**点一下。
5. **少一次导航**：测完不再导航回测定页（结果页仍是同域文档，探活照样可用）。

**验证**（按生产节奏，两轮之间间隔 25 秒）：

```
续期成功率 3/3，平均 2.4s
保活探活 4.9s（含一次续期） / 0.5s（纯探活）
冷启动 → 保活 → 取数 全链路通过
```

单测：`TestSolveCooldown`（1/3/10 分钟退避 + 成功清零）。

### 签到：每人每天第一次出图提速（2026-12-04）

**实测瓶颈**（本机，pic.re 取背景）：

| 环节 | 原耗时 |
| --- | --- |
| `process.SleepAbout1sTo2s()` 人为等待 | **1–2 s** |
| 背景图 `pic.re`（串行、无超时、最多 3 次） | **3.8 / 7.1 / 10.8 s**（三次实测） |
| 头像 `q4.qlogo.cn`（官方 API 无 QQ 号，拿到的是占位图） | ~0.3 s |
| 字体解析（每次绘制都重新 parse） | 数十毫秒 |
| `usedToday` 每次拉图都扫整天目录算 sha256 | 用户越多越慢 |

**改造**：

1. **删掉人为 1–2 秒等待**；
2. **背景预取池**：启动后两个协程持续下载背景进池（容量 5），签到直接从池里取 → 落盘即可；
3. **头像改为 openid 的正确地址**（`bot.AvatarOf`，thirdqq），带 6 秒超时；
   头像字节与解码结果**按天缓存**，同一人多次签到不再重复下载/解码；
4. **头像与背景并行**下载；
5. **字体集合缓存**（`opentype.Collection` 只解析一次）+ 启动后台预热；
6. **当天背景哈希表**放内存，`usedToday` 不再扫目录；
7. 背景下载加 **10 秒超时、最多 2 次**（原来可能挂 30 秒以上）。

**实测结果**（预取池有货时，真实网络）：

```
initPic 首次 = 242 ms（改前 1–2s 等待 + 4–11s 下载 ≈ 6–13s）
绘制       = 165 ms（字体已缓存）
合计       ≈ 0.4 s，且之后同一天内二次为 0 ms（文件已在）
```

池子空时的兜底：最多等 300ms，然后现下载（和以前一样，但不会无限期挂住）。

用例：

```
TestBackgroundPoolHitAndFallback  池子命中不下载；空池才回落下载
TestAvatarBytesCache              头像字节/解码按天缓存
TestFontFaceCache                 字体只解析一次
TestSignInFirstDrawTiming         端到端计时（-tags live）
```

### 签到背景：多图源 + 格式校验 + 更大的预取池（2026-12-04）

**1. 加备用图源（都会进预取池）**

```go
var backgroundSources = []string{
    "https://pic.re/image",              // 上游原图源：海外，4–11s，偶尔 AVIF/webp
    "https://api.elaina.cat/random/pc",  // 备用：横屏壁纸，实测 jpeg，0.2–0.9s
    "https://t.alcy.cc/pc",              // 备用：随机二次元，webp，约 0.4s
    "https://www.loliapi.com/acg/pc/",   // 备用：随机二次元，webp，约 0.4s
}
```

实测（本机）：

| 图源 | 大小 | 格式 | 耗时 |
| --- | --- | --- | --- |
| pic.re | 2.6 MB | webp | 3.8–15 s |
| api.elaina.cat/random/pc | 400 KB | **jpeg**（4012×2086 / 2027×1140） | 0.22–0.87 s |
| t.alcy.cc/pc | 843 KB | webp | 0.42 s |
| loliapi | 141 KB | webp | 0.37 s |

并且**每次下载从不同图源开始**（轮转），预取池能快速轮转，不会每次都先等 pic.re 那 4–11 秒。

**2. 图片格式校验**

`ensureDecodable` 现在返回 `nil` 表示"这张图用不了"：

- jpeg / png / gif → 原样通过；
- webp → 转成 png；
- **AVIF**（`ftypavif`/`heic`/`mif1`）→ 有 `ffmpeg` 就转 png，没有就**拒收**，
  调用方换下一个图源；
- 其它损坏数据 → 拒收。

下载请求也带上 `Accept: image/webp,image/jpeg,image/png`（明确不要 AVIF）。

**3. 预取池扩容**

- 容量默认 **20**（原来 5），可用 `NB_SCORE_BG_POOL` 调整（1–200）；
- 预取协程 **3 个**并发补货。

**实测**：池子备货几乎瞬时（轮转到 elaina 时 0.3s 就有货），
首次出图 `initPic = 248ms`，绘制 `228ms`。

用例：`TestEnsureDecodableFormats`（PNG/webp/垃圾/AVIF）、`TestIsAVIF`、`TestBgPoolSize`。

### 日志：图片消息不再显示空白 + 撤回打 WARN（2026-12-04）

**1. 图片消息日志空白的原因**

ZeroBot 的收消息日志打的是 `Event.RawMessage`，而基座原来把 `raw_message` 设成
`content` —— 图片/语音/文件消息的 `content` 本来就是空的，于是日志成了
`收到群(...)消息 测试群员 :`（后面什么都没有）。

改法：`raw_message` 改用**消息段摘要**：

```
[图片]               纯图片
你好[图片]            文字+图片
[@][图片×2][语音]     多附件
[文件:report.txt]
```

（`zero.Ctx.MessageString()` 仍走 `ExtractPlainText()`，插件匹配文本的行为不变。）

**2. 撤回没有官方事件，改为在撤回接口处记 WARN**

查过官方文档：群聊/单聊**没有**撤回事件推送（只有频道消息有 `MESSAGE_DELETE`），
撤回只能主动调 `DELETE /v2/groups/{oid}/messages/{id}`。所以在基座的
`delete_msg` 动作里用 WARN 记一笔：

```
WARNING [撤回] group 消息 msg_id=MSG_R target=G_R(gid=200000000000000001)
```

日志带 `msg_id` 与目标（群 openid + 内部 gid），排查"这条消息怎么没了"时直接能对上。

用例：`TestImageMessageLogSummary`（图片消息 raw_message 非空且含"图片"）、
`TestRecallLogsWarn`（撤回时产生 WARN 且包含 msg_id/目标）。

### 日志带上图片直链（2026-12-04）

按需求把收到的图片链接直接写进日志：

```
INFO [bot] [1851] 收到群(...)消息 测试群员 : [图片]https://multimedia.nt.qq.com.cn/download?appid=...&fileid=...&rkey=...&spec=0
```

多图与混合内容：

```
你好[图片×2]https://.../b.png https://.../c.jpg
[图片][语音]https://.../image.png https://.../voice.wav
[文件]report.pdf(https://.../report.pdf)
```

说明：

- 链接带 `rkey`，**过期即失效**（官方未写时长，实测为准），要长期用必须当场下载转存；
- 语音走 `voice_wav_url`（silk 转好的 wav），视频/文件同理给各自 URL；
- 只用摘要替换 `raw_message`，插件的文本匹配（`MessageString()`）不受影响。

用例：`TestImageMessageLogSummary`（单图/多图/文字混合）。

### 修复：`/指令` 失效 + @ 记录丢失（2026-12-04）

**根因**：上一版把 `raw_message` 改成了"消息段摘要"（带图片直链），而它不只是日志：

| 使用方 | 用途 |
| --- | --- |
| `plugin/manage` 的 `slash()` | 判断用户是否敲了 `/`（读 RawMessage 前缀） |
| `plugin/breakrepeat` | 用 RawMessage 做重复消息去重 |
| `plugin/guard` | 判断是否依赖全量消息 |

于是带 `/` 的指令在被 `@` 前缀污染后全部失效，`@` 的 openid 也从日志里消失了。

**另一处问题**：官方 `content` 里的 `@` 是 `<@openid>` 标记，`rawText` 原来只 trim 空格，
所以 `@某人 /指令` 的 `raw_message` 以 `<` 开头，`slash()` 自然判不出来。

**改法**：

1. `raw_message` 恢复**纯文本语义**：`rawText` 现在会剥掉 `<@openid>` / `<emoji:id>` 标记；
2. `@` 记录改为**追加在文本末尾**：`你好 [@200000000000000002]`（不影响 `/` 前缀判定）；
3. 纯附件消息的 `raw_message` 给类型占位（`[图片]`），日志不再空白；
4. **图片直链改到单独一行附件日志**（INFO）：
   ```
   INFO [bot] 群(2591...) 发图的人 的附件: [图片]https://example.invalid/a.png
   INFO [bot] 群(2591...) 发图的人 的附件: [图片×2]https://.../b.png https://.../c.jpg
   ```
5. 新增 `promoteSlashCommand`：`[@某人][/用法 xxx]` → `[用法 xxx][@某人]`，
   让 `@某人 + /指令` 也能命中（@ 段保留给插件用）。

**用例**：`TestSlashCommandWithAtPrefix`（纯 `/指令` 与 `@某人 + /指令` 都必须命中）、
`TestImageMessageLogSummary`（raw_message 占位 + 附件行带链接）、
`TestAtRecordedInRawMessage`（raw_message 里能看到 @ 对象）。

### 图片日志改成 CQ 码形态（对齐上游 ZeroBot）（2026-12-04）

现在 INFO 行与 go-cqhttp 时代的 ZeroBot 一致：

```
INFO [bot] [18331] 收到群(123456789)消息 群友A : [CQ:image,file=CB6345FC....jpg,url=https://multimedia.nt.qq.com.cn/download?appid=1407&fileid=...&spec=0&rkey=...]
INFO [bot] [18332] 收到群(...)消息 某人 : 你好[CQ:image,file=b.png,url=https://...]
INFO [bot] [18333] 收到群(...)消息 某人 : /管理菜单[CQ:at,qq=123]
```

其它类型同样用 CQ 码：`[CQ:record,file=...]`、`[CQ:video,file=...]`、
`[CQ:file,name=...,url=...]`、`[CQ:face,id=...]`、`[CQ:at,qq=all]`。

**兼容性**（关键约束）：

- 文本永远排在**最前面**，所以 `manage` 的 `/` 前缀判定、`breakrepeat` 去重都不受影响；
- `@某人 + /指令` 仍会把命令文本提到首位（`promoteSlashCommand`），不会被 at 挡掉；
- 附件文件名来自事件的 `filename` 字段（webp 转 png 后名字不变）。

用例：`TestImageMessageLogSummary`（单图/多图 CQ 码）、`TestAtRecordedInRawMessage`（`[CQ:at,qq=..]`）、
`TestSlashCommandWithAtPrefix`（`/指令` 与 `@某人 + /指令` 都能命中）。

### 审计后修复：P0 + P1（2026-12-04）

**P0 — 进程直接退出的两个坑**

| 文件 | 改动 |
| --- | --- |
| `plugin/score/sign_in.go` | DB 改为**同步**初始化 + `recover`，失败只禁用签到（`sdb == nil` 时回提示），不再在裸 goroutine 里 panic |
| `plugin/manager/manager.go` | 同上；新增 `dbReady` 与 `needDB()`，9 处用到 db/clock 的指令与 2 处通知在未就绪时安全返回（避免零值 `clock` 的 nil map panic） |

**P1 — 功能错误**

| # | 文件 | 改动 |
| --- | --- | --- |
| 3 | `internal/event.go` | 引用消息的 `[引用] …` 改为**追加到 segs 末尾**，且先过 `rawText` 去掉 `<@openid>`；不再顶掉 `Message[0]`（否则"引用后发指令"全部失效） |
| 4 | `plugin/score/draw.go` | 字体缓存 key 与数据对齐（Maoken 数据配 `MaokenFontFile`），修掉"猫啃字体永不生效 / 随机字体错乱" |
| 6 | `plugin/manager/manager.go` | `/翻牌` 成员列表为空时回提示，不再 `rand.Intn(0)` panic |
| 7 | `plugin/shindan/shindan.go` | `err == ErrChallenge` → `errors.Is(...)`，挑战失败时能给出"复制 Cookie"的指引 |
| 8 | `cmd/nanobot/main.go` | 退出时调用 `shindan.CloseBrowser()`，避免 Edge 孤儿进程锁死 profile |
| 9 | `internal/send.go` | `Caps.RecvAll` 不再嵌套取读锁（可能永久死锁），抽出 `recvAllLocked`；零值 Caps 自动初始化 map |
| 10 | `internal/event.go` | `id` 为空的事件不再参与去重（原来键退化成 `"类型:"`，10 分钟内同类事件只处理第一条） |
| 11 | `plugin/gif/context.go` | 素材下载改为 10s 超时的专用 client（原来无超时，一条挂死会锁死单并发的 gif 插件） |
| 12 | `plugin/aifalse/sysinfo.go` | 背景下载移出 `bgMu`；`GetRealURL` 换成自带 8s 超时的 HEAD 实现 |

**新增用例**

```
TestQuoteSegmentGoesLast       引用消息 Message[0] 仍是命令文本，引用在末尾
TestEmptyEventIDNotDeduped     无 id 的同类事件各处理一次
TestRecvAllNoDeadlock          RecvAll/SetRecvAll 并发不死锁
TestRankNoBarsPanic（并入签到排名分支）  空排行榜回提示
```

**未修（按你的要求保留）**：`joinverify` 的"换一题后超时定时器不重置"。

### 入群验证文案：不再暗示"换题会延长时间"（2026-12-04）

定时器按**入群那一刻**起算（换题不重置，这是既定行为，本次不动），
但文案原来写的是"请在 600 秒内…您还可以更换 N 次题目"，换题后看起来像重新计时。

改为按**真实剩余时间**显示，并写明规则：

```
请选择图中**所有含手性碳的区域**，然后点「提交」。
剩余约 **542 秒**（自入群起算，换题不延长时间）；超时或验证失败将自动移出。您还可以更换 2 次题目。
```

剩余时间用 `started + TimeoutSec` 计算（也就是定时器真正触发的时刻），
不会因为 `reseed` 改了 `deadline` 而虚高。

### 审计修复：A/B/C 三批（2026-12-04）

**A 批（零行为变化的防御性修复）**

| 项 | 文件 | 改动 |
| --- | --- | --- |
| A1 | `internal/upload.go` | 分片 `index<0` / `blockSize<=0` / `start<0` 时跳过，消除 slice 越界 panic |
| A2 | `internal/caller.go` | `asMessage` 对类型化 nil 指针返回 nil |
| A3 | `internal/webhook.go` | `go b.Feed` 外层 `recover` |
| A4 | `plugin/manage/switch.go`、`plugin/manager/slow.go` | `botNickName()` 取代裸 `NickName[0]` |
| A5 | `plugin/shindan/browser.go` | `close()` 的 `/json/close` 用 2s 超时 client + 关 body |
| A6 | `plugin/shindan/browser.go` | 临时 profile 启动失败时 `RemoveAll` |
| A7 | `plugin/shindan/env.go` | `newTab` 用 5s 超时 client |
| A8 | `plugin/joinverify/joinverify.go` | 旧 timer 走 `stopTimer()`（补锁） |
| A9 | `plugin/joinverify/joinverify.go` | `refresh` 的 `newChallenge(p.rng)` 放进 `p.mu`（rng 非并发安全） |
| A10 | `plugin/score/draw.go` | 两个绘制 goroutine 用局部 err，消除数据竞争 |
| A11 | `internal/bot.go` | `routeOf` 校验 `Expire`，过期路由不再打到平台 |
| A12 | `internal/send.go` | `wkey` 用 `itoa64` |
| A13 | `internal/event.go`、`caller.go` | 删除死代码 `dedupeKinds`/`attachmentSummary`/`asInt64Str` |
| A14 | `plugin/score/sign_in.go` | 背景哈希在**落盘成功后**才登记（去掉幽灵记录），`usedToday` 去掉未用参数 |

**B 批（行为修正）**

| 项 | 改动 |
| --- | --- |
| B1 | 签到跨天计数改为从 1 开始（旧代码用重置前的 `count+1`，导致每天 +1） |
| B2 | 签到"读-判-写"按 uid 分片加锁（64 把），杜绝并发签到双倍加分 |
| B3 | `saveRoster` 写库失败时把 dirty 合并回去，恢复后不丢成员缓存 |
| B4 | 事件回复撞 40054005 时改用 `nextEventSeq` 领新序号；删掉会污染 msg_id 票据的 `Bump(...,1)` |
| B5 | `evseq` 改为带时间戳按 TTL 淘汰（原来超 512 条整表清空 → 有效期内事件从 seq=1 重来） |
| B6 | `eventReplySupported` 只保留真正会被记录且平台接受的类型；`LastEventID` 按白名单过滤 |
| B7 | 互动 ack 改为"谁先 claim 谁发"；自动 ack 让出 120ms 给插件；去重表按时间淘汰 |
| B8 | 素材嗅探补 `image/webp` |

**C 批（有连带影响，已按评估执行）**

| 项 | 改动 |
| --- | --- |
| C1 | `cfg.Intents` → `b.intents`（atomic）；Identify/Telemetry/重连降级统一走原子量 |
| C2 | manage 的命令匹配从"纯前缀"收紧为"命令词 + 边界"（`commandExact`），不再吃掉 `/响应堆` 这类消息 |
| C3 | `HasSession` 改用原子快照，不再抢 `sessMu`（Warmup 持锁期间用户命令不再被阻塞几十秒） |
| C4 | webhook 增加时间戳新鲜度校验（±10 分钟；缺失/非法放行并告警），防重放 |

**新增/调整的用例**

```
TestEventSeqNotReset             600 个事件后，存活事件的 seq 仍递增（不重置）
TestLastEventIDFiltersUnsupported 群成员事件不再被当作可回复事件
TestWebhookRejectsUnsignedAndForgedCallbacks（时间戳改成当前）
TestIntentRejectedDropsMemberIntentOnce（读 b.intents 而非 cfg.Intents）
plugin/prio 解析器支持具名导入，并重新 go generate
```

**明确不改（D 类，附理由）**：`manage` 用裸 `zero.New()`（刻意设计，管理指令要能救砖）、
`sender.card` 恒空（改会动所有插件的显示语义）、`people`/`userOpenIDs` 加 TTL（有删活跃映射的风险）、
`rawText` 最坏 O(n²)（消息长度有限，风险≈0）。

### 日志：at 按真实位置记录 + 引用信息补全（2026-12-04）

**1. at 不再一律挪到末尾**

现在 `raw_message` 直接扫描 `content` 生成，**at/表情在原文里的位置就是日志里的位置**：

```
content="<@U_A> 你好"        → [CQ:at,qq=U_A] 你好
content="你好<@U_B>世界"     → 你好[CQ:at,qq=U_B]世界
content="你好 <@U_C>"        → 你好 [CQ:at,qq=U_C]
content="<@all> 集合"        → [CQ:at,qq=all] 集合
```

附件在 `content` 里本来就没有位置信息，按平台给出的顺序追加到末尾；引用块随即其后。

**2. 引用消息的记录更完整**

```
继续[引用 ref=REF_1 idx=REF_2 from=原群名片(U_A) type=103 : 被引用的原文 [CQ:image,file=q.png,url=https://...]]
```

包含：`ref_msg_idx`、本条 `msg_idx`、被引用消息的发送者（优先群名片）、元素的 `message_type`、正文（超 300 字截断）、元素附件的 CQ 码、嵌套元素条数；
若平台只给了 `ref_msg_idx` 没给元素内容，则如实写：

```
问一下[引用 ref=REF_9（未携带被引用内容）]
```

**3. 顺带修掉的一个语义坑**

`raw_message` 按真实位置排版后，以 at 开头的消息不再以 `/` 开头，
`manage` 的"是否敲了斜杠"判定会失效。改为**事件层打标记**：
`parseContent` / `promoteSlashCommand` 在剥掉真实存在的 `/` 时给文本段写
`slash="1"`，`manage.slash()` 优先读这个标记（raw_message 前缀作兜底）。

**用例**：`TestRawMessageKeepsAtPosition`（4 种位置）、`TestRawMessageQuoteSummary`
（ref/idx/作者/正文/附件）、`TestRawMessageQuoteMissingElement`（缺内容如实记录）、
`TestSlashCommandWithAtPrefix`（`@某人 + /指令` 仍能命中）。

### 保活/重解通过率低：找到 3 个真原因并修掉（2026-12-04）

**原因一：probe 之后立刻提交旧表单 → 服务端 400**

为保活加的 `probe()` 会 GET 一次测定页；站点在 GET 时可能轮换表单 token，
而页面里的旧 token 仍然留在 DOM → 随后的提交换来 `400 Bad Request`，
表现就是"指令触发重新验证失败"。**实测复现并定位**：加上"提交前探活"后必现，
去掉后立即恢复。
修复：`browserSession.probed` 标记，probe 过后**不再走快速路径**，提交前重新导航。

**原因二：会话被挑战打脏后，在原地反复重试**

实测：同一会话里连续导航，前 4 次 2 秒内通过，第 5 次开始超时，之后整条会话报废。
修复：**失败即换新身份**——

- `solveFreshLocked()`：过挑战失败 → `ResetProfile()` → 用干净 profile 再试一次；
- `FetchViaBrowser`：挑战失败 → 换新会话重试一次（用户无感）；
- `KeepAlive`：探活失败 → 直接关旧会话 + 换干净 profile 续期，不再"等连续 2 次"。

**原因三：clearance 过期后才被迫重解**

cf_clearance 约 30 分钟过期，旧逻辑是"等到探活失败再重解"，那时旧会话已不可用。
修复：**提前轮换**——会话过挑战成功满 22 分钟时，用**临时 profile 起一个候选浏览器**
先过挑战，成功才替换旧会话；失败则继续用旧会话，等下一轮再试（不出现"两个都不能用"的空窗）。

**其它**：

- 过期的 `cf_clearance` 不再注入（>25 分钟），避免 CF 因"无效凭证"直接给交互式挑战；
- 过挑战失败时删除本地 clearance 缓存；
- 冷却时间从 1/3/10 分钟缩短到 **10/30/60 秒**，不再让用户命令被长时间挡住；
- CDP 读超时会话立刻标记失效（原来会留下"半死会话"，每条命令干等 30 秒）。

**实测（本机）**：

```
预热 + 连续两条测定     5.97s / 5.25s
保活探活               319ms
脏会话恢复             4/4 成功（每轮 ~2 秒）
```

**教训**：`probe()` 这种"同源 GET"不是无副作用的探活手段，站点若轮换 token 会污染后续提交。

### 移植 httpcat / runcode / tarot / wife（2026-12-05）

四个插件都来自 ZeroBot-Plugin，按本基座的限制做了适配：

| 插件 | 上游依赖 | 适配后的做法 |
| --- | --- | --- |
| `httpcat` | base64 图片段 | 直接发图片字节；加 UA/超时/4MB 上限；命令收紧为 `http <三位状态码>`，不再把 `https://` 链接当指令 |
| `runcode` | AnimeAPI `runoob`（实测返回 **401**，公开密钥已失效） | 改用 keyless 的 **Judge0 CE**（`ce.judge0.com`），内置 20+ 语言映射与模板；45 秒超时、输出截断 30 行/1000 字 |
| `tarot` | `GetLazyData`（md5 索引 + 大 PNG）、合并转发 | 元数据（tarots.json/formation.json，<50KB）**go:embed 内置**；图片走 `internal/zbpdata` 下载并缓存；**不支持合并转发**，多牌改为逐条发送（一次最多 3 张，正好卡在 5 次被动回复内）；发图前缩到 600px JPEG |
| `wife` | `imgfactory`、`GetLazyData` | 模糊改用已有依赖 `imaging`；数据走 `internal/zbpdata`；发图缩到 720px JPEG |

**新增 `internal/zbpdata`**：只做"下载 + 本地缓存"，**gitea 镜像优先、GitHub raw 兜底**
（实测国内到 GitHub raw 只有 25-33KB/s，1.6MB 的塔罗图必然超时；镜像 112KB/s）。
失败立即返回错误，由插件降级（tarot 发纯文字释义、wife 提示图片下载失败），
不再像 `GetLazyData` 那样卡在 md5 索引上"发了指令没反应"。

**新增 `internal/imgutil`**：发图前 `DownscaleJPEG`（塔罗 600px、老婆 720px），
体积从 1-1.6MB 降到几十 KB，弱网下发送时间大幅下降。

**实测（本机）**

```
httpcat  1.6s   返回图片消息
tarot    10.1s  文字 + 牌面图（冷启动；有缓存后 <1s）
runcode  3.0s   python 输出 42
wife     0.4s   文字 + 老婆图
```

### /管理菜单 改成按钮（2026-12-04）

群里发 `/管理菜单` 现在返回 **markdown 正文 + 内联按钮**：

```
┌─────────┬─────────┐
│ 插件列表 │ 服务列表 │
├─────────┼─────────┼─────────┤
│ 我的ID  │ 本群响应 │ 本群沉默 │
└─────────┴─────────┴─────────┘
```

带参数的操作（`/启用 x`、`/禁用 x`、`/还原 x`、`/用法 x`）仍以文字形式写在正文里。

**实现要点**

- 按钮是回调按钮（`action.type=1`），点击后平台推 `INTERACTION_CREATE`，
  `button_data = manage:<action>`；
- 回复走 **event_id 被动回复**（`nb.EventReplySegment`）——`INTERACTION_CREATE`
  是官方支持 event_id 的类型，不占 msg_id 的 5 次额度，也不消耗主动消息配额；
- **权限自己查**：按钮回调不吃 ZeroBot 的 `UserOrGrpAdmin`，所以点按后
  用 `get_group_member_info` 判 `owner/admin`（超管放行，查不到角色按"没权限"处理）；
- 内容构建器抽成纯函数（`pluginListText` / `serviceText` / `eventDiagText` /
  `mediaText` / `myIDText` / `switchText`），**文字指令与按钮共用同一份实现**，
  不会出现"按钮和指令显示不一致"；
- 私聊没有键盘（平台限制），`/管理菜单` 在私聊仍退回纯文本说明。

**用例**：`TestMenuIsButtons`（回复里必须有 keyboard + markdown）、
`TestMenuButtonReturnsContent`（点按钮能拿到插件列表，且是事件被动回复）、
`TestManageHelp`（正文仍列出带参数的命令）。
`e2e/chat` 的 harness 也补上了 markdown/键盘解析，否则 markdown 回复会被当成"没回复"。

### 修复：按钮回包 40034025（event_id 无效）（2026-12-05）

**现象**

```
WARNING [api] send_group_msg: qqapi: err_code=40034025 msg=请求参数event_id无效
```

**根因**

`InteractionHit.ID` 存的是网关 payload 的 `d.id`，对互动事件来说那是
**interaction_id**（用来 `PUT /interactions/{id}` 回应的），不是事件 id。
`send_group_msg` 的 `event_id` 要的是 **payload 最外层的 `id`**，两者不是一回事。

**修复**

1. `InteractionHit` 增加 `EventID`（= 外层 `p.ID`），`ID` 继续只用于回应按钮；
2. `/管理菜单` 的按钮回包改用 `EventID`；
3. 基座加兜底：事件被动回复被平台以 `40034025/40034026/40034027` 拒绝时，
   **清掉 event_id 再发一次普通消息**（有 msg_id 票据就走被动回复），
   不让用户"点了没反应"。

**回归用例**：`TestMenuButtonReturnsContent` 断言回包的 `event_id` 以 `EVT_` 开头
（外层事件 id），不是 `INT_`（interaction_id）。

### 修复：塔罗牌阵全部报"没有找到"（2026-12-05）

**现象**：`塔罗牌阵四要素` 回「没有找到噢~」，但下面列出的牌阵里就有 四要素。

**根因**：正则捕获组数错位。

```
^((塔罗|大阿(尔)?卡纳)|小阿(尔)?卡纳|混合)牌阵\s?(.*)$
   1    2   3   4        5   6   7        8
```

`(尔)?` 也占组号，取 `m[4]` 拿到的是**"尔"字**（空串），牌阵名永远是空 →
查表必失败。上游用的是另一套下标，直接照抄就踩了。

**修复**：牌阵改用独立正则 + 解析函数，只留两个捕获组：

```go
var formationPattern = `^(塔罗|大阿尔?卡纳|小阿尔?卡纳|混合)牌阵\s*(.*)$`
func parseFormation(raw string) (cardType, name string, ok bool)
```

**顺带修掉的两个真问题**

1. **处理器 5 秒超时被砍**：牌面图要联网下载，ZeroBot 的 handler 有最大时延，
   超时直接退出（日志 `Handler 处理达到最大时延, 退出`），用户看到的是"没反应"。
   → 解析完参数后把下载+发送放进 goroutine，handler 立刻返回。
2. **被动回复额度**：`msg_type=7`（图片）不能带 content，所以"图+文"必然拆两条；
   3 张牌就是 6 条，超过普通机器人 5 次上限。
   → 多张牌**拼成一张图**（`composeCards`）再配一条文字，无论几张都只占 2 条；
   牌阵也就能按数据定义发满（四要素 4 张、六芒星 7 张）。

**其它**：牌阵先回一句「少女祈祷中...」（下载期间有反馈）；图片下载改为并发
（串行 3 张要 30 秒+）；移除重复的牌面摘要（之前同一张牌会出现两次）。

**用例**：`TestParseFormation`（9 种写法）、`TestEveryFormationParseable`
（内置 7 组牌阵必须全部可解析）、`TestLiveTarotFormation`（联网实测四要素）。

### gif：误触发 / 文字不显示（2026-12-05）

**现象一：什么句子都能触发制图**

上游 ZeroBot-Plugin 的规则是
`^(命令词)[\s\S]*?(\[CQ:image…\]|\[CQ:at…\]|\d+)$` —— 要求消息**以目标结尾**。
移植时因为官方 API 里 @/图片是独立消息段、正则可看不见，就退化成了
`^(命令词)` **纯前缀匹配**，于是：

```
吃饭了 / 需要我帮忙吗 / 你的头像呢 / 转发了 / 滚出去 / 顶不住了
```

都会被当成制图指令。更糟的是不少绘制函数写的是 `args[0] == ""`（依赖默认文案），
而 dispatch 只传 `strings.Fields(rest)`，没参数时参数切片为空 →
**index out of range panic**。

修法：

1. 用自定义规则 `matchGifCommand`：命令词必须在文本开头，且后面**紧跟结尾或空白**
   （`你的 老婆真棒`）；带 @某人 / 图片的消息允许紧贴写法（`@某人 你的老婆真棒`）；
2. 这 8 个命令（你的/小天使/阿尼亚喜欢/我永远喜欢/永远喜欢/玩一下/像只/采访）
   的文字是**可选参数**：可以 `你的 老婆真棒`、也可以 `你的老婆真棒`，还可以只
   `@某人` 或只发图（文字走各自的默认文案）——和其它制图命令的目标用法一致；
3. dispatch 保证参数切片至少有一个元素，彻底消除 `args[0]` 越界。

**现象二：文字类命令"文字消失"**

根因不是画布透明，而是**字体拿不到**：所有文字命令都调
`file.GetLazyData(text.BoldFontFile, control.Md5File, true)`，它会去 zbpdata
下载 md5 索引再拉 `Font/regular-bold.ttf`——这条链路现在返回 **530**，于是
`你的/万能表情/采访/交个朋友` 等全部报 `status code: 530`（用户看到的是"没文字/失败"）。

修法：新增 `boldFont()`，**优先用随包字体**（data/Font 的 GlowSansSC-ExtraBold →
regular-bold → Impact → …），取不到才回落到懒加载。

**顺带**：素材源顺序按实测改为 raw.githubusercontent 优先、代理兜底
（ghproxy / gh-proxy / 旧 gitea 现在全是 530），每源重试 3 次。

**实测**：`你的 老婆真棒` 5.8s 出图（白底黑字），`吃饭了` 不触发。

**用例**：`TestGifRuleNoFalseTrigger`（11 句日常话）、`TestGifRuleMatchesRealCommands`、
`TestGifRuleWithAtTarget`、`TestLiveTextRenders`（8 个文字命令逐一渲染并统计不透明像素）、
`TestLiveGifRules`（端到端：不误触发 + 能出图）。

> **2026-12-23 权限收紧**：`/管理菜单`、`/测试模式`、`/测试菜单` 仍仅群管理员/群主/超管可用；`/功能菜单`、`/插件菜单` 可由普通群员触发，但只返回「插件列表 / 服务列表 / 我的ID」只读按钮。所有菜单按钮的 `permission.type=0` 指定「触发该菜单指令的用户本人」，按钮 data 带有触发者 UID；回调侧再次比对点击者 UID，其他人（包括其他管理员）不能代点。功能菜单的只读按钮回调放行，管理按钮回调仍要求管理员。

### 插件列表/服务列表 对普通群员开放（2026-12-06）

只读信息不再要求管理员：

| 入口 | 普通群员 | 管理员 |
| --- | --- | --- |
| `/插件列表` | ✅ | ✅ |
| `/服务列表` | ✅（本来就是公开的） | ✅ |
| `/管理菜单` | ✅（只显示只读按钮） | ✅（全部按钮） |
| 按钮：插件列表 / 服务列表 / 我的ID | ✅ | ✅ |
| 按钮：事件诊断 / 素材用量 / 本群响应 / 本群沉默 | ❌ 回「仅本群管理员可用」 | ✅ |
| `/启用` `/禁用` `/还原` `/响应` `/沉默` `/全局*` `/事件诊断` `/素材用量` `/框架自检` | ❌ | ✅ |

**实现**

- `插件列表` 去掉 `zero.UserOrGrpAdmin`，保留 `addressed`（@机器人 或开了全量消息）+ `slash`；
- `管理菜单` 也开放，但按权限裁剪：`menuKeyboard(admin)` 给普通群员只发
  「插件列表 / 服务列表 / 我的ID」三个只读按钮，正文换成 `menuMarkdownPublic()`；
- 按钮回调侧加 `publicActions`：`list/services/myid` 放行，其余仍要
  `interactionAdmin`（超管或 `get_group_member_info` 的 owner/admin）。

**用例**：`TestMenuPublicButtons`（成员能看列表、点"本群响应"被挡）、
`TestMenuPublicKeyboard`（成员菜单里没有管理按钮）、
`TestManageFullMessageWithoutAt`（成员能看列表但 `/禁用` 无效）。

### 新增 /插件菜单（面向普通群员的入口）（2026-12-06）

```
/管理菜单          管理员：全部按钮
/插件菜单          所有人：只读按钮
/功能菜单          /插件菜单 的别名
```

**为什么要分开**

- 普通群员有一条**自己的**入口，群里互传的是 `/插件菜单`，不会拿到管理员菜单；
- 管理员菜单不再被普通成员"误点"，也就不会刷出「没权限」提示；
- 普通群员如果还是发了 `/管理菜单`，**直接回只读菜单**（不是没反应）。

**只读菜单内容**

```
┌─────────┬─────────┐
│ 插件列表 │ 服务列表 │
├─────────┼─────────┤
│ 我的ID  │         │
└─────────┴─────────┘
```

正文提示也可以直接用 `/插件列表` `/服务列表` `/我的ID` 文字指令。

**权限实现**：`helpPublic` 固定用 `menuKeyboard(false)`；按钮回调侧仍是
`publicActions{list,services,myid}` 放行、其余要 `interactionAdmin`。

**用例**：`TestPublicMenuCommand`（两个别名都只给只读按钮）、
`TestMemberManageMenuFallsBackToPublic`（成员发 /管理菜单 回落到只读菜单）。

### 四个线上 bug 的调查与修复（2026-12-06）

线上反馈四个问题：runcode 报错、@ 处理出现 `&gt;`、塔罗慢、群名片读不到。
逐条查下来，都是"想当然"造成的——记在这里，避免再犯。

**1. runcode：judge0 连不上（`wsarecv 10054`）**

我把 Single point of failure 当成"应该没问题"：只挂了 Judge0 一家。
服务器侧到 `ce.judge0.com` 会被中间设备重置，从本机用 Go 直接请求也拿到 502。

修法：**多后端自动降级**，`judge0 → paiza.io（guest）`，并记住上次成功的后端
优先使用；paiza 只有它自己支持的语言才走（lua/py2/pascal 仍只走 judge0）。
两边都失败时明确回"在线运行服务都不可用"，而不是抛底层 errno。

实测：`runcode python print(6*7)` → `> 测试用户\n42`，2.8s。

**2. `&gt;` 字面出现：我们自己把 `>` 转义了**

`escapeText` 把 `& < >` 转成 HTML 实体，但**官方文本消息根本不还原实体**，
所以 runcode 的 "> 昵称" 变成了字面的 "&gt; 昵称"。

修法：`escapeText` 不再做任何转义（保留函数便于以后真要转义时改一处）。
用例 `TestTextNotHTMLEscaped`。

**3. 群名片读不到：`sender.card` 恒为空、nickname 只取 QQ 昵称**

`sender.nickname` 原本固定写 `Author.Username`，`card` 写死 `""`，
于是 `ctx.CardOrNickName()` 永远拿不到群名片，插件显示的"谁在说话"和群里不一致。

修法：`sender.nickname` 优先 `member_nickname`（没有才用 QQ 昵称），
`sender.card` 填真实群名片。用例 `TestSenderUsesMemberNickname`。

**4. 塔罗慢：每次重新解码 1.6MB PNG，且每张牌都要现下**

修法：两级缓存 —— 原始 PNG（下载一次）+ **缩小后的 JPEG**（`data/Tarot-small`，
约 40KB/张，发送时不再重复缩放）。同一张牌第二次出现时直接命中缓存。
实测 4 张牌的小图缓存共 1MB（原图 32MB）。

> 首次抽到没缓存的牌仍要下载（镜像 ~100KB/s），这段无法消除；
> 牌阵会先回「少女祈祷中...」，避免"发了没反应"。

**反思**：这四条里有三条是同一类错误 —— 拿"文档/本机单次实验"当结论，
没有按真实运行环境（服务器网络、平台消息语义、官方客户端渲染）验证：
- 单后端 = 没考虑网络可达性差异；
- 转义 = 没验证平台是否真的解析实体（写代码时"看起来对"）；
- 群名片 = 上游字段名对上了，但没检查最终塞进事件里的值；
- 塔罗 = 只优化了"首次能出图"，没算重复成本。

后续规则：**外部依赖必须有降级路径；平台语义以实测截图/抓包为准；性能问题按"重复调用"现状评估，而不是一次性演示。**

### httpcat 无反应：`@机器人` 的 at 段让锚定正则失效（2026-12-06）

**现象**：`http 404` 发了没反应。

**根因（系统性）**：基座为了兼容 ZeroBot 内核，会在群 @ 消息前**合成一个 at 段**。
于是 `ctx.MessageString()` 变成 `"[CQ:at,qq=…] http 404"`，
而 httpcat 用的是 `^http\s+(\d{3})$` 这种**锚定正则** → 永远匹配不上，
处理器根本不执行，用户看到的就是"没反应"。

同样的问题也潜伏在 `runcode`（`^runcode…`）和 `tarot`（`^抽塔罗牌…`）里，
只是那几次调用恰好在"接收全量消息"的群里（没有 at 段）才没暴露。

**修法**：新增 `internal/textutil.Plain(ctx)`，只拼接 text 段（忽略 at/image）；
httpcat / runcode / tarot 的规则全部改用自定义 Rule + `textutil.Plain` 做匹配，
不再依赖 `MessageString()`。

**同时给 httpcat 加了兜底**：http.cat 在 Cloudflare 后面，服务器侧可能整段不可达，
现在失败时用 `render.Card` 生成一张白底状态码卡（含英文短语），
绝不会"没反应"；连卡片都生成不了才回文本并带上原因。

**用例**：
- `TestRuleIgnoresLeadingAt`（带 at 段仍匹配、非指令不误判）
- `TestPortsMatchWithLeadingAt`（端到端：`<@bot> http 404`、`<@bot> runcode …` 都有响应）
- `TestLocalCardFallback`（本地卡片兜底可生成）

**教训**：这类"没反应"的 bug 不会报错，只能靠**带 @ 的端到端用例**发现；
以后所有移植插件都要在 `@机器人` 场景下过一遍。

### 开箱自检与测试隔离修复（2026-12-06）

**P0-1：`bots.yaml.example` 缩进写坏**

`media_quota: 100` 被缩进到 `data_dir` 下面，`yaml.v3` 报
`line 22: did not find expected key`。`start.bat` / `start.sh` 首次运行正是把它
复制成 `bots.yaml`——用户填完 `app_id` 仍然起不来。

修法：`media_quota` 与 `data_dir` 同级；新增 `TestExampleConfigParses`
（`internal/config_example_test.go`）把模板解析成 `[]nb.Config` 并断言第二个 bot
的 webhook / media_quota 都真的解析出来了。守卫放在 `internal` 而不是 `cmd/nanobot`：
后者会连带初始化全部插件，为校验一份模板不值得触发 control 的素材下载。

**P0-2：`-check` 永久失败（自检反被自检防重放拦下）**

`runSmoke` 用写死的时间戳 `1725442341`（2024-09-04）签名，而 2026-12-04 给
webhook 加了 ±10 分钟防重放后，回调一律返回 `stale callback`，`-check` 永远
`FAIL`。当时单测改成了当前时间，但漏了自检这条调用链。

修法：`runSmoke` 取一次 `time.Now().Unix()`，op13 的 `event_ts` 与
`X-Signature-Timestamp` 共用，保证请求形状一致。

验证：`go run ./cmd/nanobot -check` → `[check] PASS`（退出码 0）。

**教训（写进代码注释）**：改校验逻辑必须同步**所有**调用方——自检、脚本、测试
都是客户端，不是"文档"。

**P1：测试不再启动真实浏览器**

`plugin/shindan` 的 `init` 会 `go warmLoop()`，任何导入它的测试进程都会在 20 秒后
启动真实 Edge 访问 shindanmaker。实测 `go test ./e2e/ported` 会残留 16 个 msedge
进程、在包目录留下数百 MB profile（`e2e/ported/data` 399MB、
`plugin/shindan/data` 53MB）。

修法：

- `shindan.inTestBinary()` 识别 `*.test` / `*.test.exe`，测试进程默认不预热；
  需要实测预热时显式设 `NB_SHINDAN_WARM=1`（live 用例）；
- `TestWarmupFailureKeepsSessionUsable` 同类用例默认 `Skip`，同样的开关才跑；
- `.gitignore` 增加 `/e2e/*/data/`、`/plugin/*/data/`，防止残留被提交。

验证：全套 `go test ./...` 期间 msedge 进程数保持 0；`plugin/shindan` 从
25s（含一次真实浏览器尝试）降到约 2.5s。

历史残留目录不会被自动删除（里面混着下载缓存和用户数据），需要时手工清理
`e2e/*/data`、`plugin/shindan/data/shindan/profile`。

**P1：停用插件不再受 main 具名依赖限制**

`main` 以前具名导入 `plugin/shindan` 并直接调用 `shindan.CloseBrowser()`，于是
"注释一行 import = 停用插件"对 shindan 不成立（注释后编译失败）。

修法：新增 `nb.RegisterShutdown` / `nb.RunShutdown`（后进先出、只执行一次、
单钩子 panic 隔离），shindan 在 `init` 里自注册 `CloseBrowser`，main 改空白导入、
退出时只调 `nb.RunShutdown()`。用例 `TestShutdownHooksRunOnceAndIsolatePanics`。

验证：注释 `main.go` 里 shindan 的 import 后 `go build ./cmd/nanobot` 通过
（修复前是 `undefined: shindan`），恢复后再编译通过。

**本次刻意不动**：`raw_message` 语义、消息段顺序、`sender.card`、`manage` 的裸引擎。
这些是 2026-12-04 事故的边界——改 `raw_message` 曾让 `/指令` 全部失效、改
`Message[0]` 曾让引用后的指令全部失效；框架修改必须先过"插件可见契约"这一关。

**P1：`Close` 不再落在后台协程后面（测试目录竞态）**

全套 `go test ./...` 偶发 `TempDir RemoveAll cleanup: ... The directory is not empty`。
根因不是测试本身：`IDMap.loop` 收到保存请求后要 debounce 200ms 才写
`idmap.json`，`rosterLoop` 也没被等待；`Bot.Close` 关掉 stop/done 就返回，
迟到的保存把文件落进了已经"关闭"的目录。

修法：`IDMap` 增加 `loopDone`，debounce 期间看到 stop 直接退出、`Close` 等它退出
后再做最后一次 `Save`；`Bot` 用 `sync.WaitGroup` 跟踪 `rosterLoop`，`Close` 先
`bg.Wait()` 再关数据库。`Close` 因此最多多等一次 debounce（200ms），换来退出后
不再有任何落盘动作。

验证：`go test ./e2e/casino -count=5` 中 `TempDir` 错误为 0；`go test ./... -count=1`
全绿。

**已知遗留**：`e2e/casino` 的轮盘赌状态在插件内存里，同一进程跑 `-count>1`
时用例之间会串（单次 `go test` 每次新进程，不受影响）；要彻底隔离需要按用例
重置插件状态或分进程跑。

### P2/P3 修复（2026-12-06，本机实测）

**P2**

| 项 | 修法 | 验证 |
| --- | --- | --- |
| `NB_MIRROR_ONLY=0` 失效 | `internal/fastdata` 不再无条件把 `SkipOriginal` 置 true | 小程序实测：设为 0 时 `SkipOriginal=false`，默认 `true` |
| `CachedGroupMembers` 借用 `Role` 传 uid | `PersonInfo` 增加显式 `UID` 字段，`Role` 回归 owner/admin/member；成员列表兜底也返回真实角色 | `TestRosterSurvivesRestart` / `TestRosterImportsLegacyJSON` 断言 UID 与 Role |
| 多 bot 超管是并集 | ZeroBot 的 SuperUsers 是进程级单例，改不了；启动时打印提示，README 边界写明 | 多 bot 启动输出 |
| 文档漂移 | 架构图 `driver.go`→`ws.go`、被动窗口 60 分钟、测试数、Go 1.26+、manage 命令清单 | 本次提交 |

**P3**

| 项 | 修法 | 验证 |
| --- | --- | --- |
| 分页 cursor 未编码 | 成员列表/入群申请/黑名单统一 `url.QueryEscape(cursor)` | `TestMemberListCursorIsURLEncoded`（`a+b/c==` 原样到达服务端） |
| 引用旧消息时退号退错票据 | 新增 `Window.RefundTicket(msgID, seq)`，`deliver` 按实际票据退 | `TestRefundTicketRefundsQuotedTicket` |
| 去重表超 512 条整表清空 | 改为淘汰最老到 384 条，保留 10 分钟内的近期 id | `TestEventSeenEvictsOldestNotAll` |
| 裸 goroutine / 初始化 panic 带崩进程 | wallet（缓存目录、货币名读取）、score（缓存目录）、mcfish（数据解析）、manager（慢速发送）改为记日志返回 | 构建 + 全量测试 |
| runcode 无用户级限速 | 加 `Limit(ctxext.LimitByUser)`（5 次/10 秒） | 构建 + e2e |
| demo 的 `/管理帮助` 无处理器 | 改为 `/用法 echo`，demo 不再打印"no reply" | `-demo` |

**仍然保留（评估后不改）**

- `people` / `groups` 等内存表无上限：加 TTL 会删掉活跃映射（2026-12-04 已定为不改），
  长跑实例请按需监控；
- `-check` 与正常启动仍会在 init 阶段触发素材预取：`control` 的 init 早于 `main`，
  预取必须抢在它之前，挪不走；

### 本地模拟压测（2026-12-06）：三个遗留项都能在本机复现

**1. `e2e/casino -count>1` 状态串扰 —— 已修（测试夹具）**

复现：`go test ./e2e/casino -run TestRouletteFullFlow -count=2`，第二个迭代报
`创建: "本群已经有一桌在等人（1/3）"`——上一个迭代留下的局还在包级 map 里。
插件状态以 group/user openid 派生的 gid/uid 为键，而用例复用了同一批字面量
（`G_RF` / `U_RB1`）；钱包库又是进程级持久化，每日打劫上限也会跨迭代累积。

修法：`newHarness` 给每个实例生成 URL-safe 后缀，`h.gid()/h.u()/h.uid()`
统一加后缀（群和用户都隔离）；直接用 `bot.Feed` 的少数用例同步改。
验证：`go test ./e2e/casino -count=10` 78s 全绿。

**2. `people` / `groups` 无上限 —— 已量化，并修掉两个热点**

本地合成压测（fakeplatform 逐条灌事件、GC 后读 HeapAlloc）：

| 场景 | 增量 | 折算 |
| --- | --- | --- |
| 20k 个新用户（各 1 条消息） | +14.6MB | 约 0.7KB/用户 |
| 同一批用户再来 20k 条消息 | +5.1MB | 约 0.26KB/消息（10 分钟 TTL 内） |
| 另外 20k 个新用户 | +11.2MB | 约 0.57KB/用户 |
| 5k 个新群（各 1 人 1 条） | +51.7MB | 约 10.6KB/群（含 ID/花名册/窗口，GC 放大） |

压测顺带发现并修掉两个真实热点：

- `Window.byMsg` 超过 256 条后**每条消息都全表扫一遍**删过期项，且没有硬上限
  （1000 条消息 → 1000 条留存）。改为 4096 硬上限 + 超限时一次性裁到一半。
- `Bot.routes` 超过 4096 条后**每条消息都全表扫一遍**；5 分钟窗口内的快速消息
  不会过期，表持续增长 → O(n²)。本地 20k 消息压测里 `rememberRoute` 占 45% CPU。
  改为超限裁半；被裁掉的旧消息撤回/引用会得到明确的 `route expired`。

效果：同一台机器上 100k 条消息的处理时间从 **91.6s 降到 5.7s**
（0.057ms/条，约 16 倍）。

`people` / `groups` 本身仍未加淘汰：加 TTL 会误删活跃映射（2026-12-04 已定为
不改），需要按部署规模另做产品决策。

**3. init 阶段素材预取 —— 已量化（设计保留）**

用空目录 + 本机二进制实测：

| 场景 | 结果 |
| --- | --- |
| 素材已存在 | `-check` 3.07s 通过 |
| 冷启动、网络可用 | 55.15s 通过（其中两个字体分别下载 30.5s / 46.5s；bootstrap 并行预取） |
| 冷启动、网络不可用 | bootstrap 6 条 WARN 后，`zbputils/control.init` 直接 `panic`（servicepic.go:34），进程 exit 2，**连 `main` 都进不去** |

结论：预取逻辑本身有效（并行、可降级到 control 的串行下载），但**离线无法冷启动**
是第三方 init 的硬行为。建议部署机预置 `data/Font` + `data/Control`（发布包也可
带上这两个目录，约 25MB）——只要文件存在，bootstrap 和 control 都不会联网。

**顺带修复：idmap 落盘策略**

- 消息 id 只在被动窗口（最长 60 分钟）内有意义，现在**不落盘、不触发保存**；
  旧实现每条入站消息都让整份 idmap 重写（20k 条实测 178ms/次，高流量下写放大）。
- `IDMap.Save` 增加串行锁：并发 Save 会同时写 `ids.json.tmp`，Windows 上 rename
  直接失败（本地并发测试命中过）。

### 启动闪退：start.bat 里未转义的括号（2026-12-06）

**现象**：双击 `start.bat`，窗口一闪而过，没有任何文字。

**根因**：上一轮把 Go 版本提示改成了
`echo install Go 1.26+ (go.mod) or build once ...`，这行位于
`if errorlevel 1 (` 块内部；`(go.mod)` 的 `)` 会提前闭合这个块，cmd 报
`or was unexpected at this time.` 后直接退出——还没走到 `pause`，所以看起来是"秒退"。
服务器上的 `start.bat` 与本地字节一致（md5 相同），因此必然复现。

**修法**：

- 该行括号转义为 `^(go.mod^)`；
- 双击启动时先 `ping -n 2 127.0.0.1` 停约 1.5 秒，消耗掉双击的第二下（避免把 `pause` 点掉）；
- 启动/退出写入 `logs\start.log`，`pause` 改为显示提示；
- 附带：`bin\nanobot.exe` 不带参数时会自动向上找 `bots.yaml`（当前目录 → 程序目录 → 上一级）
  并把工作目录切到配置所在目录，致命错误时等待回车，不再闪退。

验证：`cmd /c start.bat -check` → `[check] PASS`；直接运行 `bin\nanobot.exe`
（父目录有 bots.yaml）能自动加载配置并启动。

### wife 回复把 `<@openid>` 原样显示（2026-12-07）

**现象**：`抽老婆` 的回复里出现字面的 `<@0123456789...>`，没有变成 @ 提醒。

**根因**：wife 用 `message.At(...)` + 文本发送，基座会把 at 段翻译成
文本消息里的旧写法 `<@openid>`。官方已标注这种写法"即将弃用、渲染不稳定"，
当前客户端会原样显示；群聊里真正可用的 @ 只有 markdown 的新标签
`<qqbot-at-user id="..." />`。

**修法**：wife 改为 `nb.MarkdownReplyTo(ctx, uid, msgText)`（markdown @）
+ 原生图片（msg_type=7）；图片下载失败的降级分支同样用 markdown。

**验证**：

- `TestMarkdownReplyToUsesNewAtFormat` 断言 markdown 内容以
  `<qqbot-at-user id="..." />` 开头；
- 本地 fakeplatform 抓包确认 wife 现在发的是
  `msg_type=2`（markdown 含新 @ 标签）+ `msg_type=7`（图片），不再出现 `<@...>`；
- `go test ./e2e/gameplay` 通过。

> 其它直接用 `message.At` 的插件（qqwife / mcfish / cybercat 等）在文本消息里
> 仍可能出现同样的字面标签，需要时可以按同一方式迁到 markdown。

### qqwife 显示“群友”：member_info 没查花名册（2026-12-07）

**现象**：群老婆/娶群友回复里写“群友 (200000000000000003)”，而
`roster.db` 里明明有该成员的 `nickname` / `card`。

**根因**：QQ 侧 `ctx.CardOrNickName` 先调 `get_group_member_info`。基座以前
只查内存 `people`（本进程收到事件时才写），进程一重启就是空的；群成员接口又
需要白名单，拿不到 → 返回空昵称 → qqwife 的 `nameOr` 退化成“群友”。
花名册 `roster.db` 里其实有数据，只是这条读取路径没接上。

**存储结构说明**：`roster.db` 是**一张表按群分区**，不是“所有群混在一起”：

```sql
CREATE TABLE roster (gid INTEGER, iid INTEGER, nickname TEXT, card TEXT, role TEXT, seen INTEGER,
                     PRIMARY KEY (gid, iid));
CREATE INDEX idx_roster_gid_seen ON roster (gid, seen DESC);
```

每行都带 `gid`，主键是 `(gid, iid)`，查询/淘汰都按 `gid` 过滤，逻辑上就是
按群分开的；不需要（也不建议）每个群建一张表，否则群数一多就是几千张表。

**修法**：新增 `Bot.CachedMember(gid, uid)`，`get_group_member_info` 优先用
花名册（按群 + 成员持久化）回答，再退回 `people`，最后才打需要白名单的接口。

**验证**：`TestMemberInfoServedFromRosterAfterRestart`——写入昵称后重启进程，
`people` 为空，`get_group_member_info` 仍能返回 `nickname=测试用户 role=admin`。

### 性能：wife 回复与基座消息处理（2026-12-07）

**wife 回复（图文一体）**：

- 基座语义：`msg_type=2`（markdown）与 `msg_type=7`（原生图片）互斥；同一条
  消息里同时带两者时，平台只渲染 markdown、图片被丢弃，`send()` 会主动拆成
  两条。所以"文字+图片同一条"必须把图片**内嵌进 markdown**。
- wife 现在：缩略图 → `/v2/media-images` 上传 → `qqbot-media://` 引用 →
  `![老婆 #wpx #hpx](qqbot-media://...)` 拼进同一条 markdown。
- 三个易错点已处理：文件名用 ASCII（`wife-image`）、alt 非空、带真实宽高
  （宽上限 640，等比）。
- 素材上传失败时回退"markdown + 原生图片"两条，保证有图。

**基座消息处理速度**（本机，`fakeplatform` + 真实 ZeroBot 引擎）：

| 路径 | 结果 |
|---|---|
| `Bot.Feed` 解析 + 合成事件（不过引擎） | 0.057 ms/条，约 1.7 万条/秒 |
| 全链路：Feed → 匹配 → 插件 → 发送 | 平均 350µs，p95 1.17ms，最大 34ms |

**关于“每个群建一张表”**：不建议。`roster` 现在是单表按群分区
（`PRIMARY KEY (gid, iid)` + `(gid, seen)` 索引），你这份库 17 个群、349 行，
最大群 111 人（每群上限 500）。单表按 `gid` 走索引查询是微秒级；改成每群一张
表会带来动态 DDL、几千张表时的 schema 膨胀、备份/迁移/跨群统计复杂化，而
可读性收益有限。若只是想在数据库工具里按群浏览，已自动为每个群建**只读视图**
`group_<gid>`（底层仍是单表存储、写入路径不变）：

```sql
CREATE VIEW "group_300000000000000001" AS
SELECT iid, nickname, card, role, seen FROM roster WHERE gid = 300000000000000001;
```

老库在下次启动时按 `SELECT DISTINCT gid` 补建视图，新群在第一次落库后自动补建。

## 问题反馈插件（plugin/feedback）

群友在群里提交问题，管理员（`bots.yaml` 的 `super_openids`，不是群管理员）处理并通知反馈人。

### 群友命令

| 命令 | 说明 |
|---|---|
| `反馈` | 返回反馈卡片（「写反馈」「我的反馈」按钮） |
| `反馈 内容` | 提交反馈（5~500 字，最多 3 张图），返回编号 `#N`；每人 60 秒 1 条、每天 10 条 |
| `反馈补充 编号 内容` | 给自己的未完结工单追加说明 |
| `我的反馈` | 查看自己最近 5 条反馈状态（问题内容只显示 24 字以内的单行摘要，超出加 `…`，不列出完整正文） |

### 管理员命令（仅 `super_openids`，私聊/群聊均可）

| 命令 | 说明 |
|---|---|
| `反馈列表 [页码]` | 未完结工单，每页 5 条（群里有上一页/下一页按钮） |
| `反馈详情 编号` | 重新调出工单卡片（群里有处理按钮；群内显示为 openid 脱敏版本且不广播附图；完整详情与附图请超管私聊机器人发送本命令查看） |
| `反馈处理 编号` | 标为处理中（不通知群友） |
| `反馈修复 编号 [说明]` | 标为已修复并通知群友（不写说明时用默认文案） |
| `反馈关闭 编号 原因` | 不处理并通知群友 |
| `反馈追问 编号 问题` | 请群友补充信息并通知 |
| `设置反馈收集群` | 在目标群内发送：把当前群设为反馈工单收集群；之后各群新反馈汇总成带管理按钮的工单卡片发到该群（不再私聊超管）；收集群发送失败时自动回退私聊通知 |
| `设置反馈收集群 查看` | 查看当前反馈工单收集群配置（私聊不带参数发送也等同查看） |
| `设置反馈收集群 关闭` | 清除收集群，恢复新反馈私聊通知 `super_openids` |

### 数据与通知

- 数据库 `data/feedback/feedback.db`，表 `feedback`（工单）、`notice`（待发通知）与 `setting`（`app_id / collect_group_openid` 工单收集群配置，按机器人 app_id 持久化）；
  存原始 `app_id / group_openid / user_openid`，编号用 `InsertUnique` 加锁分配。
- 图片提交时立即下载到 `data/feedback/images/`，避免附件 rkey 过期。
- 群友通知用 markdown 且 `<qqbot-at-user>` 只 @ 反馈人；用户输入中的 `<` 会替换为全角 `＜`，防止注入 `@全体`。
- 通知优先借用群里最近的被动消息窗口；失败则留在 `notice` 队列，下次该群有新消息时等 3 秒自动合并补发（每次最多 5 条，持久化后重启仍有效）。
- 内容审核拦截时退回「`**反馈 #N 状态**`」精简通知；机器人已不在群（40034101）或仍失败的会通知管理员。
- 新反馈默认私聊通知每位 `super_openids`（需管理员已加机器人好友），私聊失败不影响提交；配置了「反馈收集群」后，新反馈改为发送带管理按钮的工单卡片到该群，处理/修复/追问/关闭仍可用，反馈人通知仍回到其原提交群。
- 反馈人发送 `反馈补充 编号 内容` 成功后，除回执本人外，系统会向反馈收集群发送「反馈 #N 收到补充信息」卡片（带管理按钮、openid 脱敏、补充正文清洗防 @全体）；未配置收集群或收集群发送失败时，自动回退私聊通知所有 `super_openids`。
- 工单按钮：`处理中`/`已修复` 回调按钮；`修复并说明`/`不处理`/`追问` 指令按钮（`action.type=2` 填入输入框）；按钮数据格式 `fb:动作:编号`，回调从当次事件 `RawEvent` 读取，避免并发点击串单；`outer_event_id` 由基座互动事件提供。
- 按钮权限：
  - 群友卡片「写反馈」「我的反馈」使用 `permission.type=0` + 触发者本人 openid；取不到 openid 时 fail-closed 为仅管理者，不会回退成所有人可点；`fb:mine` 回调只按点击者本人 openid 查询，不返回他人数据。
  - 管理员工单按钮、列表翻页按钮统一使用 `permission.type=0` + `bot.SuperOpenIDs()` 白名单（去空去重）；QQ 桌面/安卓端在非超管点击时由客户端直接提示「无权限操作」，不会产生 `INTERACTION_CREATE`；超管点击正常。未配置 `super_openids` 时退回 `type=2`，仍由服务端的 `zero.SuperUserPermission` 拒绝非超管。文本命令与回调分支都保留服务端超管校验，旧客户端/伪造回调同样无法越权。
  - 基座新增同步 ACK 决策钩子 `nb.RegisterInteractionAckHook`：反馈插件在事件 emit 前对 `fb:` 管理按钮的非超管点击决定 `InteractionNoPerm(4)`，基座直接回应该 code、不再安排延迟 120ms 的自动 `code=0`，避免普通成员看到假「操作成功」。
- 隐私展示：`我的反馈` 文本指令与 `fb:mine` 按钮统一调用 `feedbackSummary`，折叠换行/空白并截断为最多 24 字摘要（超出加 `…`），不输出完整反馈正文；群内（包括反馈收集群）的工单卡片把用户/群/处理人 openid 脱敏（只保留首尾少量字符），完整原始 openid 只在私聊超管详情中显示；群内 `反馈详情` 不再直接发送附图，收集群卡片也使用脱敏版本并提示超管私聊查看完整详情。
