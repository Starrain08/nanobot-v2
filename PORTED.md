# 移植验证：4 个 ZeroBot 插件原样跑在官方 API 上

> 目标不是"写几个 demo 插件"，而是**把真实插件源码整份拷过来、一行不改**，看基座能不能扛住。
> 结论：4 个插件 0 行修改、25 个测试全绿，但过程中踩到 3 个真实的生态集成问题（见 §3）。

## 1. 移植清单

| 插件 | 来源 | 改动 | 覆盖到的基座能力 |
|---|---|---|---|
| `choose` 选择困难症 | `FloatTech/ZeroBot-Plugin/plugin/choose` | **0 行** | `control.AutoRegister`、`OnPrefix`、`ctx.State["args"]`、`Sender.NickName`、`SendChain(Text)` |
| `chrev` 英文字符翻转 | `plugin/chrev`（含 `map.go`） | **0 行** | `OnRegex`、`ctx.State["regex_matched"]`、自定义字符表 |
| `base16384` 加解密 | `plugin/base16384` | **0 行** | 同一引擎多 Matcher、多正则组、第三方库（`fumiama/go-base16384` + `floatbox/crypto`） |
| `breakrepeat` 打断复读 | `plugin/breakrepeat` | **0 行** | `engine.On("message/group")` 类型化匹配、`OnlyGroup`、`HasPicture`、`syncx.Map` 状态、`SetBlock(false)` 不阻塞后续 |

外加基座自带的 `plugin/echo`（同样只写 ZeroBot API）作为基线。

多插件并存也验证了：4 个 `control.AutoRegister` 按 10/20/30/40 的优先级注册，互不干扰。

## 2. 依赖对齐

要让这些插件编译，基座必须站在**当前生态的版本组合**上：

```go
require (
    github.com/wdvxdr1123/ZeroBot  v1.8.3-0.20260407110317-d207de3b6c79
    github.com/FloatTech/zbputils  v1.7.2-0.20260510095247-3e9f8cf88d2d
    github.com/FloatTech/zbpctrl   v1.7.1
)
```

这正好是 `ZeroBot-Plugin` 自己 `go.mod` 里的组合——选错任一版本都会炸（§3.1）。

## 3. 踩到的三个坑（都是真问题，不是配置失误）

### 3.1 `zbputils v1.7.1` 与 `ZeroBot v1.8.2` 不兼容

```
..\zbputils@v1.7.1\ctxext\message.go:71:59: undefined: message.MessageSegment
```

`zbputils v1.7.1`（2023 年的最新 tag）用的是 `message.MessageSegment`，这个类型在 ZeroBot v1.8.x
的 message 重构中被删掉了。**只按 tag 取"最新版"会直接编译失败**，必须跟 pseudo-version。

> 结论：Go 生态里 tag 不等于"最新可用"，`go get module@latest` 对这套库是陷阱。

### 3.2 sqlite 驱动名冲突

```
panic: sql: unknown driver "sqlite3" (forgotten import?)
    zbpctrl.NewManager -> control.init()
```

`FloatTech/sqlite` 里写死了 `DriverName = "sqlite3"`，但它 `import _ "modernc.org/sqlite"`——后者注册的名字是
`"sqlite"`。上游靠 `replace` 解决：

```go
replace modernc.org/sqlite => github.com/fumiama/sqlite3 v1.29.10-simp
replace modernc.org/libc    => github.com/fumiama/libc v0.0.0-20240530081950-6f6d8586b5c5
```

不带这两条 replace，任何加载 `zbputils/control` 的进程都会在 `init()` 阶段 panic。

### 3.3 全新数据库下 `control` 默认"沉默"

修好驱动后，插件注册正常、事件也收到了，但**一条回复都不发**：

```
[bot] [1] 收到群(...)消息 测试用户 : 选择 可口可乐还是百事可乐
（没有后续）
```

定位到 `zbpctrl/response.go`：

```go
func (manager *Manager[CTX]) CanResponse(gid int64) bool {
    ...
    err := manager.D.Find("__resp", &rsp, "where gid = 0")
    if err == nil && rsp.Extra != "-" { return true }
    err = manager.D.Find("__resp", &rsp, "where gid = ?", gid)
    if err != nil { return false }   // ← 查不到就直接 false
    ...
}
```

新库里没有任何 `__resp` 行 → `CanResponse` 返回 false → `Control.Handler` 返回 false → 所有
`control` 管理的插件都不响应。官方部署里这一行通常是管理员发过一次「响应」才写进去的。

**基座的处理**：在插件聚合包的 `init()` 里开一次全局响应：

