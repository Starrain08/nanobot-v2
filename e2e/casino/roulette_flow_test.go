package casino_test

// 轮盘赌的完整流程测试：三个人一局、满员拒绝、非参与者拒绝、
// 打完之后立刻能开下一局；以及两个群同时开局时互不串台。

import (
	"strings"
	"testing"
	"time"
)

// TestRouletteFullFlow 走一遍 3 人局的完整生命周期。
func TestRouletteFullFlow(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RF")
	wait := 5 * time.Second

	// 1. 创建
	if got := h.say(t, "G_RF", "U_RF1", "创建轮盘赌", wait); !strings.Contains(got, "1位玩家") {
		t.Fatalf("创建: %q", got)
	}
	// 2. 重复创建：提示已有桌子，不覆盖
	if got := h.say(t, "G_RF", "U_RF1", "创建轮盘赌", wait); !strings.Contains(got, "已经有一桌") {
		t.Fatalf("重复创建: %q", got)
	}
	// 3. 加入两人，满员后第三人加入被拒
	if got := h.say(t, "G_RF", "U_RF2", "加入轮盘赌", wait); !strings.Contains(got, "2位玩家") {
		t.Fatalf("加入 2: %q", got)
	}
	if got := h.say(t, "G_RF", "U_RF3", "加入轮盘赌", wait); !strings.Contains(got, "3位玩家") {
		t.Fatalf("加入 3: %q", got)
	}
	if got := h.say(t, "G_RF", "U_RF4", "加入轮盘赌", wait); !strings.Contains(got, "人数上限") {
		t.Fatalf("满员: %q", got)
	}
	// 4. 重复加入被拒
	if got := h.say(t, "G_RF", "U_RF2", "加入轮盘赌", wait); !strings.Contains(got, "无法再次加入") {
		t.Fatalf("重复加入: %q", got)
	}
	// 5. 非参与者开局被拒
	if got := h.say(t, "G_RF", "U_RF4", "开始轮盘赌", wait); !strings.Contains(got, "你未参与游戏") {
		t.Fatalf("非参与者开局: %q", got)
	}
	// 6. 开局
	start := h.say(t, "G_RF", "U_RF1", "开始轮盘赌", wait)
	if !strings.Contains(start, "游戏开始") || !strings.Contains(start, "现在请") {
		t.Fatalf("开局: %q", start)
	}
	// 7. 开局后再创建 / 再加入都被拒
	if got := h.say(t, "G_RF", "U_RF4", "创建轮盘赌", wait); !strings.Contains(got, "已经开始了") {
		t.Fatalf("开局后创建: %q", got)
	}
	if got := h.say(t, "G_RF", "U_RF4", "加入轮盘赌", wait); !strings.Contains(got, "已经开始了") {
		t.Fatalf("开局后加入: %q", got)
	}

	// 8. 轮流开火，直到分出结果（最多 6 枪）
	players := []string{"U_RF1", "U_RF2", "U_RF3"}
	ended := false
	shots := 0
	for !ended && shots < 8 {
		shot := ""
		for _, u := range players {
			r := h.say(t, "G_RF", u, "开火", wait)
			if strings.Contains(r, "未轮到你开火") {
				continue
			}
			shot = r
			break
		}
		if shot == "" {
			t.Fatalf("第 %d 枪没有任何有效回复", shots+1)
		}
		shots++
		t.Logf("第 %d 枪: %s", shots, oneLine(shot))
		if strings.Contains(shot, "未参与游戏") {
			t.Fatalf("参与者被判未参与: %q", shot)
		}
		if strings.Contains(shot, "死了") || strings.Contains(shot, "击毙") ||
			strings.Contains(shot, "真心话") || strings.Contains(shot, "大冒险") {
			ended = true
		}
	}
	if !ended {
		t.Fatalf("%d 枪之后还没结束，规则有问题", shots)
	}

	// 9. 结束后会话已清空，能立刻开新局
	// 死亡后会连发两条（死亡文案 + 真心话/大冒险），先把残留读掉
	h.drain(300 * time.Millisecond)
	if got := h.say(t, "G_RF", "U_RF1", "创建轮盘赌", wait); !strings.Contains(got, "1位玩家") {
		t.Fatalf("结束后重开: %q", got)
	}
}

