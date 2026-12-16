package tarot

// 牌阵解析的回归用例：曾经因为捕获组数错位，"塔罗牌阵四要素"永远查不到。

import (
	"testing"
)

func TestParseFormation(t *testing.T) {
	cases := []struct {
		raw      string
		cardType string
		name     string
		ok       bool
	}{
		{"塔罗牌阵四要素", "塔罗", "四要素", true},
		{"塔罗牌阵圣三角", "塔罗", "圣三角", true},
		{"大阿卡纳牌阵时间之流", "大阿卡纳", "时间之流", true},
		{"大阿尔卡纳牌阵马蹄", "大阿尔卡纳", "马蹄", true},
		{"小阿卡纳牌阵六芒星", "小阿卡纳", "六芒星", true},
		{"混合牌阵吉普赛十字", "混合", "吉普赛十字", true},
		{"塔罗牌阵 五牌阵", "塔罗", "五牌阵", true},
		{"塔罗牌阵：五牌阵", "塔罗", "五牌阵", true},
		{"塔罗牌阵", "", "", false},
		{"抽塔罗牌", "", "", false},
	}
	for _, c := range cases {
		cardType, name, ok := parseFormation(c.raw)
		if ok != c.ok || cardType != c.cardType || name != c.name {
			t.Fatalf("parseFormation(%q) = (%q,%q,%v)，want (%q,%q,%v)",
				c.raw, cardType, name, ok, c.cardType, c.name, c.ok)
		}
	}
}

// 内置元数据里的每个牌阵都必须能被解析出来（保证"列表里有、却说找不到"不会再发生）。
func TestEveryFormationParseable(t *testing.T) {
	if err := loadMeta(); err != nil {
		t.Fatalf("loadMeta: %v", err)
	}
	if len(formationMap) == 0 {
		t.Fatal("formation.json 为空")
	}
	for name := range formationMap {
		_, got, ok := parseFormation("塔罗牌阵" + name)
		if !ok || got != name {
			t.Fatalf("牌阵 %q 解析失败：got %q ok=%v", name, got, ok)
		}
	}
}