```go
func init() { _ = control.Response(0) }   // gid=0 表示所有群
```

理由：装完就哑的机器人是坏默认值；单个群仍然可以用 manager 插件「沉默」掉。

> 如果是纯 OneBot 部署，这个坑不存在（ZeroBot-Plugin 自带 `data/control.db`）。
> 官方 API 部署是全新环境，所以必须显式处理。

### 3.4（工具链）Windows 下 `-o bin/nanobot` 实际产出 `bin/nanobot.exe`

排查移植测试时被这个坑了十分钟：改了 `cmd/nanobot/main.go`、`go build -o bin/nanobot` 成功、跑 `bin/nanobot`
却始终是旧行为。原因是 **Go 在 Windows 上给无扩展名的 `-o` 自动补 `.exe`**，脚本执行的
无扩展名文件是上一次留下的旧二进制。

修法：`start.sh` 检测到 `MINGW/MSYS/CYGWIN` 时把 `BIN` 改成 `bin/nanobot.exe`；`start.bat` 本来就用 `.exe`。

```bash
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) BIN="bin/nanobot.exe" ;;
esac
```

## 4. 测试

`e2e/ported/` 用一个真实 ZeroBot 引擎 + 假平台，逐个驱动插件并断言平台收到的 body：

| 测试 | 断言 |
|---|---|
| `TestPortedChoose` | 回复含「你最终会选」、选项列表带序号；`msg_id=MSG_1`、`msg_seq=1` |
| `TestPortedChrev` | `翻转 abc` → `ɔqɐ`（插件把字符映射成翻转字形，不是简单的 `cba`） |
| `TestPortedBase16384` | `加密 test` 返回非空且不含「失败」 |
| `TestPortedBreakRepeat` | 连发 5 次相同消息，第 5 次触发，前 4 次不触发 |
| `TestPassiveWindowAcrossPlugins` | 三条不同消息各自 `msg_seq=1`，说明窗口按 `msg_id` 正确重置 |
| `TestEchoBaseline` | 纯 zero 插件基线仍然可用（排除 harness 问题） |

```bash
./start.sh test          # 25 个测试
go test ./e2e/ported/ -v # 只看移植验证
```

## 5. 再加一个插件的成本

1. `cp -r ZeroBot-Plugin/plugin/<name> nanobot-v2/plugin/<name>`
2. 在 `plugin/plugins.go` 加一行 blank import
3. 如果插件用 `GetLazyData`，运行时会从 `gitea.seku.su` 下载数据（`floatbox/file` 负责缓存）

真实成本不在代码，而在**数据依赖**：`poker`/`hyaku`/`omikuji` 这类插件的资源要联网拉取。
机器人本来就要求联网，所以这些资源不预置也能工作，只是首次使用会多一次下载
（本仓用 `internal/prefetch` 的多镜像竞速把这段等待压到最低）。

## 6. 与"移植评估"文档的对照

[官方接口清单与插件迁移评估.md](../官方接口清单与插件迁移评估.md) §5 给的判定是"93 个直接可用"。
本次实测印证了这一点，但补充两条运行期前提：

| 判定 | 实测结论 |
|---|---|
| "直接可用" | ✅ 成立（0 行改动），但前提是**版本组合对齐** + **sqlite replace** + **开响应开关** |
| "无需改动" | ⚠️ 严格说是"无需改插件源码"，基座侧要承担 3 个集成修正 |
| 依赖 `GetLazyData` | 本次刻意避开——这类插件的可用性取决于数据源，不是基座能力 |

*最后更新：2026-11-12*

## 与上游源码的唯一差异：优先级依赖

ZeroBot-Plugin 用 `abineundo` 包（在 main.go 里第一个导入）设定插件优先级。Go 的包初始化
按**导入路径的字母序**进行，`plugin/prio` 排在 `plugin/choose` 之后，因此把 prio 放在
`plugin/plugins.go` 的导入表首位并**不会**让它先执行——实测日志里 `LoadCustomPriority`
始终晚于所有 `AutoRegister`，优先级表等于没生效。

解决办法是让每个托管插件**直接依赖** prio，靠依赖图保证顺序：

```go
import (
    "github.com/FloatTech/zbputils/control"

    _ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)
```

因此 4 个移植插件各多了一行空导入，其余代码与上游逐字一致。

## 2026-11-14 追加：score（签到）与 wallet（钱包）

