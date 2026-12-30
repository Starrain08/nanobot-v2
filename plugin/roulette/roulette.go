// Package roulette 轮盘赌，移植自 ZeroBot-Plugin/plugin/roulette，修了两个问题：
//
//  1. 有时无法开始：上游把"本群没有会话"当成规则不匹配，直接静默返回，
//     玩家发 开始轮盘赌 / 加入轮盘赌 看不到任何回应；而且会话状态写在
//     roulette.json 里，进程重启后 IsValid 仍为 true，创建与开始都会被
//     "游戏已经开始了"挡住，直到 5 分钟过期。现在每个拒绝都有明确回复，
//     状态只存在内存里，重启即清空。
//
//  2. 跨群隔离不完善：上游按"文件 + 群号"匹配，两局同时进行时后写的会覆盖
//     先写的；终止事件也没有按群过滤，任何群的管理员都能终止别群的游戏。
//     现在每群一个独立会话（map[gid]*game），终止事件同样按群过滤。
package roulette

import (
	"fmt"
	"math/rand"
	"sync"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

const (
	maxPlayers = 3                 // 一桌最多 3 人
	chambers   = 6                 // 弹夹容量
	idleLimit  = 120 * time.Second // 这么久没人开火就结束
	warnAfter  = 105 * time.Second // 提前 15 秒提示
	lobbyTTL   = 5 * time.Minute   // 建桌后没人开始就自动过期
	// ZeroBot 的 Priority 是"越小越先执行"。这里的 FutureEvent 必须排在
	// control 插件（30 起）和自己注册的兜底规则之前，否则"开火"会先被
	// 兜底规则吃掉（block=true），游戏循环永远收不到消息。
	futurePriority = 1
)

var dieMsg = []string{
	"很不幸, 你死了......",
	"砰...很不幸, 你死了......",
	"你死了...",
	"很不幸, 你死了......",
	"你扣下了扳机\n你死了...",
	"你拿着手枪掂了掂, 你赌枪里没有子弹\n然后很不幸, 你死了...",
	"你是一个有故事的人, 但是子弹并不想知道这些, 它只看见了白花花的脑浆\n你死了",
	"你没有想太多, 扣下了扳机。你感觉到有什么东西从你的旁边飞过, 然后意识陷入了黑暗\n你死了",
	"大多数人对自己活着并不心存感激, 但你不再是了\n你死了...",
	"你举起了枪又放下, 然后又举了起来, 你的内心在挣扎, 但是你还是扣下了扳机, 你死了...",
}

var aliveMsg = []string{
	"你活了下来, 下一位",
	"你扣动扳机, 无事发生\n你活了下来",
	"你自信的扣动了扳机, 正如你所想象的那样\n你活了下来, 下一位",
	"你感觉命运女神在向你招手\n然后, 你活了下来, 下一位",
	"人和人的体质不能一概而论, 你在极度愤怒下, 扣下了扳机。利用扳机扣下和触发子弹的时间差, 手指一个加速硬生生扣断了它。\n然后, 你活了下来, 下一位",
}

// game 是一局轮盘赌。每群一份，互不干扰。
type game struct {
	mu      sync.Mutex
	gid     int64
	creator int64
	users   []int64 // 参与者，users[0] 是当前该开火的人
	ammo    []int
	started bool
	created time.Time
	closed  bool
}

var (
	gamesMu sync.Mutex
	games   = make(map[int64]*game, 8)
)

// lookup 取出该群的会话；过期的大厅会顺手清掉。
func lookup(gid int64) *game {
	gamesMu.Lock()
	defer gamesMu.Unlock()
	g := games[gid]
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		delete(games, gid)
		return nil
	}
	if !g.started && time.Since(g.created) > lobbyTTL {
		g.closed = true
		delete(games, gid)
		return nil
	}
	return g
}

// remove 把一局从表里摘掉。
func remove(g *game) {
	gamesMu.Lock()
	delete(games, g.gid)
	gamesMu.Unlock()
}

func (g *game) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
	remove(g)
}

