package nb

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/crc64"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/logx"
)

// Config is the runtime configuration of one bot instance.
type Config struct {
	AppID      string   `yaml:"app_id" json:"app_id"`
	Secret     string   `yaml:"secret" json:"secret"`
	BaseURL    string   `yaml:"base_url" json:"base_url"`
	Intents    int      `yaml:"intents" json:"intents"`
	ShardIndex int      `yaml:"shard_index" json:"shard_index"`
	ShardCount int      `yaml:"shard_count" json:"shard_count"`
	NickName   []string `yaml:"nick_name" json:"nick_name"`
	// SuperOpenIDs lists bot owners by platform openid. One bot sees the same
	// openid for a person in every group and in private chat, so a single entry
	// covers all scenes.
	SuperOpenIDs []string `yaml:"super_openids" json:"super_openids"`
	// SuperUsers accepts already-hashed numeric ids, for advanced setups.
	SuperUsers []int64 `yaml:"super_users" json:"super_users"`

	// MediaQuota 是素材库（qqbot-media:// 图片）上限，默认 100。
	MediaQuota int `yaml:"media_quota" json:"media_quota"`

	DataDir string         `yaml:"data_dir" json:"data_dir"`
	Debug   bool           `yaml:"debug" json:"debug"`
	Webhook *WebhookConfig `yaml:"webhook" json:"webhook"`
	// Transport is "ws" (default) or "webhook".
	Transport string `yaml:"transport" json:"transport"`
}

// WebhookConfig configures the HTTP callback listener.
type WebhookConfig struct {
	Addr string `yaml:"addr" json:"addr"`
	Path string `yaml:"path" json:"path"`
	// SkipVerify disables the X-Signature-Ed25519 check. Only for local
	// testing against a hand-rolled callback sender.
	SkipVerify bool `yaml:"skip_verify" json:"skip_verify"`
}

// Bot wires the official API client, the id map and the passive-reply window.
type Bot struct {
	cfg Config
	log *logx.Logger
	// intents 用原子量：ws 重连协程会按平台反馈降级（关掉群成员位），
	// 而 Telemetry()/自检 会在插件协程里读同一份配置。
	intents atomic.Int64
	api     *Client
	token   *TokenManager
	ids     *IDMap
	win     *Window
	caps    *Caps

	// 互动事件（按钮回调）：回应去重 + 每群最近一次的 interaction_id
	iacts        *interactionAcks
	imu          sync.Mutex
	interactions map[int64]string
	ihits        map[int64]InteractionHit
	lastEvents   map[int64]eventRef
	trace        *eventTraceRing
	evseq        map[string]eventSeq  // event_id → 已用掉的被动回复序号（带时间戳，可淘汰）
	seenEv       map[string]time.Time // 已处理过的事件 id（去重网关重放）

	people      sync.Map     // uid → PersonInfo
	userOpenIDs sync.Map     // uid → 单聊 openid（好友信息接口要用）
	roster      sync.Map     // gid → *groupRoster
	memberCap   sync.Map     // gid → memberListCap
	stateProbe  sync.Map     // gid → time.Time（上次 bot_state 探测失败时间）
	recent      sync.Map     // gid → *recentGroup（最近消息索引：REFIDX ↔ 消息 ID）
	rosterPath  string       // 旧版 roster.json，仅用于一次性导入
	rosterDB    *rosterStore // SQLite 存储（nil 时退化为纯内存）
	rosterMu    sync.Mutex
	rosterDirty map[int64]map[int64]rosterEntry // 待落盘的花名册条目
	uploader    Uploader

	selfID int64
	nickMu sync.RWMutex
	nick   string

	events    chan []byte
	done      chan struct{}
	closeOnce sync.Once
	// bg 跟踪后台持久化协程；Close 要等它们退出再关库/关文件，否则迟到的一次
	// flush 会落在 Close 返回之后（测试里表现为 t.TempDir 清理时目录非空）。
	bg sync.WaitGroup

	routesMu sync.RWMutex
	routes   map[int64]route

	groupsMu sync.RWMutex
	groups   map[int64]string // iid -> group_openid

	mediaMu sync.RWMutex
	media   map[string]mediaEntry

	mediaImgMu    sync.RWMutex
	mediaImages   map[string]mediaImageEntry
	mediaInflight map[string]*mediaUploadCall

	createdAt time.Time

	// 运行期计数器，供 /自检 看"到底有没有收到事件、发没发出去"。
	evCount   atomic.Int64
	evByType  sync.Map // string -> *atomic.Int64
	sendOK    atomic.Int64
	sendFail  atomic.Int64
	lastEvent atomic.Value // string，最近一条事件类型

	// 素材库用量（-1 表示尚未校准）
	mediaTotal     atomic.Int64
	mediaSweepMu   sync.Mutex // 串行化清理，避免并发上传时重复删除
	mediaRefreshed atomic.Int64
	mediaEvicted   atomic.Int64

	// hook lets tests (and the demo platform) observe synthesized events.
	hook func([]byte)

	// webhookSrv is stopped by Close so a caller that used StartWebhook
	// directly does not leak a listener.
	webhookSrv *http.Server
}

type route struct {
	Scene  Scene
	Target string
	Expire time.Time
}

// mediaEntry caches an uploaded file_info until its platform TTL expires.
type mediaEntry struct {
	FileInfo string
	Expire   time.Time
}

