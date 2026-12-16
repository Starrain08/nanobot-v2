# 数据库能力审计

> 目的：确认 ZeroBot 插件的数据层（sqlite）在基座里能正常工作，并列出移植更多插件前需要决策的问题。
> 状态：**审计已完成，未改动任何数据库行为**，等你确认后再决定是否调整。

---

## 一、结论

**能用**，证据如下：

| 验证项 | 结果 |
|---|---|
| cybercat 首次指令建库 | ✅ `data/cybercat/catdata.db`，12288 字节 |
| cybercat 查询 | ✅ `猫猫状态` 返回「还没有属于你的主子」，无 `[ERROR]` |
| zbpctrl 状态持久化 | ✅ `data/control/plugins.db`，102400 字节；启用/禁用/封禁跨进程保持 |
| wallet（AnimeAPI） | ✅ `data/wallet/wallet.db`，12288 字节 |

但有 **6 个风险点**，其中 3 个会在「多实例」或「换目录启动」时咬人。

---

## 二、数据栈

```
FloatTech/sqlite v1.7.2
  └─ database/sql + driver "sqlite3"
       └─ modernc.org/sqlite  ──replace──▶ github.com/fumiama/sqlite3 v1.29.10-simp
       └─ modernc.org/libc    ──replace──▶ github.com/fumiama/libc v0.0.0-20240530081950
```

两条 `replace` 必须保留，否则运行时报 `sql: unknown driver "sqlite3"`（移植初期踩过）。

打开方式（`sqlite.go`）：

```go
database, err := sql.Open(DriverName, db.dbpath)   // 裸开，没有 busy_timeout / WAL
```

---

## 三、数据文件清单（实测）

| 文件 | 大小 | 谁创建 | 创建时机 |
|---|---|---|---|
| `data/control/plugins.db` | 102400 | zbpctrl | 包初始化 |
| `data/wallet/wallet.db` | 12288 | AnimeAPI/wallet | **导入即创建**（进程启动，未执行任何指令） |
| `data/cybercat/catdata.db` | 12288 | cybercat | **首次指令**（`DoOnceOnSuccess` 懒加载） |
| `data/zbp/*.db` | — | 未指定 `PrivateDataFolder` 的插件 | 首次使用 |

实测：执行 `nanobot -fontcheck`（一个只读诊断命令）就会生成 `data/wallet/wallet.db`。

---

## 四、路径模型

```go
// floatbox/file/dir_win.go
var BOTPATH = Pwd()          // = os.Getwd()，进程启动时的当前目录
```

- 插件全部用**相对路径** `data/...`；
- `control.Register` 在 init 时 `MkdirAll("data/<service>")`；
- 基座的 `cfg.DataDir`（配置里的 `data_dir: data/bot0`）**只用于 idmap 与路由**，和插件数据库无关。

---

## 五、风险点

### 1. 数据目录跟着 cwd 走
换一个目录启动，就会在那边新建一套空数据，看起来像"数据丢了"。
**现状缓解**：`start.bat` / `start.sh` 都 `cd` 到脚本所在目录。

### 2. 多实例共享 `data/`（最需要决策）
同一台机器跑两个 bot，会共享：

- `data/control/plugins.db` → A 机器人的群启停/封禁设置会作用到 B；
- `data/wallet/wallet.db` → 钱包共用；
- `data/<service>/` → 插件数据共用。

`data_dir: data/bot0` 帮不上忙，它只管 idmap。
**这是上游 ZBP 的模型**，不是基座引入的，但基座支持多 bot 配置，所以问题更明显。

### 3. 没有并发保护
`sql.Open` 未设置 `busy_timeout`，也未开 WAL。两个进程同时写 → `database is locked`。

### 4. 目录被删后不会自愈
`control.Register` 只在 init 创建目录。运行中若删除 `data/cybercat/`，插件会报：

```
[ERROR]:unable to open database file: out of memory (14)
```

（我写测试时误删目录踩到过；错误文案是 sqlite 的固定歧义，14 = `SQLITE_CANTOPEN`，与内存无关。）

### 5. 测试污染源码树
每个测试包目录都生成自己的 `data/`（`e2e/manage/data`、`plugin/manage/data`…）。当前 `.gitignore` 只忽略根目录 `/data/`。

### 6. 备份面
`data/` 必须整体备份：control（开关/封禁）、wallet（余额）、各插件库、以及基座自己的 idmap。

---

## 六、可选方案（等你选）

| 方案 | 做法 | 代价 |
|---|---|---|
| **A. 保持上游模型**（推荐现状） | 相对 cwd、单实例；文档写清 + 脚本固定 cwd | 多实例不安全 |
| B. 每 bot 独立数据根 | 需要把 `data/` 改成按 bot 注入绝对路径 | 要改所有插件，等于放弃兼容 |
| C. 只隔离 control/wallet | fork 上游或用 `replace` 打补丁 | 维护成本 |
| D. 加并发保护 | DSN 追加 `?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)` | 需确认 fumiama 驱动支持 DSN 参数 |

我的建议：**先用 A，并补两条低成本加固**——
1. `.gitignore` 增加 `**/data/`（测试产物不再污染）；
2. 启动时打印数据根目录（`data 目录: <cwd>/data`），部署时一眼能看出用错了目录。

如果确定要多机器人共用一个进程/一台机，再上 C+D。

---

## 七、实测：用真实 ZeroBot-Plugin 备份验证（2026-11-13）

用 `桌面整理/备份/ZeroBot-Plugin-master.7z` 里的 `data/cybercat/catdata.db`（1.56 MB，2025-05）做实测：

```bash
CYBERCAT_LEGACY_DB=/path/to/catdata.db go test ./e2e/cybercat -run Legacy -v
```

结果：

| 检查项 | 结果 |
|---|---|
| 文件能被 `FloatTech/sqlite` 打开 | ✅ 无报错 |
| 表结构与新库一致 | ✅ 173 张表，`group<QQ号>` + `User/Name/Type/Satiety/...` 11 列 |
| 插件能否读到旧数据 | ❌ 回复「还没有属于你的主子」 |
| 旧数据是否被破坏 | ✅ 173 张表原样保留，另建了一张 `group<新哈希id>` |

**原因**：旧库的表名是 `group<QQ群号>`，主键是 `QQ号`；基座的 id 是
`crc64(kind+openid)` 得到的 int64，两者没有任何对应关系。

**结论**：数据格式完全兼容，但**旧数据不可寻址**。想让老用户继续用原来的猫，
必须先建立 `QQ ↔ openid` 的映射，而官方平台不提供 QQ 号 —— 只能由用户手工提供。

可选做法（未实现，等你决定）：

1. `legacy_ids` 配置：填 `openid → 旧数字 id`，基座在 idmap 里预置该映射，
   命中时直接用旧 id（等于让新 id 空间兼容旧数据）；
2. 一次性迁移脚本：按映射把表名 `group<QQ>` 改成 `group<新id>`、列 `User` 改写；
3. 不迁移，老数据只作留档。

## 八、复验方法

```bash
go test ./e2e/cybercat -v          # 断言回复 + 数据库文件生成
./start.bat -check                 # 跑完后检查 data/ 下的文件
```

手动：删除 `data/cybercat/catdata.db`，在群里发 `猫猫状态`，应重新建库并回复。