func (g *game) joined(uid int64) bool {
	for _, u := range g.users {
		if u == uid {
			return true
		}
	}
	return false
}

func (g *game) count() int { return len(g.users) }

// snapshot 返回当前该开火的人（没有任何玩家时返回 0）。
func (g *game) current() int64 {
	if len(g.users) == 0 {
		return 0
	}
	return g.users[0]
}

func init() {
	engine := control.Register("roulette", &ctrl.Options[*zero.Ctx]{
		DisableOnDefault:  false,
		Brief:             "轮盘赌",
		Help:              "- 创建轮盘赌\n- 加入轮盘赌\n- 开始轮盘赌\n- 开火\n- 终止轮盘赌",
		PrivateDataFolder: "roulette",
	})

	// 创建轮盘赌
	engine.OnFullMatch("创建轮盘赌", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			gid, uid := ctx.Event.GroupID, ctx.Event.UserID
			if g := lookup(gid); g != nil {
				if g.started {
					ctx.SendChain(message.Text("本群的轮盘赌已经开始了，等这局结束再来吧"))
					return
				}
				g.mu.Lock()
				n := g.count()
				g.mu.Unlock()
				ctx.SendChain(message.Text(fmt.Sprintf("本群已经有一桌在等人（%d/%d），发送\"加入轮盘赌\"加入", n, maxPlayers)))
				return
			}
			g := &game{
				gid:     gid,
				creator: uid,
				users:   []int64{uid},
				ammo:    newAmmo(),
				created: time.Now(),
			}
			gamesMu.Lock()
			games[gid] = g
			gamesMu.Unlock()
			ctx.SendChain(message.Text(fmt.Sprintf("游戏开始, 目前有1位玩家, 最多还能再加入%d名玩家, 发送\"加入轮盘赌\"加入游戏", maxPlayers-1)))
		})

	// 加入轮盘赌
	engine.OnFullMatch("加入轮盘赌", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			gid, uid := ctx.Event.GroupID, ctx.Event.UserID
			g := lookup(gid)
			if g == nil {
				ctx.SendChain(message.Text("本群还没有人开桌，先发送\"创建轮盘赌\""))
				return
			}
			g.mu.Lock()
			switch {
			case g.started:
				g.mu.Unlock()
				ctx.SendChain(message.Text("游戏已经开始了，下一局再一起玩吧"))
				return
			case g.joined(uid):
				g.mu.Unlock()
				ctx.SendChain(message.Text("已经在游戏中, 无法再次加入"))
				return
			case g.count() >= maxPlayers:
				n := g.count()
				g.mu.Unlock()
				ctx.SendChain(message.Text("目前已有", n, "位玩家, 已达人数上限, 发送\"开始轮盘赌\"进行游戏"))
				return
			}
			g.users = append(g.users, uid)
			n := g.count()
			g.mu.Unlock()
			ctx.SendChain(message.Text("成功加入,目前已有", n, "位玩家,发送\"开始轮盘赌\"进行游戏"))
		})

	// 开始轮盘赌
	engine.OnFullMatch("开始轮盘赌", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			gid, uid := ctx.Event.GroupID, ctx.Event.UserID
			g := lookup(gid)
			if g == nil {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("本群没有进行中的轮盘赌，请先发送\"创建轮盘赌\""))
				return
			}
			g.mu.Lock()
			switch {
			case g.started:
				g.mu.Unlock()
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("轮盘赌已经开始了"))
				return
			case !g.joined(uid):
				g.mu.Unlock()
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("你未参与游戏"))
				return
			case g.count() <= 1:
				g.mu.Unlock()
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("人数不足，至少要两个人才能开始，发送\"加入轮盘赌\"叫上朋友"))
				return
			}
			g.started = true
			rand.Shuffle(len(g.users), func(i, j int) { g.users[i], g.users[j] = g.users[j], g.users[i] })
			first := g.current()
			g.mu.Unlock()

			runGame(ctx, g, first)
		})

	// 没有进行中的游戏时，给个明确答复（有游戏时上面的 FutureEvent 会先吃掉消息）
	engine.OnFullMatch("开火", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			g := lookup(ctx.Event.GroupID)
			if g == nil {
				ctx.SendChain(message.Text("本群没有进行中的轮盘赌，先发送\"创建轮盘赌\""))
				return
			}
			g.mu.Lock()
			started := g.started
			g.mu.Unlock()
			if !started {
				ctx.SendChain(message.Text("游戏还没开始，发送\"开始轮盘赌\"开始游戏"))
				return
			}
			// 已经开局但这一枪没进到循环里（极少数时序）：别静默
			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("这一枪正在上膛，稍等一秒再试"))
		})
	engine.OnFullMatch("终止轮盘赌", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			g := lookup(ctx.Event.GroupID)
			if g == nil {
				ctx.SendChain(message.Text("本群没有进行中的轮盘赌"))
				return
			}
			if !canStop(ctx, g) {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("只有创建者或管理员可以终止轮盘赌"))
				return
			}
			g.close()
			ctx.SendChain(nb.MarkdownReplyTo(ctx, ctx.Event.UserID, "已终止轮盘赌"))
		})
}