// New builds a bot instance.
func New(cfg Config) (*Bot, error) {
	if cfg.AppID == "" || cfg.Secret == "" {
		return nil, fmt.Errorf("app_id and secret are required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.Intents == 0 {
		cfg.Intents = IntentGuilds | IntentGuildMembers | IntentPublicGuildMsg |
			IntentDirectMessage | IntentGroupMember | IntentGroupAndC2C |
			IntentInteraction | IntentMessageAudit
	} else if cfg.Intents&IntentGroupMember == 0 {
		// 用户在 bots.yaml 里手写了 intents，但漏了群成员事件：
		// 入群/退群/入群申请全靠这一位，缺了就是"日志里什么都没有"。
		// 这里补上；万一平台没授权，ws 层会自动退掉这一位再连。
		cfg.Intents |= IntentGroupMember
	}
	if cfg.ShardCount <= 0 {
		cfg.ShardCount = 1
	}
	log := logx.New(cfg.Debug)

	dir := cfg.DataDir
	if dir == "" {
		dir = "data"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ids, err := OpenIDMap(filepath.Join(dir, "idmap.json"))
	if err != nil {
		return nil, err
	}
	tm := NewTokenManager(cfg.AppID, cfg.Secret, cfg.BaseURL, nil)
	b := &Bot{
		cfg:           cfg,
		log:           log,
		api:           NewClient(cfg.BaseURL, tm),
		token:         tm,
		ids:           ids,
		win:           NewWindow(),
		caps:          NewCaps(),
		iacts:         newInteractionAcks(),
		interactions:  make(map[int64]string, 8),
		ihits:         make(map[int64]InteractionHit, 8),
		lastEvents:    make(map[int64]eventRef, 8),
		trace:         newEventTraceRing(),
		evseq:         make(map[string]eventSeq, 16),
		seenEv:        make(map[string]time.Time, 64),
		selfID:        SelfIDOf(cfg.AppID),
		events:        make(chan []byte, 256),
		done:          make(chan struct{}),
		routes:        make(map[int64]route, 256),
		groups:        make(map[int64]string, 64),
		media:         make(map[string]mediaEntry, 64),
		mediaImages:   make(map[string]mediaImageEntry, 32),
		mediaInflight: make(map[string]*mediaUploadCall, 4),
	}
	b.intents.Store(int64(cfg.Intents))
	b.createdAt = time.Now()
	b.mediaTotal.Store(-1) // 尚未校准
	b.uploader = &DefaultUploader{Bot: b}
	b.rosterPath = filepath.Join(dir, "roster.json")
	b.rosterDirty = make(map[int64]map[int64]rosterEntry, 8)
	if store, err := openRosterStore(dir); err != nil {
		// 打不开数据库不该让机器人起不来：纯内存也能跑，只是重启后候选池清零
		b.log.Warnf("roster: 打开数据库失败，退化为纯内存: %v", err)
	} else {
		b.rosterDB = store
	}
	b.loadRoster()
	b.bg.Add(1)
	go func() {
		defer b.bg.Done()
		b.rosterLoop()
	}()
	liveBots.Store(b, struct{}{})
	return b, nil
}

// SuperUserIDs expands the configured super users into the ids events carry.
//
// The official platform identifies a person by one openid per bot, so an openid
// entry is enough for every scene; numeric SuperUsers remains for callers that
// already know the hashed id.
func (b *Bot) SuperUserIDs() []int64 {
	seen := make(map[int64]struct{}, len(b.cfg.SuperUsers)+len(b.cfg.SuperOpenIDs))
	out := make([]int64, 0, len(b.cfg.SuperUsers)+len(b.cfg.SuperOpenIDs))
	add := func(id int64) {
		if id == 0 {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, id := range b.cfg.SuperUsers {
		add(id)
	}
	for _, oid := range b.cfg.SuperOpenIDs {
		if oid = strings.TrimSpace(oid); oid != "" {
			add(b.ids.IID(KindPerson, oid))
		}
	}
	return out
}

// SuperOpenIDs 返回配置里的超管 openid 列表（反馈插件通知管理员用）。
func (b *Bot) SuperOpenIDs() []string {
	return append([]string(nil), b.cfg.SuperOpenIDs...)
}

// PersonInfo is what the base learned about a user from inbound events.
//
// The official API needs a whitelist for get_group_member_info (40012010) and
// has no get_stranger_info at all, so serving these actions from the event
// stream is the only way to answer plugins like 签到 that ask for a nickname.
type PersonInfo struct {
	// UID 是框架内部数字 id，与花名册的 map key 一致。
	// 以前 CachedGroupMembers 把 uid 复用进 Role 字段传递，调用方必须知道
	// 这个隐含约定；显式字段让 Role 回到它本来的含义（owner/admin/member）。
	UID      int64
	Nickname string
	Card     string
	Role     string
	Avatar   string
	Seen     time.Time
}

// rememberPerson caches the identity fields carried by an inbound event.
func (b *Bot) rememberPerson(gid, iid int64, nickname, card, role, avatar string) {
	if iid == 0 || nickname == "" {
		return
	}
	now := time.Now()
	info := PersonInfo{UID: iid, Nickname: nickname, Card: card, Role: role, Avatar: avatar, Seen: now}
	b.people.Store(iid, info)
	if gid != 0 {
		v, _ := b.roster.LoadOrStore(gid, &groupRoster{})
		v.(*groupRoster).put(iid, info)
		b.markRosterDirty(gid, iid, rosterEntry{
			Nickname: info.Nickname, Card: info.Card, Role: info.Role,
			Seen: info.Seen.Unix(),
		})
	}
}

// AvatarOf returns a usable avatar URL for a person id.
//
// 优先用事件里带的 avatar（thirdqq.qlogo.cn，带签名参数），没有就用
// AppID + openid 拼官方约定的地址；两者都不行时返回空串。
func (b *Bot) AvatarOf(uid int64) string {
	if info, ok := b.PersonOf(uid); ok && info.Avatar != "" {
		// 事件里带的头像常是 /100 的小图，统一换成大图，避免文字卡片上糊成一片
		return upgradeAvatarSize(info.Avatar)
	}
	oid, ok := b.ids.OID(uid)
	if !ok || oid == "" {
		return ""
	}
	return AvatarURL(b.cfg.AppID, oid, avatarSize)
}

// avatarSize 是取头像用的边长。官方头像地址支持指定尺寸，
// 100 太小（放大后明显糊），640 足够做卡片/制图素材。
const avatarSize = 640

// upgradeAvatarSize 把 thirdqq.qlogo.cn/qqapp/{appid}/{openid}/{size} 里的尺寸换大。
// 不是这种形状的 URL 原样返回。
func upgradeAvatarSize(u string) string {
	i := strings.LastIndex(u, "/")
	if i <= 0 || i == len(u)-1 {
		return u
	}
	if _, err := strconv.Atoi(u[i+1:]); err != nil {
		return u
	}
	return u[:i+1] + strconv.Itoa(avatarSize)
}

// AvatarURL builds the documented avatar address for an openid.
//
//	https://thirdqq.qlogo.cn/qqapp/{appid}/{openid}/{size}
func AvatarURL(appID, openID string, size int) string {
	if appID == "" || openID == "" {
		return ""
	}
	if size <= 0 {
		size = avatarSize
	}
	return "https://thirdqq.qlogo.cn/qqapp/" + appID + "/" + openID + "/" + strconv.Itoa(size)
}

// rosterEntry is one persisted group member.
type rosterEntry struct {
	Nickname string `json:"nickname"`
	Card     string `json:"card"`
	Role     string `json:"role"`
	Seen     int64  `json:"seen"`
}

// rosterState is the on-disk form of the roster.
type rosterState struct {
	Groups map[string]map[string]rosterEntry `json:"groups"`
}

// maxRosterPerGroup bounds the file: only recently active members matter.
const maxRosterPerGroup = 500

// groupRoster remembers who has spoken in a group, so member-list calls can be
// answered when the whitelist-only API is unavailable.
type groupRoster struct {
	mu sync.Mutex
	m  map[int64]PersonInfo
}

func (r *groupRoster) put(iid int64, info PersonInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = make(map[int64]PersonInfo, 32)
	}
	if _, exists := r.m[iid]; !exists && len(r.m) >= maxRosterPerGroup {
		// 满了就丢掉最久没说话的，避免文件无限增长
		oldest, oldestSeen := int64(0), info.Seen
		for k, v := range r.m {
			if v.Seen.Before(oldestSeen) {
				oldest, oldestSeen = k, v.Seen
			}
		}
		delete(r.m, oldest)
	}
	r.m[iid] = info
}

func (r *groupRoster) list() map[int64]PersonInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]PersonInfo, len(r.m))
	for k, v := range r.m {
		out[k] = v
	}
	return out
}