| 项目 | 上游 | 适配后 |
|---|---|---|
| 存储 | `jinzhu/gorm` + `mattn/go-sqlite3`（cgo） | `FloatTech/sqlite`（纯 Go，和基座同一驱动） |
| 表结构 | `score(uid,score)`、`sign_in(uid,count,updated_at)` | 列名不变；`updated_at` 改存 Unix 秒 |
| 签到卡片版本号 | 依赖 ZBP 内部的 `kanban/banner` 包 | 本地常量 `bannerVersion` |
| 签到背景 | 假设 pic.re 返回 jpeg/png | 增加 webp→png 转换（pic.re 现在返回 `image/webp`） |
| 命令前缀 | ZBP 默认无前缀 | 基座在事件层剥 `/`，两种写法都能命中 |

细节与原因：

- **gorm → FloatTech/sqlite**：`mattn/go-sqlite3` 需要 cgo，基座用的是纯 Go 的
  `modernc.org/sqlite`（fumiama 分支），不能混用。改写了 `model.go`，方法签名保持不变，
  `sign_in.go` 只改了 `si.UpdatedAt.Format(...)` → `si.day()`。
- **`InsertUnique` 不是 upsert**：它底层是普通 `INSERT`，主键冲突直接报错
  （`UNIQUE constraint failed: sign_in.uid`）。改成 SQLite 的
  `INSERT ... ON CONFLICT(uid) DO UPDATE`，行为对齐上游的 `FirstOrCreate`。
- **`time.Time` 不能直接当列**：FloatTech/sqlite 不编解码 `time.Time`，写进去能成功、
  读出来是零值，导致"跨天"判断错误、同一天可以重复签到。列为 `int64`（Unix 秒）。
- **pic.re 返回 webp**：`fio.LoadImage` 不认，签到卡直接报 `image: unknown format`。
  落盘前用 `golang.org/x/image/webp` 转 PNG。
- **首次签到会下载字体**：`zbputils/img/text` 缺字体时会从镜像拉约 11MB，
  这期间命令看起来"没反应"。属上游行为，跑一次后走缓存。

回归测试：`e2e/gameplay`（余额查询、签到发币、同日重复签到拦截）。

## 2026-11-17 补记（误删后从旧快照恢复，本节为重写）

> 说明：本文件 2026-11-17 的追加内容在一次打包脚本误操作中被删除，旧快照只到 11-14。
> 这里按当天实际改动重写一遍，结论均已在代码与测试里落实。

### qqwife（娶群友）

| 项目 | 适配内容 |
|---|---|
| 头像 | 事件里的 `author.avatar` / `mentions[].avatar` 全量入缓存；缺失时回退 `https://thirdqq.qlogo.cn/qqapp/{appid}/{openid}/{size}` |
| 全量消息开关 | `GROUP_MSG_RECEIVE` / `GROUP_MSG_REJECT` 即「接收所有消息」开关，写入 `Caps.recvAll`；不再误当作「主动消息授权」 |
| 前置能力检查 | 命令由插件声明 `guard.RequireFullMemberList(\`^娶群友\s*$\`)`；无成员列表权限且全量消息未确认开启时拦截并提示 |
| 抽到自己 | 上游 1/10 落空（`呜...没娶到`）是产品设计，保留，不当作 bug |

### mcfish（钓鱼）

| 项目 | 上游 | 适配后 |
|---|---|---|
| 单日上限 | `FishLimit = 50` | **1000** |
| 数据获取 | `init()` 里 `GetLazyData` 拉 `articlesInfo.json`，失败直接 `panic` | 仍走上游 `GetLazyData`（联机更新）；失败改为记日志 + 首次使用时重试，**不 panic**（一个数据文件不该拖垮整个进程） |

`loadArticles` 可安全重试：每次先清空 `poleList / thingList / probabilities` 再重建，避免重复追加。

### xiaotu（抽取今日小土）

| 项目 | 上游 | 适配后 |
|---|---|---|
| 图片素材 | 用户自行放 `data/xiaotu/` | 50 张图 + `namedata.json` 随插件 `go:embed`，运行期**只补缺失文件**、不覆盖已有内容 |
| 回复格式 | 纯文本 + 图片 | **单条 markdown 内嵌图片**：`![小土 #800px #600px](qqbot-media://...)` |

### 素材库配额（P2 主动 / P1 兜底 / P3 观测）

平台限制：单机器人 100 张有效图片，超限时 `prepare/complete` 返回 **40035007**，图片按「最后一次被引用 + 90 天」滑动过期。

| 层 | 行为 |
|---|---|
| P2 主动 | 用量到 85% → 按 `expires_at` 升序（最久未用）淘汰到 70% |
| P1 兜底 | 撞 `40035007` → 强制淘汰到 60% → 重试一次；仍失败返回 `ErrMediaQuota` |
| P3 观测 | `/素材用量` + `MediaUsage()` + 淘汰日志 |