// runGame 是这一局的主循环：等开火、等终止、等超时。
func runGame(ctx *zero.Ctx, g *game, first int64) {
	gid := g.gid

	// 终止事件也必须按群过滤，否则 A 群管理员能终止 B 群的游戏。
	stopRecv, cancelStop := zero.NewFutureEvent("message", futurePriority, true,
		zero.FullMatchRule("终止轮盘赌"),
		zero.OnlyGroup,
		func(c *zero.Ctx) bool { return c.Event.GroupID == gid && canStop(c, g) },
	).Repeat()
	defer cancelStop()

	recv, cancel := zero.NewFutureEvent("message", futurePriority, true,
		zero.FullMatchRule("开火"),
		zero.OnlyGroup,
		func(c *zero.Ctx) bool { return c.Event.GroupID == gid },
	).Repeat()
	defer cancel()

	// 先注册监听再发"现在请 X 开火"：否则玩家手快，第一枪可能落在
	// 注册完成之前，那条消息会被兜底规则吃掉，表现就是"开火没反应"。
	ctx.SendChain(nb.MarkdownSegment("游戏开始, 轮盘容量为6, 但只填充了一发子弹, " +
		"请参与游戏的双方轮流发送`开火`, 枪响结束后现在请" + nb.MarkdownAt(ctx, first) + "开火"))

	warn := time.NewTimer(warnAfter)
	defer warn.Stop()
	idle := time.NewTimer(idleLimit)
	defer idle.Stop()

	for {
		select {
		case <-warn.C:
			ctx.SendChain(message.Text("轮盘赌还有15s过期，快点开火"))
		case <-idle.C:
			g.close()
			ctx.SendChain(message.Text("轮盘赌超时, 游戏结束..."))
			return
		case e := <-stopRecv:
			g.close()
			ctx.SendChain(nb.MarkdownReplyTo(ctx, e.Event.UserID, "已终止轮盘赌"))
			return
		case c := <-recv:
			resetTimer(warn, warnAfter)
			resetTimer(idle, idleLimit)
			if fire(ctx, g, c) {
				return
			}
		}
	}
}

// canStop 判定谁能终止这一局：管理员（含群主、超级用户）或这局的创建者。
//
// 为什么不用 zero.AdminPermission 作为规则：官方 API 拿不到可靠的群成员角色，
// 事件里没有 member_role 时管理员也终止不了，于是创建者自己也停不掉自己的局。
func canStop(ctx *zero.Ctx, g *game) bool {
	if zero.AdminPermission(ctx) {
		return true
	}
	g.mu.Lock()
	creator := g.creator
	g.mu.Unlock()
	return creator != 0 && ctx.Event.UserID == creator
}

