package core

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAlgorithmRegistryAndCategories(t *testing.T) {
	all := ListAlgorithms()
	if len(all) != 10 {
		t.Fatalf("算法数量 = %d, want 10", len(all))
	}
	var classical, pq int
	for _, a := range all {
		switch a.Family {
		case "经典非对称":
			classical++
		case "后量子":
			pq++
		default:
			t.Fatalf("算法 %s family = %q", a.ID, a.Family)
		}
		if got, ok := Lookup(strings.ToUpper(a.ID)); !ok || got != a {
			t.Fatalf("Lookup(%q) 大小写不敏感失败", a.ID)
		}
	}
	if classical != 5 || pq != 5 {
		t.Fatalf("经典=%d 后量子=%d, want 5/5", classical, pq)
	}
	for _, id := range []string{"ml-dsa-44", "ml-dsa-65", "ml-dsa-87", "slh-dsa-sha2-128s", "slh-dsa-sha2-128f"} {
		if a, ok := Lookup(id); !ok || a.Family != "后量子" {
			t.Fatalf("后量子算法 %q 未注册", id)
		}
	}
}

// 每个算法都要走完整流程：生成密钥 → 对文件摘要签名 → 验证通过 → 篡改文件失败 →
// 篡改签名失败 → 信封 JSON 往返后仍可验证。
func TestAllAlgorithmsSignVerifyFile(t *testing.T) {
	fileData := []byte("nanobot esign test payload\x00\x01\xff")
	for _, alg := range ListAlgorithms() {
		alg := alg
		t.Run(alg.ID, func(t *testing.T) {
			pub, priv, err := alg.KeyGen()
			if err != nil {
				t.Fatalf("KeyGen: %v", err)
			}
			if alg.PublicKeyBytes > 0 && len(pub) != alg.PublicKeyBytes {
				t.Fatalf("public key len=%d want %d", len(pub), alg.PublicKeyBytes)
			}
			if err := alg.ValidatePublicKey(pub); err != nil {
				t.Fatalf("ValidatePublicKey: %v", err)
			}
			key := &KeyRecord{
				KeyID:      "K0123456789AB",
				OwnerUID:   42,
				Algorithm:  alg.ID,
				PublicKey:  base64.StdEncoding.EncodeToString(pub),
				PrivateKey: base64.StdEncoding.EncodeToString(priv),
			}
			env, err := SignData(key, "sample.bin", fileData)
			if err != nil {
				t.Fatalf("SignData: %v", err)
			}
			sig, _ := base64.StdEncoding.DecodeString(env.Signature)
			if alg.SignatureBytes > 0 && len(sig) != alg.SignatureBytes {
				t.Fatalf("signature len=%d want %d", len(sig), alg.SignatureBytes)
			}

			// JSON 文件往返
			raw, err := MarshalEnvelope(env)
			if err != nil {
				t.Fatal(err)
			}
			parsed, _, _, _, err := ParseEnvelope(raw)
			if err != nil {
				t.Fatalf("ParseEnvelope: %v", err)
			}
			ok, match, err := VerifyData(parsed, fileData)
			if err != nil || !match || !ok {
				t.Fatalf("VerifyData valid: ok=%v match=%v err=%v", ok, match, err)
			}

			// 篡改文件内容（同长度）
			tampered := append([]byte(nil), fileData...)
			tampered[0] ^= 1
			ok, match, err = VerifyData(parsed, tampered)
			if err != nil || match || ok {
				t.Fatalf("tampered file: ok=%v match=%v err=%v", ok, match, err)
			}

			// 篡改签名（保持 base64 / 长度合法）
			badSig := append([]byte(nil), sig...)
			badSig[len(badSig)/2] ^= 0xff
			badEnv := *parsed
			badEnv.Signature = base64.StdEncoding.EncodeToString(badSig)
			ok, match, err = VerifyData(&badEnv, fileData)
			if err == nil && (ok || !match) {
				t.Fatalf("tampered signature: ok=%v match=%v err=%v", ok, match, err)
			}
			_ = ok
		})
	}
}