**不做本地持久化索引**：调研了 NoneBot / AstrBot / LangBot / 腾讯 dsh-qqbot / openclaw-qqbot / botpy，**没有任何框架使用 `qqbot-media://` 素材库**，不存在「素材持久化」的先例；状态一律以平台为准。

### Markdown 与 @ 的两个结论

1. **markdown 内嵌图片不支持 base64**：官方只认公网 URL（平台转存）与 `qqbot-media://`（素材管理上传）。腾讯 `openclaw-qqbot` 也是「HTTP URL 内嵌 / Base64 走富媒体上传」。
2. **真 @ 只在 markdown 里生效**：官方《文本交互》新格式 `<qqbot-at-user id="member_openid" />`，旧写法 `<@userid>` 标注「即将弃用」；群聊文本消息只支持 `<qqbot-at-everyone />`（需管理员、每天 1 次）。
   - `nb.MarkdownReply`：用户 @ 了机器人才补 @；全量消息模式不 @。
   - `nb.MarkdownReplyTo`：**强制** @ 指定用户（钱包这类「必须说清在回谁」的场景）。

### mcfish 数据新鲜度说明（2026-11-18）

`articlesInfo.json` 的加载时机从 `init()` 挪到首次使用后，**新鲜度并没有变差**——上游也只在进程启动时取一次。真正影响"能不能更新"的是 `GetLazyData` 的第二个参数：

| 参数 | 文件已存在且 md5 不匹配时 |
|---|---|
| `false`（上游） | 只打 warn，**不重新下载** → 数据仓库更新后老文件永远不换 |
| `true`（本仓） | 校验到变化就重新下载 |

所以现在每个进程**首次使用**钓鱼指令时会比对一次 md5，有更新就替换；没有变化则零开销。
没有做成"每条指令都校验"或"定时刷新"：那需要在 5 个文件里给共享的
`probabilities / priceList / thingList …` 加读写锁，改动面大且收益有限。

## 2026-11-18 群管插件改为上游原版

原先 `plugin/manager` 是本仓自研的精简版（封禁/解封/管理帮助），现整体替换为
ZeroBot-Plugin 的 `plugin/manager`（831 行 + `timer` 子包）：

| 能力 | 实现 | 官方 API 状态 |
|---|---|---|
| 我要自闭 / 禅定 / 解除禁言 / 全员禁言 | `set_group_ban` / `set_group_whole_ban` | 单人禁言走 `restrict_chat_setting`；**全员禁言不支持** |
| 踢出群聊 | `set_group_kick` | 群成员批量移除 ✅ |
| 撤回 | `delete_msg` | ✅ |
| 私聊转发 | `send_private_msg` | ✅ |
| 定时提醒（在…提醒大家 / 列出所有提醒） | 纯本地 DB | ✅ |
| 入群欢迎 & 告别语、精华、翻牌、赞我 | 部分依赖上述缺失接口 | 视命令而定 |

官方没有实现的能力（升为管理/取消管理、修改名片、修改头衔、申请头衔、全员禁言、
群聊转发、赞我、群签到、回应表情、精华三连、入群验证/gist 审批、退出群聊）**已从插件里删除**，
帮助文本同步清理；`internal/caller.go` 对残留调用仍返回
`1403 官方 API 不支持该操作`，不会静默卡住。

### 踢人：官方只有「批量移除」

公开文档里移除群成员只有一个接口：

```
POST /v2/groups/{group_openid}/batch_remove_members   # 单次最多 20 个 openid，30 QPM
```

`lc-cn/qq-official-bot`、`xueelf/chobits` 两个第三方 SDK 也都只封装了这一个；
官方 SDK botpy 目前还没有群成员移除能力。所以「踢出群聊@某人」按**单个 openid**
调用该接口（语义上是单人踢出），并把权限类错误翻译成人话：

| 错误码 | 含义 | 处理 |
|---|---|---|
| 40103011 | 机器人已关闭「移除群成员」 | 去 WEB 管理端打开机器人开关 |
| 40103012 | 群主关闭了「移除群成员」 | 请群主打开权限 |

响应体是 `{"remove_members_result":"success"}`；chobits 提到还有一个文档未收录的
`add_to_member_blacklist_fail_openids` 字段（实测返回空数组）。

`plugin/prio` 的 `controlServices` 增加了 `manager`（它现在走 `control.AutoRegister`），
优先级位于高优先级区第一个（30）。