// fire 处理一次开火，返回 true 表示游戏结束。
func fire(ctx *zero.Ctx, g *game, gameCtx *zero.Ctx) bool {
	uid := gameCtx.Event.UserID

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return true
	}
	if !g.joined(uid) {
		g.mu.Unlock()
		ctx.SendChain(message.Reply(gameCtx.Event.MessageID), message.Text("你未参与游戏"))
		return false
	}
	if g.current() != uid {
		g.mu.Unlock()
		ctx.SendChain(message.Reply(gameCtx.Event.MessageID), message.Text("未轮到你开火"))
		return false
	}
	res := resolveFire(&g.ammo, &g.users)
	g.mu.Unlock()

	switch res.kind {
	case fireBullet:
		g.close()
		ctx.SendChain(message.Text(dieMsg[rand.Intn(len(dieMsg))]))
		gameCtx.Event.UserID = res.victim
		getTruthOrDare(gameCtx)
		return true
	case fireLastChamber:
		// 只剩最后一格：开枪的人知道自己必死，于是反手击毙下一位玩家。
		// 这是上游原本的规则，不是 bug。
		g.close()
		ctx.SendChain(nb.MarkdownSegment("你长舒了一口气, 并反手击毙了" + nb.MarkdownAt(ctx, res.victim)))
		gameCtx.Event.UserID = res.victim
		getTruthOrDare(gameCtx)
		return true
	}
	ctx.SendChain(nb.MarkdownSegment(aliveMsg[rand.Intn(len(aliveMsg))] + ",轮到" + nb.MarkdownAt(ctx, res.next) + "开火"))
	return false
}

// fireKind 是一次开火的结果。
type fireKind int

const (
	fireBlank       fireKind = iota // 空枪，轮到下一位
	fireBullet                      // 中弹，开枪者出局
	fireLastChamber                 // 最后一格，反手击毙下一位
)

type fireResult struct {
	kind   fireKind
	victim int64 // 出局的人
	next   int64 // 下一个该开火的人
}

// resolveFire 把一次开火对弹夹和轮转队列的影响算出来，纯函数便于单测。
//
// 规则（与上游一致）：
//   - 剩最后一格时必然有子弹，但开枪者"反手击毙下一个人"（victim = users[1]），自己活；
//   - 否则按当前弹夹位判定：1 中弹（victim = 开枪者），0 空枪并轮到下一位。
func resolveFire(ammo *[]int, users *[]int64) fireResult {
	if len(*users) == 0 {
		return fireResult{kind: fireBullet}
	}
	shooter := (*users)[0]
	if len(*ammo) == 1 {
		victim := shooter
		if len(*users) > 1 {
			victim = (*users)[1]
		}
		*ammo = (*ammo)[:0]
		return fireResult{kind: fireLastChamber, victim: victim}
	}
	bullet := false
	if len(*ammo) > 0 {
		bullet = (*ammo)[0] == 1
		*ammo = (*ammo)[1:]
	}
	if bullet {
		return fireResult{kind: fireBullet, victim: shooter}
	}
	*users = append((*users)[1:], shooter)
	return fireResult{kind: fireBlank, next: (*users)[0]}
}

func newAmmo() []int {
	ammo := make([]int, chambers)
	ammo[rand.Intn(chambers)] = 1
	return ammo
}

// resetTimer 重置一个已经在运行的定时器（先 Stop 并把已触发的事件排空）。
func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

func getTruthOrDare(ctx *zero.Ctx) {
	truths := []string{
		"说出你最近一次尴尬的经历",
		"说出你最喜欢的三个动漫角色",
		"说说你最难忘的一次生日",
		"说出你现在最想做但现在没做的事",
		"评价一下你身边一个人（名字除外）",
	}
	dares := []string{
		"发一张你最近的照片",
		"用一句诗形容现在的心情",
		"唱一首你最近听到的一首歌的前几句",
		"说三个你的优点",
		"说出你最讨厌的东西",
	}
	if rand.Intn(2) == 0 {
		ctx.SendChain(message.Text("真心话: ", truths[rand.Intn(len(truths))]))
	} else {
		ctx.SendChain(message.Text("大冒险: ", dares[rand.Intn(len(dares))]))
	}
}