// markRosterDirty 记下需要落盘的成员，由 saveRoster 批量写库。
func (b *Bot) markRosterDirty(gid, iid int64, e rosterEntry) {
	if b.rosterDB == nil {
		return
	}
	b.rosterMu.Lock()
	defer b.rosterMu.Unlock()
	if b.rosterDirty == nil {
		b.rosterDirty = make(map[int64]map[int64]rosterEntry, 8)
	}
	m := b.rosterDirty[gid]
	if m == nil {
		m = make(map[int64]rosterEntry, 16)
		b.rosterDirty[gid] = m
	}
	m[iid] = e
}

// loadRoster restores who spoke before the last restart.
//
// 没有白名单时成员列表只能来自"说过话的人"，如果只放内存，每次重启候选池都会
// 清零——群老婆这类插件就会永远回"群里没有单身了"。
func (b *Bot) loadRoster() {
	if b.rosterDB != nil {
		all, err := b.rosterDB.loadAll()
		if err != nil {
			b.log.Warnf("roster: 读取数据库失败: %v", err)
		}
		for gid, members := range all {
			v, _ := b.roster.LoadOrStore(gid, &groupRoster{})
			r := v.(*groupRoster)
			for iid, m := range members {
				r.put(iid, PersonInfo{
					UID: iid, Nickname: m.Nickname, Card: m.Card, Role: m.Role,
					Seen: time.Unix(m.Seen, 0),
				})
			}
		}
	}
	b.importLegacyRoster()
}

// importLegacyRoster 把旧版的 roster.json 导入数据库，只做一次。
//
// 导入成功后把文件改名成 roster.json.imported 留档——不删，出问题还能捞回来。
func (b *Bot) importLegacyRoster() {
	if b.rosterDB == nil || b.rosterPath == "" {
		return
	}
	raw, err := os.ReadFile(b.rosterPath)
	if err != nil {
		return
	}
	var st rosterState
	if err := json.Unmarshal(raw, &st); err != nil {
		b.log.Warnf("roster: %s 解析失败，保留原文件: %v", b.rosterPath, err)
		return
	}
	dirty := make(map[int64]map[int64]rosterEntry, len(st.Groups))
	for gs, members := range st.Groups {
		gid, err := strconv.ParseInt(gs, 10, 64)
		if err != nil {
			continue
		}
		out := make(map[int64]rosterEntry, len(members))
		for us, m := range members {
			uid, err := strconv.ParseInt(us, 10, 64)
			if err != nil {
				continue
			}
			out[uid] = m
		}
		if len(out) > 0 {
			dirty[gid] = out
		}
	}
	if len(dirty) == 0 {
		_ = os.Rename(b.rosterPath, b.rosterPath+".imported")
		return
	}
	if err := b.rosterDB.flush(dirty); err != nil {
		b.log.Warnf("roster: 导入 %s 失败，保留原文件: %v", b.rosterPath, err)
		return
	}
	for gid, members := range dirty {
		v, _ := b.roster.LoadOrStore(gid, &groupRoster{})
		r := v.(*groupRoster)
		for iid, m := range members {
			r.put(iid, PersonInfo{
				UID: iid, Nickname: m.Nickname, Card: m.Card, Role: m.Role,
				Seen: time.Unix(m.Seen, 0),
			})
		}
	}
	moved := b.rosterPath + ".imported"
	if err := os.Rename(b.rosterPath, moved); err != nil {
		b.log.Warnf("roster: 已导入数据库，但归档 %s 失败: %v", b.rosterPath, err)
		return
	}
	b.log.Infof("roster: 已把 %d 个群的花名册从 roster.json 导入 SQLite（原文件归档为 roster.json.imported）", len(dirty))
}

