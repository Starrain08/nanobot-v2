package roulette

import "testing"

// 空枪：轮到下一位，弹夹少一格，人不变。
func TestResolveFireBlank(t *testing.T) {
	ammo := []int{0, 1}
	users := []int64{1, 2}
	res := resolveFire(&ammo, &users)
	if res.kind != fireBlank || res.next != 2 {
		t.Fatalf("res=%+v", res)
	}
	if len(ammo) != 1 || len(users) != 2 {
		t.Fatalf("ammo=%v users=%v", ammo, users)
	}
	if users[0] != 2 || users[1] != 1 {
		t.Fatalf("轮转不对: %v", users)
	}
}

// 中弹：开枪者出局。
func TestResolveFireBullet(t *testing.T) {
	ammo := []int{1, 0, 0}
	users := []int64{7, 8}
	res := resolveFire(&ammo, &users)
	if res.kind != fireBullet || res.victim != 7 {
		t.Fatalf("res=%+v", res)
	}
}

// 只剩最后一格：上游规则是"反手击毙下一个人"，开枪者活下来。
func TestResolveFireLastChamberKillsNext(t *testing.T) {
	ammo := []int{1}
	users := []int64{11, 22}
	res := resolveFire(&ammo, &users)
	if res.kind != fireLastChamber {
		t.Fatalf("kind=%v, want fireLastChamber", res.kind)
	}
	if res.victim != 22 {
		t.Fatalf("应当击毙下一位玩家 22，得到 %d", res.victim)
	}
	if users[0] != 11 {
		t.Fatalf("开枪者不该出局: %v", users)
	}
}

// 三人局同理：击毙的是 users[1]。
func TestResolveFireLastChamberThreePlayers(t *testing.T) {
	ammo := []int{1}
	users := []int64{1, 2, 3}
	res := resolveFire(&ammo, &users)
	if res.kind != fireLastChamber || res.victim != 2 {
		t.Fatalf("res=%+v", res)
	}
}