// TestRouletteTwoGroupsInterleaved 两个群同时开局、交替开火，互不串台。
func TestRouletteTwoGroupsInterleaved(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_ZA")
	h.markRecvAll(t, "G_ZB")
	wait := 5 * time.Second

	type table struct {
		group   string
		users   []string
		other   []string
		playing bool
	}
	tables := []*table{
		{group: "G_ZA", users: []string{"U_ZA1", "U_ZA2"}, other: []string{"U_ZB1", "U_ZB2"}},
		{group: "G_ZB", users: []string{"U_ZB1", "U_ZB2"}, other: []string{"U_ZA1", "U_ZA2"}},
	}
	for _, tb := range tables {
		h.say(t, tb.group, tb.users[0], "创建轮盘赌", wait)
		h.say(t, tb.group, tb.users[1], "加入轮盘赌", wait)
		if got := h.say(t, tb.group, tb.users[0], "开始轮盘赌", wait); !strings.Contains(got, "现在请") {
			t.Fatalf("%s 开局: %q", tb.group, got)
		}
		tb.playing = true
	}

	for round := 0; round < 4; round++ {
		for _, tb := range tables {
			if !tb.playing {
				continue
			}
			reply := ""
			for _, u := range tb.users {
				r := h.say(t, tb.group, u, "开火", wait)
				if strings.Contains(r, "未轮到你开火") {
					continue
				}
				reply = r
				break
			}
			if reply == "" {
				t.Fatalf("%s 第 %d 轮没有有效回复", tb.group, round+1)
			}
			// 一局结束时插件会连发两条（结果 + 真心话/大冒险），
			// 把残留读掉，免得下一轮读到别人的消息。
			if strings.Contains(reply, "死了") || strings.Contains(reply, "击毙") {
				t.Logf("%s 在第 %d 轮结束: %s", tb.group, round+1, oneLine(reply))
				h.drain(250 * time.Millisecond)
				tb.playing = false
				continue
			}
			for _, stranger := range tb.other {
				if strings.Contains(reply, stranger) {
					t.Fatalf("%s 的回复串到了别的群: %q", tb.group, reply)
				}
			}
			t.Logf("%s 第 %d 轮: %s", tb.group, round+1, oneLine(reply))
		}
	}

	// 最后确认两边都还能独立开新局（没有互相把会话搞坏）。
	// 4 轮不一定打完（6 格 1 弹，可能全是空枪），先把还在进行的局终止掉。
	for _, tb := range tables {
		if tb.playing {
			if got := h.say(t, tb.group, tb.users[0], "终止轮盘赌", wait); !strings.Contains(got, "已终止") {
				t.Fatalf("%s 创建者终止失败: %q", tb.group, got)
			}
			tb.playing = false
		}
		h.drain(250 * time.Millisecond)
		if got := h.say(t, tb.group, tb.users[0], "创建轮盘赌", wait); !strings.Contains(got, "1位玩家") {
			t.Fatalf("%s 结束后重开失败: %q", tb.group, got)
		}
	}
}

// TestRouletteFireBeforeStart 未开局时开火要有提示。
func TestRouletteFireBeforeStart(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RS2")

	h.say(t, "G_RS2", "U_RS2A", "创建轮盘赌", 5*time.Second)
	if got := h.say(t, "G_RS2", "U_RS2A", "开火", 5*time.Second); !strings.Contains(got, "还没开始") {
		t.Fatalf("未开局开火: %q", got)
	}
}

// drain 把已经发出的消息读完（不关心内容），避免下一次断言读到上一条。
func (h *harness) drain(idle time.Duration) {
	for {
		select {
		case <-h.fp.Sent:
		case <-time.After(idle):
			return
		}
	}
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " / ")
	if len([]rune(s)) > 70 {
		r := []rune(s)
		return string(r[:70]) + "..."
	}
	return s
}