// saveRoster 把脏条目批量写进数据库。
func (b *Bot) saveRoster() {
	if b.rosterDB == nil {
		return
	}
	b.rosterMu.Lock()
	dirty := b.rosterDirty
	b.rosterDirty = make(map[int64]map[int64]rosterEntry, 8)
	b.rosterMu.Unlock()
	if len(dirty) == 0 {
		return
	}
	if err := b.rosterDB.flush(dirty); err != nil {
		// 写库失败时把这一批合并回 dirty，别丢（否则断库期间活跃的成员缓存会消失）
		b.rosterMu.Lock()
		for gid, entries := range dirty {
			cur, ok := b.rosterDirty[gid]
			if !ok {
				cur = make(map[int64]rosterEntry, len(entries))
				b.rosterDirty[gid] = cur
			}
			for uid, e := range entries {
				if old, ok := cur[uid]; !ok || e.Seen >= old.Seen {
					cur[uid] = e
				}
			}
		}
		b.rosterMu.Unlock()
		b.log.Warnf("roster: 写入数据库失败（已保留待重试）: %v", err)
	}
}

// CachedGroupMembers returns the members seen in a group, newest last.
func (b *Bot) CachedGroupMembers(gid int64) []PersonInfo {
	v, ok := b.roster.Load(gid)
	if !ok {
		return nil
	}
	m := v.(*groupRoster).list()
	uids := make([]int64, 0, len(m))
	for uid := range m {
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool {
		return m[uids[i]].Seen.Before(m[uids[j]].Seen)
	})
	out := make([]PersonInfo, 0, len(uids))
	for _, uid := range uids {
		info := m[uid]
		info.UID = uid // 显式字段，不再覆盖 Role
		out = append(out, info)
	}
	return out
}

// CachedMember 返回花名册里某群某成员的信息（进程重启后仍然可用）。
//
// get_group_member_info 以前只查内存 people 表；重启后 people 是空的，于是
// 无白名单的机器人只能回空昵称，qqwife 这类用 ctx.CardOrNickName 的插件就会
// 把用户显示成“群友”。花名册按 (gid, iid) 持久化，正好能补上这一层。
func (b *Bot) CachedMember(gid, uid int64) (PersonInfo, bool) {
	if gid == 0 || uid == 0 {
		return PersonInfo{}, false
	}
	v, ok := b.roster.Load(gid)
	if !ok {
		return PersonInfo{}, false
	}
	r := v.(*groupRoster)
	r.mu.Lock()
	defer r.mu.Unlock()
	info, ok := r.m[uid]
	if !ok {
		return PersonInfo{}, false
	}
	info.UID = uid
	return info, true
}

// rememberUserOpenID 记住某人的单聊 openid（好友信息接口要用它）。
func (b *Bot) rememberUserOpenID(iid int64, userOID string) {
	if iid == 0 || userOID == "" {
		return
	}
	b.userOpenIDs.Store(iid, userOID)
}