func TestEnvelopeValidationRejectsMalformed(t *testing.T) {
	key := &KeyRecord{KeyID: "K0123456789AB", Algorithm: "ed25519"}
	a, _ := Lookup("ed25519")
	pk, sk, err := a.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	key.PublicKey = base64.StdEncoding.EncodeToString(pk)
	key.PrivateKey = base64.StdEncoding.EncodeToString(sk)
	env, err := SignData(key, "a.txt", []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(env)

	cases := map[string]func(*Envelope){
		"bad format":     func(e *Envelope) { e.Format = "other" },
		"bad algorithm":  func(e *Envelope) { e.Algorithm = "md5" },
		"bad hash":       func(e *Envelope) { e.SHA256 = "zz" },
		"bad public key": func(e *Envelope) { e.PublicKey = "!!!" },
		"bad signature":  func(e *Envelope) { e.Signature = "!!!" },
		"short pub":      func(e *Envelope) { e.PublicKey = base64.StdEncoding.EncodeToString([]byte("x")) },
		"negative size":  func(e *Envelope) { e.FileSize = -1 },
	}
	for name, mutate := range cases {
		var e Envelope
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		mutate(&e)
		b, _ := json.Marshal(&e)
		if _, _, _, _, err := ParseEnvelope(b); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if _, _, _, _, err := ParseEnvelope([]byte("not json")); err == nil {
		t.Error("invalid json should fail")
	}
}

func TestStoreKeysSignaturesAndPersistence(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	ed, _ := Lookup("ed25519")
	ml, _ := Lookup("ml-dsa-44")

	key, err := st.CreateKey(1001, ed, "日常")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if !strings.HasPrefix(key.KeyID, "K") || len(key.KeyID) != 13 {
		t.Fatalf("unexpected key id %q", key.KeyID)
	}
	// 私钥必须保存在私有目录，不出现在列表里。
	if key.PrivateKey == "" || key.PublicKey == "" {
		t.Fatal("stored key missing material")
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatalf("state.json not written: %v", err)
	}
	keys, err := st.ListKeys(1001)
	if err != nil || len(keys) != 1 {
		t.Fatalf("ListKeys len=%d err=%v", len(keys), err)
	}
	if keys[0].PrivateKey != "" {
		t.Fatal("ListKeys leaked private key")
	}
	// 其他用户看不到/不能删除这把密钥。
	if other, _ := st.ListKeys(2002); len(other) != 0 {
		t.Fatal("other owner should not list key")
	}
	if err := st.DeleteKey(2002, key.KeyID); err == nil {
		t.Fatal("other owner should not delete key")
	}

	// 签名 / 保存 / 重启后仍可读取验证。
	env, err := SignData(key, "photo.png", []byte("picture-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	sigRec, err := st.SaveEnvelope(1001, env)
	if err != nil {
		t.Fatalf("SaveEnvelope: %v", err)
	}
	if !strings.HasPrefix(sigRec.SigID, "S") || len(sigRec.SigID) != 13 {
		t.Fatalf("unexpected sig id %q", sigRec.SigID)
	}
	// 同一个 .sig 重复保存应幂等。
	again, err := st.ImportEnvelope(2002, mustEnvelopeBytes(t, env))
	if err != nil || again.SigID != sigRec.SigID {
		t.Fatalf("ImportEnvelope duplicate: id=%v err=%v", again, err)
	}

	st2 := NewStore(dir)
	got, ok, err := st2.GetSignature(sigRec.SigID)
	if err != nil || !ok {
		t.Fatalf("GetSignature after reload: ok=%v err=%v", ok, err)
	}
	verified, match, err := VerifyData(&got.Envelope, []byte("picture-bytes"))
	if err != nil || !verified || !match {
		t.Fatalf("verify reloaded signature: ok=%v match=%v err=%v", verified, match, err)
	}

	// 删除密钥后，已经签出的信封仍可验签（公钥在信封里）。
	if err := st2.DeleteKey(1001, key.KeyID); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	got, ok, err = st2.GetSignature(sigRec.SigID)
	if err != nil || !ok {
		t.Fatalf("signature should survive key deletion: ok=%v err=%v", ok, err)
	}
	verified, match, err = VerifyData(&got.Envelope, []byte("picture-bytes"))
	if err != nil || !verified || !match {
		t.Fatalf("verify after key deletion: ok=%v match=%v err=%v", verified, match, err)
	}
	// 验证仍可使用 ML-DSA 保存签名。
	key2, err := st2.CreateKey(1001, ml, "pq")
	if err != nil {
		t.Fatal(err)
	}
	env2, err := SignData(key2, "pq.txt", []byte("post-quantum"))
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := st2.SaveEnvelope(1001, env2)
	if err != nil {
		t.Fatal(err)
	}
	rec2, _, _ = st2.GetSignature(rec2.SigID)
	if v, m, err := VerifyData(&rec2.Envelope, []byte("post-quantum")); err != nil || !v || !m {
		t.Fatalf("verify mldsa saved signature: ok=%v match=%v err=%v", v, m, err)
	}
	if recs, _ := st2.ListSignatures(1001, 10); len(recs) != 2 {
		t.Fatalf("ListSignatures len=%d want 2", len(recs))
	}
}

func mustEnvelopeBytes(t *testing.T, env *Envelope) []byte {
	t.Helper()
	raw, err := MarshalEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// 整文件模式：直接把完整文件字节交给算法签名，验证时也必须重新读取完整文件。
func TestWholeFileModeAllAlgorithms(t *testing.T) {
	fileData := []byte("whole-file-mode payload: 0123456789abcdef")
	for _, alg := range ListAlgorithms() {
		alg := alg
		t.Run(alg.ID, func(t *testing.T) {
			pub, priv, err := alg.KeyGen()
			if err != nil {
				t.Fatal(err)
			}
			key := &KeyRecord{
				KeyID:      "K0123456789AB",
				OwnerUID:   7,
				Algorithm:  alg.ID,
				PublicKey:  base64.StdEncoding.EncodeToString(pub),
				PrivateKey: base64.StdEncoding.EncodeToString(priv),
			}
			env, err := SignWholeFile(key, "whole.bin", fileData)
			if err != nil {
				t.Fatalf("SignWholeFile: %v", err)
			}
			if env.Mode != ModeFile {
				t.Fatalf("mode=%q want %q", env.Mode, ModeFile)
			}
			raw, err := MarshalEnvelope(env)
			if err != nil {
				t.Fatal(err)
			}
			parsed, _, _, _, err := ParseEnvelope(raw)
			if err != nil {
				t.Fatalf("ParseEnvelope: %v", err)
			}
			ok, match, err := VerifyData(parsed, fileData)
			if err != nil || !ok || !match {
				t.Fatalf("VerifyData whole valid: ok=%v match=%v err=%v", ok, match, err)
			}
			// 同长度篡改一个字节：摘要不匹配 → 失败
			bad := append([]byte(nil), fileData...)
			bad[len(bad)/2] ^= 0x40
			ok, match, err = VerifyData(parsed, bad)
			if err != nil || ok || match {
				t.Fatalf("VerifyData whole tampered: ok=%v match=%v err=%v", ok, match, err)
			}
			// 篡改签名但保持内容一致：密码学验签失败
			sig, _ := base64.StdEncoding.DecodeString(parsed.Signature)
			badSig := append([]byte(nil), sig...)
			badSig[len(badSig)/2] ^= 0x80
			badEnv := *parsed
			badEnv.Signature = base64.StdEncoding.EncodeToString(badSig)
			ok, match, err = VerifyData(&badEnv, fileData)
			if err != nil || ok || !match {
				t.Fatalf("VerifyData whole bad sig: ok=%v match=%v err=%v", ok, match, err)
			}
			// 模式不匹配：整文件信封不能按摘要模式验证
			h, s := HashBytes(fileData)
			if _, _, err := VerifyHash(parsed, h, s); err == nil {
				t.Fatal("VerifyHash should reject file-mode envelope")
			}
		})
	}
}

// 旧版信封没有 mode 字段，兼容按 hash 模式验签。
func TestLegacyEnvelopeWithoutModeIsHash(t *testing.T) {
	alg, _ := Lookup("ed25519")
	pk, sk, err := alg.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	key := &KeyRecord{KeyID: "K0123456789AB", Algorithm: alg.ID, PublicKey: base64.StdEncoding.EncodeToString(pk), PrivateKey: base64.StdEncoding.EncodeToString(sk)}
	data := []byte("legacy file")
	h, s := HashBytes(data)
	sig, err := alg.Sign(sk, DigestMessage(alg.ID, h, s))
	if err != nil {
		t.Fatal(err)
	}
	env := &Envelope{
		Format: EnvelopeFormat, Algorithm: alg.ID, KeyID: key.KeyID,
		PublicKey: key.PublicKey, FileName: "legacy.bin", FileSize: s, SHA256: h,
		Signature: base64.StdEncoding.EncodeToString(sig),
	}
	ok, match, err := VerifyData(env, data)
	if err != nil || !ok || !match {
		t.Fatalf("legacy verify: ok=%v match=%v err=%v", ok, match, err)
	}
}

// 单用户密钥数量与标签长度限制已放开：25 把密钥 + 超长标签都应成功。
func TestStoreKeyCountAndLabelLimitsLifted(t *testing.T) {
	st := NewStore(t.TempDir())
	alg, _ := Lookup("ed25519")
	longLabel := strings.Repeat("超长标签-", 50)
	for i := 0; i < 25; i++ {
		label := longLabel
		if i > 0 {
			label = fmt.Sprintf("key-%d-%s", i, longLabel)
		}
		rec, err := st.CreateKey(1234, alg, label)
		if err != nil {
			t.Fatalf("CreateKey #%d: %v", i+1, err)
		}
		if i == 0 && rec.Label != longLabel {
			t.Fatalf("long label was truncated or modified: len=%d", len(rec.Label))
		}
	}
	keys, err := st.ListKeys(1234)
	if err != nil || len(keys) != 25 {
		t.Fatalf("ListKeys len=%d err=%v, want 25", len(keys), err)
	}
}
