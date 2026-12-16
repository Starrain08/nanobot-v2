package gif

// 制图指令的误触发回归：上游要求消息以 @某人 / 图片 / 5-11 位数字结尾，
// 否则"你的意思是…""需要我帮忙吗"这类正常聊天会被当成制图指令。

import (
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

func makeCtx(selfID int64, text string, extra ...message.Segment) *zero.Ctx {
	segs := message.Message{message.Text(text)}
	segs = append(segs, extra...)
	return &zero.Ctx{Event: &zero.Event{SelfID: selfID, Message: segs}}
}

var (
	testAt  = message.Segment{Type: "at", Data: map[string]string{"qq": "42"}}
	testImg = message.Segment{Type: "image", Data: map[string]string{"file": "a.png"}}
)

func TestGifRuleNoFalseTrigger(t *testing.T) {
	for _, text := range []string{
		"吃饭了", "需要我帮忙吗", "转发了这条消息",
		"滚出去", "顶不住了", "怀旧服开了", "捶胸口", "吞口水",
		"摸着石头过河", "扔了吧", "踩到我了",
		"你的意思是，学医可以和元气青梅一起工作？",
		"你的老婆真棒", // 没有目标，不触发
		"吃了没",
	} {
		if kw, _, ok := matchGifCommand(makeCtx(1, text)); ok {
			if _, _, tok := gifTarget(makeCtx(1, text)); !tok {
				continue // 匹配到命令词但没有目标：gifRule 不会放行
			}
			t.Fatalf("%q 被误判为制图指令（%s）", text, kw)
		}
	}
}

func TestGifRuleMatchesRealCommands(t *testing.T) {
	cases := []struct {
		text  string
		extra []message.Segment
		kw    string
		rest  string
	}{
		{"摸", []message.Segment{testAt}, "摸", ""},
		{"摸 123456", nil, "摸", "123456"},
		{"你的 老婆真棒 123456", nil, "你的", "老婆真棒 123456"},
		{"阿尼亚喜欢 这个 123456", nil, "阿尼亚喜欢", "这个 123456"},
		{"灰度", []message.Segment{testImg}, "灰度", ""},
		{"prpr", []message.Segment{testAt}, "prpr", ""},
	}
	for _, c := range cases {
		ctx := makeCtx(1, c.text, c.extra...)
		kw, rest, ok := matchGifCommand(ctx)
		if !ok || kw != c.kw || rest != c.rest {
			t.Fatalf("%q → (%q,%q,%v)，want (%q,%q,true)", c.text, kw, rest, ok, c.kw, c.rest)
		}
		if _, _, tok := gifTarget(ctx); !tok {
			t.Fatalf("%q 应识别到目标", c.text)
		}
	}
}

func TestGifRuleRequiresTarget(t *testing.T) {
	if gifRule(makeCtx(1, "你的意思是")) {
		t.Fatal("没有目标不该触发")
	}
	if !gifRule(makeCtx(1, "摸", testAt)) {
		t.Fatal("摸 @某人 应触发")
	}
}