// userOpenIDOf 取某人的单聊 openid。
func (b *Bot) userOpenIDOf(iid int64) string {
	if v, ok := b.userOpenIDs.Load(iid); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// MemberNickname 取群成员昵称，带三层回退：
//
//  1. 事件缓存（说过话的人一定有）；
//  2. 主动查平台接口（需要白名单，没有权限返回空）；
//  3. 查不到返回空串，由调用方兜底。
//
// 退群/入群事件本身不带昵称，从没发过言的人就只剩第 2 条路。
func (b *Bot) MemberNickname(ctx context.Context, gid, uid int64) string {
	if info, ok := b.PersonOf(uid); ok {
		if info.Card != "" {
			return info.Card
		}
		if info.Nickname != "" {
			return info.Nickname
		}
	}
	if uid == 0 {
		return ""
	}
	gOID, ok1 := b.ids.OID(gid)
	mOID, ok2 := b.ids.OID(uid)
	if !ok1 || !ok2 {
		return ""
	}
	var m GroupMember
	err := b.api.Do(ctx, "GET", "/v2/groups/"+gOID+"/members/"+mOID, nil, &m)
	if err != nil {
		b.log.Debugf("[nb] 查成员昵称失败（gid=%d uid=%d）: %v", gid, uid, err)
	} else if m.Username != "" {
		b.rememberPerson(gid, uid, m.Username, "", m.MemberRole, m.Avatar)
		return m.Username
	}
	// 成员信息接口需要白名单（11253），或平台没给数据；退一步查入群申请列表
	// ——它只要求机器人是群管理员，待审批/自动审批的申请人里可能就有这个人。
	if n := b.nicknameFromJoinRequests(ctx, gid, gOID, uid); n != "" {
		return n
	}
	// 最后试好友信息接口（不需要白名单，但要求对方是机器人好友）。
	// 单聊 openid 和群 member_openid 是两套标识，两个都试一下。
	for _, oid := range []string{b.userOpenIDOf(uid), mOID} {
		if n := b.nicknameFromUserInfo(ctx, gid, uid, oid); n != "" {
			return n
		}
	}
	return ""
}

// nicknameFromUserInfo 用 /v2/users/{openid}/info 查昵称（需要好友关系）。
func (b *Bot) nicknameFromUserInfo(ctx context.Context, gid, uid int64, userOID string) string {
	if userOID == "" {
		return ""
	}
	var out struct {
		Username string `json:"username"`
		Avatar   string `json:"avatar"`
	}
	if err := b.api.Do(ctx, "GET", "/v2/users/"+userOID+"/info", nil, &out); err != nil {
		b.log.Debugf("[nb] 查用户信息失败（uid=%d）: %v", uid, err)
		return ""
	}
	if out.Username == "" {
		return ""
	}
	b.rememberPerson(gid, uid, out.Username, "", "", out.Avatar)
	return out.Username
}

// nicknameFromJoinRequests 从入群申请列表里找昵称（不需要白名单，只需要管理员）。
func (b *Bot) nicknameFromJoinRequests(ctx context.Context, gid int64, groupOID string, uid int64) string {
	var out struct {
		List []struct {
			MemberOpenID string `json:"member_openid"`
			Username     string `json:"username"`
		} `json:"join_requests"`
	}
	if err := b.api.Do(ctx, "GET", "/v2/groups/"+groupOID+"/join_request_list", nil, &out); err != nil {
		b.log.Debugf("[nb] 查入群申请列表失败: %v", err)
		return ""
	}
	for _, it := range out.List {
		if it.MemberOpenID == "" || it.Username == "" {
			continue
		}
		if b.ids.IID("member", it.MemberOpenID) == uid {
			b.rememberPerson(gid, uid, it.Username, "", "", "")
			return it.Username
		}
	}
	return ""
}

// PersonOf returns the cached identity for a person id.
func (b *Bot) PersonOf(iid int64) (PersonInfo, bool) {
	v, ok := b.people.Load(iid)
	if !ok {
		return PersonInfo{}, false
	}
	return v.(PersonInfo), true
}

// BotOf returns the Bot serving a given self id (the OneBot "self_id").
//
// 插件拿不到 *Bot，只能拿到 ctx；用这个函数按 self_id 反查。
func BotOf(selfID int64) (*Bot, bool) {
	var (
		found *Bot
		ok    bool
	)
	liveBots.Range(func(k, _ interface{}) bool {
		if b := k.(*Bot); b.selfID == selfID {
			found, ok = b, true
			return false
		}
		return true
	})
	return found, ok
}

// liveBots keeps every Bot created in this process so numeric ids can be mapped
// back to openids (diagnostics, super-user discovery).
var liveBots sync.Map // *Bot -> struct{}

// OpenIDOf maps a numeric id back to the platform openid it was derived from.
func OpenIDOf(iid int64) (string, bool) {
	var (
		found string
		ok    bool
	)
	liveBots.Range(func(k, _ interface{}) bool {
		if oid, hit := k.(*Bot).ids.OID(iid); hit {
			found, ok = oid, true
			return false
		}
		return true
	})
	return found, ok
}

// SelfIDOf derives a stable int64 self id from the AppID (the v2 platform has
// no numeric bot id).
func SelfIDOf(appID string) int64 {
	c := crc64.New(crc64.MakeTable(crc64.ISO))
	_, _ = c.Write([]byte(appID))
	v := int64(c.Sum64() & 0x7fff_ffff_ffff_ffff)
	if v <= 0xffff_ffff {
		v |= 0x1_0000_0000
	}
	return v
}

// AppID 返回该机器人实例对应的平台 AppID（反馈插件按 app_id 区分多机器人数据）。
func (b *Bot) AppID() string { return b.cfg.AppID }

// SelfID returns the synthetic numeric bot id.
func (b *Bot) SelfID() int64 { return b.selfID }

// Nick returns the bot nickname advertised by READY.
func (b *Bot) Nick() string {
	b.nickMu.RLock()
	defer b.nickMu.RUnlock()
	if b.nick == "" {
		return "bot"
	}
	return b.nick
}

// setNick is called from the READY handling path (ws goroutine or Feed).
func (b *Bot) setNick(n string) {
	if n == "" {
		return
	}
	b.nickMu.Lock()
	b.nick = n
	b.nickMu.Unlock()
}

// SetUploader replaces the media uploader. Call it before Start.
func (b *Bot) SetUploader(u Uploader) { b.uploader = u }

// SetHook installs an observer for every synthesized event. Call it before
// Start; the hook runs on the gateway goroutine and must not block.
func (b *Bot) SetHook(f func([]byte)) { b.hook = f }

// IDs exposes the id map.
func (b *Bot) IDs() *IDMap { return b.ids }

// Window exposes the passive-reply window.
func (b *Bot) Window() *Window { return b.win }

// Caps exposes the capability table.
func (b *Bot) Caps() *Caps { return b.caps }

// Client exposes the HTTP client.
func (b *Bot) Client() *Client { return b.api }

// Token exposes the token manager.
func (b *Bot) Token() *TokenManager { return b.token }

// Events returns the synthesized-event channel consumed by the driver.
func (b *Bot) Events() <-chan []byte { return b.events }

// Done is closed on shutdown.
func (b *Bot) Done() <-chan struct{} { return b.done }

// Close shuts the bot down and flushes the id map.
func (b *Bot) Close() error {
	liveBots.Delete(b)
	var err error
	b.closeOnce.Do(func() {
		close(b.done)
		// 等后台协程退出，保证 Close 返回后不会再有落盘动作。
		b.bg.Wait()
		if b.webhookSrv != nil {
			_ = b.webhookSrv.Close()
		}
		b.saveRoster()
		if b.rosterDB != nil {
			_ = b.rosterDB.Close()
		}
		err = b.ids.Close()
	})
	return err
}

// Feed injects one official payload (used by webhook, ws and tests).
// InjectGroupCommand 以 uid 的身份向 gid 注入一条群指令。
//
// 只给「测试模式」按钮回调用：事件走和真实用户消息完全相同的解析、匹配、
// 权限与回复链路，不复制任何插件逻辑。role 取花名册缓存；未知按普通成员处理。
func (b *Bot) InjectGroupCommand(gid, uid int64, cmd, role string) error {
	gOID, ok := b.ids.OID(gid)
	if !ok {
		return fmt.Errorf("未知群 %d", gid)
	}
	uOID, ok := b.ids.OID(uid)
	if !ok {
		return fmt.Errorf("未知用户 %d", uid)
	}
	if role == "" {
		role = "member"
		if p, ok := b.CachedMember(gid, uid); ok && p.Role != "" {
			role = p.Role
		}
	}
	msgID := fmt.Sprintf("INJ_%d_%d", time.Now().UnixNano(), uid)
	raw, err := json.Marshal(map[string]any{
		"id": msgID, "op": 0, "s": 1, "t": "GROUP_AT_MESSAGE_CREATE",
		"d": map[string]any{
			"id":           msgID,
			"group_openid": gOID,
			"content":      " " + cmd,
			"timestamp":    time.Now().Format(time.RFC3339),
			"author": map[string]any{
				"id": uOID, "member_openid": uOID, "username": "测试模式",
				"member_role": role,
			},
		},
	})
	if err != nil {
		return err
	}
	return b.Feed(raw)
}

func (b *Bot) Feed(raw []byte) error {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	if p.Type == "" && p.Op == 0 {
		return fmt.Errorf("payload without type")
	}
	switch p.Type {
	case "READY":
		var d struct {
			User struct {
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"user"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(p.D, &d); err == nil {
			b.setNick(d.User.Username)
		}
		return nil
	case "RESUMED":
		return nil
	}
	b.handlePayload(&p)
	return nil
}

// rememberRoute keeps the (scene,target) a message belongs to, so recall and
// quoting can pick the right endpoint.
// maxRoutes 是消息路由表的硬上限。
//
// 旧实现超过 4096 条就整表扫一遍删过期项，而快速连续消息（5 分钟窗口内还没
// 过期）会让表持续增长——之后每条消息都做一次全表扫描，O(n²)。本地 20k 消息
// 压测里 rememberRoute 占到 45% 的 CPU。现在改为超上限时一次性按 Expire
// 淘汰到一半；被淘汰的旧消息撤回/引用会得到明确的 "route expired"。
const maxRoutes = 4096

func (b *Bot) rememberRoute(mid int64, scene Scene, target string) {
	b.routesMu.Lock()
	defer b.routesMu.Unlock()
	b.routes[mid] = route{Scene: scene, Target: target, Expire: time.Now().Add(5 * time.Minute)}
	if len(b.routes) > maxRoutes {
		b.trimRoutesLocked()
	}
}

// trimRoutesLocked 把路由表裁到 maxRoutes/2（调用方须持有 routesMu）。
func (b *Bot) trimRoutesLocked() {
	type entry struct {
		mid int64
		exp time.Time
	}
	all := make([]entry, 0, len(b.routes))
	for k, v := range b.routes {
		all = append(all, entry{k, v.Expire})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].exp.Before(all[j].exp) })
	keep := maxRoutes / 2
	for _, e := range all[:len(all)-keep] {
		delete(b.routes, e.mid)
	}
}

func (b *Bot) routeOf(mid int64) (route, bool) {
	b.routesMu.RLock()
	defer b.routesMu.RUnlock()
	r, ok := b.routes[mid]
	if !ok {
		return r, false
	}
	// 过期路由不应再被当成有效目标：否则撤回/引用会拿旧的 target 直接打平台，
	// 换来一个 404/40054xxx 而不是更清楚的"route expired"。
	if !r.Expire.IsZero() && time.Now().After(r.Expire) {
		return r, false
	}
	return r, true
}

// rememberGroupIfAny caches the group's openid so get_group_list can answer.
func (b *Bot) rememberGroupIfAny(scene Scene, target string) {
	if scene != SceneGroup {
		return
	}
	b.rememberGroup(b.ids.IID("group", target), target)
}

func (b *Bot) rememberGroup(gid int64, oid string) {
	b.groupsMu.Lock()
	b.groups[gid] = oid
	b.groupsMu.Unlock()
}

func (b *Bot) knownGroups() []map[string]interface{} {
	b.groupsMu.RLock()
	defer b.groupsMu.RUnlock()
	out := make([]map[string]interface{}, 0, len(b.groups))
	for gid, oid := range b.groups {
		out = append(out, map[string]interface{}{
			"group_id": gid, "group_name": oid, "member_count": 0, "max_member_count": 0,
		})
	}
	return out
}

// GroupInfo fetches the whitelisted group profile.
func (b *Bot) GroupInfo(ctx context.Context, groupOID string) (*GroupInfo, error) {
	var out GroupInfo
	if err := b.api.Do(ctx, "GET", "/v2/groups/"+groupOID+"/info", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GroupAnnounces pages through the group's announcements and join instructions.
func (b *Bot) GroupAnnounces(ctx context.Context, groupOID, cursor string, limit int) (*GroupAnnounceList, error) {
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/v2/groups/" + groupOID + "/announces"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out GroupAnnounceList
	if err := b.api.Do(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BotState fetches receive-scope and proactive-push grants (whitelisted).
func (b *Bot) BotState(ctx context.Context, groupOID string) (*GroupBotState, error) {
	var out GroupBotState
	if err := b.api.Do(ctx, "GET", "/v2/groups/"+groupOID+"/bot_state", nil, &out); err != nil {
		return nil, err
	}
	b.applyBotState(groupOID, &out)
	return &out, nil
}

// applyBotState 把 bot_state 结果写入能力缓存。
func (b *Bot) applyBotState(groupOID string, out *GroupBotState) {
	if out == nil {
		return
	}
	b.caps.SetProactive(SceneGroup, groupOID, out.AllowProactiveMsg)
	b.caps.SetRecvScope(SceneGroup, groupOID, out.RecvMsgSetting)
	admin := isAdminRole(out.MemberRole)
	b.caps.SetBotAdmin(SceneGroup, groupOID, admin)
	if len(out.AdminPermissions) > 0 {
		b.caps.SetAdminPermissions(SceneGroup, groupOID, out.AdminPermissions)
	} else if !admin {
		b.caps.ClearAdminPermissions(SceneGroup, groupOID)
	}
}

// RecvScope returns recv_msg_setting（all / only_mention / mention_and_context）。
//
// 已知时直接走缓存；未知时尝试用白名单接口 bot_state 探测一次（失败结果缓存
// 10 分钟，避免非白名单机器人每条指令都打接口）。探测不到返回 known=false。
func (b *Bot) RecvScope(ctx context.Context, gid int64) (string, bool) {
	oid, ok := b.ids.OID(gid)
	if !ok {
		return "", false
	}
	if s, known := b.caps.RecvScope(SceneGroup, oid); known {
		return s, true
	}
	if v, hit := b.stateProbe.Load(gid); hit {
		if time.Since(v.(time.Time)) < 10*time.Minute {
			return "", false
		}
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := b.BotState(pctx, oid); err != nil {
		b.stateProbe.Store(gid, time.Now())
		return "", false
	}
	return b.caps.RecvScope(SceneGroup, oid)
}

// AdminPermission reports whether the bot is granted an admin permission
// (remove_member / recall_others_message / at_all_members). known=false if no
// snapshot has been observed yet.
func (b *Bot) AdminPermission(gid int64, perm string) (enabled, known bool) {
	oid, ok := b.ids.OID(gid)
	if !ok {
		return false, false
	}
	return b.caps.AdminPermission(SceneGroup, oid, perm)
}

// RecvAllState reports whether the group delivers every message, and whether
// that is actually known (as opposed to "never observed").
func (b *Bot) RecvAllState(gid int64) (all, known bool) {
	oid, ok := b.ids.OID(gid)
	if !ok {
		return false, false
	}
	return b.caps.RecvAllState(SceneGroup, oid)
}

// memberListCap caches "is the member list API allowed in this group".
type memberListCap struct {
	allowed bool
	at      time.Time
}

// MemberListAllowed reports whether get_group_member_list works here.
//
// 成员列表需要白名单（11253/40012010），探测一次缓存 10 分钟，避免每条指令
// 都打一次接口。ctx 用调用方的事件上下文即可。
func (b *Bot) MemberListAllowed(ctx context.Context, gid int64) bool {
	oid, ok := b.ids.OID(gid)
	if !ok {
		return false
	}
	if v, hit := b.memberCap.Load(gid); hit {
		c := v.(memberListCap)
		if time.Since(c.at) < 10*time.Minute {
			return c.allowed
		}
	}
	allowed := true
	var page GroupMemberList
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := b.api.Do(pctx, "GET", "/v2/groups/"+oid+"/members?limit=1", nil, &page); err != nil {
		allowed = !isNoPermission(err)
	}
	b.memberCap.Store(gid, memberListCap{allowed: allowed, at: time.Now()})
	return allowed
}

// RecvAll reports whether a group is known to deliver every message.
//
// 白名单机器人可以用 BotState 精确查询；普通机器人只有在收到过
// GROUP_MESSAGE_CREATE（非 @ 的全量消息）之后才会返回 true——返回 false
// 只代表"没确认过"，不代表开关是关的。
func (b *Bot) RecvAll(gid int64) bool {
	oid, ok := b.ids.OID(gid)
	if !ok {
		return false
	}
	return b.caps.RecvAll(SceneGroup, oid)
}

// GroupMembers pages through the member list (whitelist + invite).
func (b *Bot) GroupMembers(ctx context.Context, groupOID string) ([]GroupMember, error) {
	var all []GroupMember
	cursor := ""
	for i := 0; i < 100; i++ { // hard stop, 30 per page
		var page GroupMemberList
		path := "/v2/groups/" + groupOID + "/members?cursor=" + url.QueryEscape(cursor)
		if err := b.api.Do(ctx, "GET", path, nil, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Members {
			// 官方成员接口不返回头像，按 AppID+openid 补齐，调用方拿到就能直接用。
			m.Avatar = AvatarURL(b.cfg.AppID, m.MemberOpenID, avatarSize)
			all = append(all, m)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return all, nil
}

// SetMute applies (or lifts) member mutes. Open endpoint, admin required.
func (b *Bot) SetMute(ctx context.Context, groupOID string, ops []MuteOp) error {
	return b.api.Do(ctx, "POST", "/v2/groups/"+groupOID+"/restrict_chat_setting", MuteRequest{Members: ops}, nil)
}

// MuteSetting reads the current mute state.
func (b *Bot) MuteSetting(ctx context.Context, groupOID string) (*MuteSetting, error) {
	var out MuteSetting
	if err := b.api.Do(ctx, "GET", "/v2/groups/"+groupOID+"/restrict_chat_setting", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// KickMember 把单个成员移出群。
//
// 官方只提供「群成员批量移除」这一个移除接口（POST .../batch_remove_members，
// 单次最多 20 个 openid），没有单独的单人踢出端点；这里按单个 openid 调用，
// 语义上就是一次单人踢出，并把两个权限类错误翻译成人话。
func (b *Bot) KickMember(ctx context.Context, groupOID, memberOID string) error {
	if memberOID == "" {
		return fmt.Errorf("nb: empty member openid")
	}
	err := b.BatchRemove(ctx, groupOID, []string{memberOID}, false)
	if err == nil {
		return nil
	}
	switch errCodeOf(err) {
	case 40103011:
		return fmt.Errorf("%w: 机器人的「移除群成员」开关没开（WEB 管理端 → 机器人设置）", err)
	case 40103012:
		return fmt.Errorf("%w: 群主关闭了「移除群成员」权限", err)
	}
	return err
}

// BatchRemove kicks members (whitelist + invite).
func (b *Bot) BatchRemove(ctx context.Context, groupOID string, members []string, addBlacklist bool) error {
	return b.api.Do(ctx, "POST", "/v2/groups/"+groupOID+"/batch_remove_members",
		BatchRemove{MemberOpenIDs: members, AddToMemberBlacklist: addBlacklist}, nil)
}

// JoinRequests lists pending join applications (open endpoint).
func (b *Bot) JoinRequests(ctx context.Context, groupOID, cursor string, limit int) (*JoinRequestList, error) {
	var out JoinRequestList
	path := fmt.Sprintf("/v2/groups/%s/join_request_list?cursor=%s&limit=%d", groupOID, url.QueryEscape(cursor), limit)
	if err := b.api.Do(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ApproveJoin approves or declines one application (open, admin required).
func (b *Bot) ApproveJoin(ctx context.Context, groupOID, memberOID string, approve bool, reason string) error {
	op := "decline"
	if approve {
		op = "approve"
	}
	body := JoinApproval{Op: op, RejectReason: reason}
	return b.api.Do(ctx, "POST", "/v2/groups/"+groupOID+"/approval_join_request/"+memberOID, body, nil)
}

// Blacklist reads the group blacklist (whitelist + invite).
func (b *Bot) Blacklist(ctx context.Context, groupOID, cursor string, limit int) ([]GroupMember, string, error) {
	var out GroupMemberList
	path := fmt.Sprintf("/v2/groups/%s/member_blacklist?cursor=%s&limit=%d", groupOID, url.QueryEscape(cursor), limit)
	if err := b.api.Do(ctx, "GET", path, nil, &out); err != nil {
		return nil, "", err
	}
	return out.Members, out.NextCursor, nil
}

// LastEventID 返回本群最近一次可被动回复的事件 id。
//
// 入群、入群申请、按钮回调这类事件没有 msg_id，只能用 event_id 做被动回复
// （官方「被动消息（响应事件）」）。
func (b *Bot) LastEventID(gid int64) (string, bool) {
	ref, ok := b.lastEventRef(gid, eventReplyTTL)
	if !ok || !eventReplySupported(ref.kind) {
		// 注释说"可被动回复"，但群成员增删这类事件拿去做 event_id 回复会被平台
		// 以 40034027 拒绝，所以这里必须按白名单过滤。
		return "", false
	}
	return ref.id, ok
}

// lastEventRef 返回最近的事件 id；超过 ttl 视为过期（事件被动回复有时效）。
func (b *Bot) lastEventRef(gid int64, ttl time.Duration) (eventRef, bool) {
	b.imu.Lock()
	defer b.imu.Unlock()
	ref, ok := b.lastEvents[gid]
	if !ok || ref.id == "" {
		return eventRef{}, false
	}
	if ttl > 0 && time.Since(ref.at) > ttl {
		return eventRef{}, false
	}
	return ref, true
}

// rememberEvent 记下最近的事件 id（供 LastEventID 使用）。
func (b *Bot) rememberEvent(gid int64, id, kind string) {
	if id == "" {
		return
	}
	b.imu.Lock()
	b.lastEvents[gid] = eventRef{id: id, kind: kind, at: time.Now()}
	b.imu.Unlock()
}

// nextEventSeq 给同一条事件的第 N 条被动回复分配 msg_seq。
//
// 官方对 event_id 回复同样按 (event_id, msg_seq) 去重，重复会报
// 40054005；这里单调递增，和 msg_id 票据的语义保持一致。
// eventSeq 是某个 event_id 已用到的最大 msg_seq 及其时间。
type eventSeq struct {
	seq int
	at  time.Time
}

// eventSeqTTL 是 event_id 序号记忆的有效期（事件被动回复窗口是 5 分钟）。
const eventSeqTTL = 15 * time.Minute

func (b *Bot) nextEventSeq(eventID string) int {
	b.imu.Lock()
	defer b.imu.Unlock()
	now := time.Now()
	// 只淘汰真正过期的条目；以前是"超 512 条就整表清空"，
	// 清空后仍在有效期内的事件会从 seq=1 重新开始 → 撞 40054005。
	for id, e := range b.evseq {
		if now.Sub(e.at) > eventSeqTTL {
			delete(b.evseq, id)
		}
	}
	e := b.evseq[eventID]
	if now.Sub(e.at) > eventSeqTTL {
		e.seq = 0 // 过期的同一个 id 也重新计数
	}
	e.seq++
	e.at = now
	if b.evseq == nil {
		b.evseq = make(map[string]eventSeq, 16)
	}
	b.evseq[eventID] = e
	return e.seq
}

// gidOfGroupOID 按群的 openid 反查 IID（群数量很少，线性扫足够）。
func (b *Bot) gidOfGroupOID(oid string) (int64, bool) {
	b.groupsMu.RLock()
	defer b.groupsMu.RUnlock()
	for gid, v := range b.groups {
		if v == oid {
			return gid, true
		}
	}
	return 0, false
}

// isAdminRole 判断成员角色是否是管理员/群主。
func isAdminRole(role string) bool {
	switch role {
	case "owner", "admin":
		return true
	}
	return false
}

// InGroupAdmin 说明机器人自己是否是某个群的管理员/群主
// （决定被动回复上限 5 还是 50，也影响能否踢人/撤回）。
func (b *Bot) InGroupAdmin(ctx context.Context, gid int64) bool {
	oid, ok := b.ids.OID(gid)
	if !ok {
		return false
	}
	if b.caps.BotAdmin(SceneGroup, oid) {
		return true
	}
	state, err := b.BotState(ctx, oid)
	if err != nil {
		return false
	}
	return isAdminRole(state.MemberRole)
}

// eventSeen 判断该事件 id 是否近期处理过。
//
// 网关在 resume/网络抖动时会重放事件；不去重的话同一个按钮回调、
// 同一条指令就会被执行两次（表现为"图发了一次又报一次错"）。
func (b *Bot) eventSeen(id string) bool {
	if id == "" {
		return false
	}
	b.imu.Lock()
	defer b.imu.Unlock()
	now := time.Now()
	if t, ok := b.seenEv[id]; ok && now.Sub(t) < 10*time.Minute {
		return true
	}
	if len(b.seenEv) > 512 {
		for k, t := range b.seenEv {
			if now.Sub(t) > 10*time.Minute {
				delete(b.seenEv, k)
			}
		}
		// 仍然太多时只淘汰最老的，直到降到 384。原实现是整表清空，
		// 会把仍在 10 分钟有效期内的事件 id 一起忘掉 —— 网关重放时那些
		// 事件会被再执行一次。
		for len(b.seenEv) > 384 {
			var (
				oldestKey string
				oldestT   time.Time
			)
			for k, t := range b.seenEv {
				if oldestKey == "" || t.Before(oldestT) {
					oldestKey, oldestT = k, t
				}
			}
			if oldestKey == "" {
				break
			}
			delete(b.seenEv, oldestKey)
		}
	}
	b.seenEv[id] = now
	return false
}
