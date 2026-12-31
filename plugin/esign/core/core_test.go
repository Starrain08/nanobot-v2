package core

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		"bad hash":       func(e *Envelope) { e.Digest = "zz" },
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
		Format: LegacyEnvelopeFormat, Algorithm: alg.ID, KeyID: key.KeyID,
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

// 标准 prehash 模式：HashML-DSA / HashSLH-DSA / Ed25519ph / 标准 ECDSA-RSA，
// 覆盖 SHA-256/384/512 以及文件元数据、时间、nonce 的 v2 信封。
func TestStandardPrehashAllAlgorithmsAndHashes(t *testing.T) {
	data := []byte("metadata and standard prehash test payload")
	for _, alg := range ListAlgorithms() {
		alg := alg
		t.Run(alg.ID, func(t *testing.T) {
			pub, priv, err := alg.KeyGen()
			if err != nil {
				t.Fatal(err)
			}
			key := &KeyRecord{
				KeyID: "K0123456789AB", OwnerUID: 9, Algorithm: alg.ID,
				PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv),
			}
			for _, hname := range []string{HashSHA256, HashSHA384, HashSHA512} {
				hashHex, size, err := HashBytesWithAlg(data, hname)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now().Unix()
				nonceBytes := make([]byte, 16)
				if _, err := rand.Read(nonceBytes); err != nil {
					t.Fatal(err)
				}
				env, err := SignArtifact(SignParams{
					Key: key, Mode: ModeHash, Prehash: PrehashStandard, HashAlg: hname,
					FileName: "doc.txt", ContentType: "text/plain", FileSize: size, Digest: hashHex,
					IssuedAt: now, ExpiresAt: now + 3600, Nonce: hex.EncodeToString(nonceBytes),
				})
				if err != nil {
					t.Fatalf("SignArtifact standard %s: %v", hname, err)
				}
				if env.Format != EnvelopeFormat || env.Prehash != PrehashStandard || env.HashAlg != hname {
					t.Fatalf("unexpected envelope metadata: format=%s prehash=%s hash=%s", env.Format, env.Prehash, env.HashAlg)
				}
				if env.KeyFingerprint != Fingerprint(pub) {
					t.Fatal("key fingerprint mismatch")
				}
				raw, err := MarshalEnvelope(env)
				if err != nil {
					t.Fatal(err)
				}
				parsed, _, _, _, err := ParseEnvelope(raw)
				if err != nil {
					t.Fatalf("ParseEnvelope: %v", err)
				}
				res, err := VerifyArtifact(parsed, nil, hashHex, size, "doc.txt", "text/plain")
				if err != nil || !res.CryptoValid || !res.ContentMatch || !res.MetadataMatch || res.Legacy {
					t.Fatalf("VerifyArtifact standard: %+v err=%v", res, err)
				}
				// 元数据被改动：metadata match 失败，不能验证通过
				res, err = VerifyArtifact(parsed, nil, hashHex, size, "renamed.txt", "text/plain")
				if err != nil || res.CryptoValid || res.MetadataMatch {
					t.Fatalf("metadata mismatch should fail: %+v err=%v", res, err)
				}
				// 若强行改信封里的文件名而不改签名，元数据签名失败
				bad := *parsed
				bad.FileName = "renamed.txt"
				res, err = VerifyArtifact(&bad, nil, hashHex, size, "renamed.txt", "text/plain")
				if err != nil || res.CryptoValid {
					t.Fatalf("tampered manifest should fail signature: %+v err=%v", res, err)
				}
			}
		})
	}
}

// 整文件模式也必须同时验证整文件签名与元数据签名。
func TestWholeFileV2MetadataAndStandardPrehash(t *testing.T) {
	data := []byte("whole-file-v2-metadata-payload")
	alg, _ := Lookup("ml-dsa-65")
	pub, priv, err := alg.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	key := &KeyRecord{KeyID: "K0123456789AB", OwnerUID: 5, Algorithm: alg.ID, PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
	now := time.Now().Unix()
	nonce, _ := RandomNonce()
	env, err := SignArtifact(SignParams{
		Key: key, Mode: ModeFile, Prehash: PrehashStandard, HashAlg: HashSHA512,
		FileName: "photo.png", ContentType: "image/png", FileSize: int64(len(data)), Data: data,
		IssuedAt: now, ExpiresAt: now + 600, Nonce: nonce,
	})
	if err != nil {
		t.Fatal(err)
	}
	digest, _, _ := HashBytesWithAlg(data, HashSHA512)
	res, err := VerifyArtifact(env, data, digest, int64(len(data)), "photo.png", "image/png")
	if err != nil || !res.CryptoValid || !res.ContentMatch || !res.MetadataMatch {
		t.Fatalf("whole v2 valid: %+v err=%v", res, err)
	}
	// 改文件名：元数据不匹配
	res, _ = VerifyArtifact(env, data, digest, int64(len(data)), "other.png", "image/png")
	if res.CryptoValid || res.MetadataMatch {
		t.Fatalf("whole v2 rename should fail: %+v", res)
	}
	// 改信封文件名（保持签名不动）：元数据签名不通过
	badName := *env
	badName.FileName = "other.png"
	res, _ = VerifyArtifact(&badName, data, digest, int64(len(data)), "other.png", "image/png")
	if res.CryptoValid {
		t.Fatal("tampered manifest filename should fail metadata signature")
	}
	// 改文件内容：内容与整文件签名失败
	tampered := append([]byte(nil), data...)
	tampered[0] ^= 1
	badDigest, _, _ := HashBytesWithAlg(tampered, HashSHA512)
	res, _ = VerifyArtifact(env, tampered, badDigest, int64(len(tampered)), "photo.png", "image/png")
	if res.CryptoValid || res.ContentMatch {
		t.Fatalf("whole v2 tampered content should fail: %+v", res)
	}
}

// 设置、信任列表与重放记录持久化。
func TestStoreSettingsTrustAndReplay(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	def, err := st.GetSettings(123)
	if err != nil || def.HashAlg != HashSHA256 || def.Prehash != PrehashLegacy || def.KeyTrust != KeyTrustStrict || def.Replay != ReplayStrict || def.TTLSeconds != DefaultTTLSeconds {
		t.Fatalf("default settings unexpected: %+v err=%v", def, err)
	}
	cfg := ScopeSettings{HashAlg: "SHA-512", Prehash: "standard", KeyTrust: "首次信任", Replay: "strict", TTLSeconds: 3600}
	if err := st.SaveSettings(123, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	st2 := NewStore(dir)
	got, err := st2.GetSettings(123)
	if err != nil || got.HashAlg != HashSHA512 || got.Prehash != PrehashStandard || got.KeyTrust != KeyTrustTOFU || got.TTLSeconds != 3600 {
		t.Fatalf("settings after reload: %+v err=%v", got, err)
	}

	// 生成密钥自动信任本人
	alg, _ := Lookup("ed25519")
	k, err := st2.CreateKey(55, alg, "")
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, _ := base64.StdEncoding.DecodeString(k.PublicKey)
	fp := Fingerprint(pubBytes)
	if ok, conflict, err := st2.IsTrusted(55, fp, k.KeyID); err != nil || !ok || conflict {
		t.Fatalf("own generated key should be auto trusted: ok=%v conflict=%v err=%v", ok, conflict, err)
	}
	if ok, _, _ := st2.IsTrusted(56, fp, k.KeyID); ok {
		t.Fatal("other user should not inherit trust")
	}
	// 显式信任外部密钥，并检查 keyID↔fingerprint 绑定冲突
	otherFP := "0123456789ABCDEF"
	if err := st2.TrustKey(56, otherFP, "KABCDEF012345", "ml-dsa-65"); err != nil {
		t.Fatal(err)
	}
	if ok, conflict, _ := st2.IsTrusted(56, otherFP, "KABCDEF012345"); !ok || conflict {
		t.Fatal("explicit trust failed")
	}
	if _, conflict, _ := st2.IsTrusted(56, "FEDCBA9876543210", "KABCDEF012345"); !conflict {
		t.Fatal("reused keyID with different fingerprint should report conflict")
	}
	if err := st2.TrustKey(56, "FEDCBA9876543210", "KABCDEF012345", ""); err == nil {
		t.Fatal("trusting different fp with same keyID should fail")
	}
	if list, _ := st2.ListTrusted(56); len(list) != 1 {
		t.Fatalf("ListTrusted len=%d", len(list))
	}
	if err := st2.UntrustKey(56, "KABCDEF012345"); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := st2.IsTrusted(56, otherFP, ""); ok {
		t.Fatal("untrust failed")
	}

	// 已用签名记录持久化 + 过期清理
	if used, _ := st2.IsSignatureUsed(100, 1, "S0123456789AB"); used {
		t.Fatal("new sig should not be used")
	}
	now := time.Now().Unix()
	if already, err := st2.MarkSignatureUsed(100, 1, "S0123456789AB", now+3600, now); err != nil || already {
		t.Fatalf("first mark: already=%v err=%v", already, err)
	}
	if already, err := st2.MarkSignatureUsed(100, 1, "S0123456789AB", now+3600, now); err != nil || !already {
		t.Fatalf("second mark should be replay: already=%v err=%v", already, err)
	}
	if used, _ := st2.IsSignatureUsed(100, 1, "S0123456789AB"); !used {
		t.Fatal("used should persist")
	}
	if used, _ := st2.IsSignatureUsed(101, 1, "S0123456789AB"); used {
		t.Fatal("different scope should be independent")
	}
	// 同一作用域，另一个用户可以各自验证一次；同一用户再次验证仍被拒绝。
	if already, err := st2.MarkSignatureUsed(100, 2, "S0123456789AB", now+3600, now); err != nil || already {
		t.Fatalf("second user in same scope should have independent replay quota: already=%v err=%v", already, err)
	}
	if already, err := st2.MarkSignatureUsed(100, 2, "S0123456789AB", now+3600, now); err != nil || !already {
		t.Fatalf("second user second verification should be replay: already=%v err=%v", already, err)
	}
	if used, _ := st2.IsSignatureUsed(100, 1, "S0123456789AB"); !used {
		t.Fatal("first user record should remain used")
	}
	// 过期记录自动清理
	if already, err := st2.MarkSignatureUsed(100, 1, "S0123456789AB", now+3600, now+7200); err != nil || already {
		t.Fatalf("expired used record should be pruned: already=%v err=%v", already, err)
	}
}

// 无限有效期：ExpiresAt=0 表示永久有效，纳入元数据签名；重放记录不自动过期。
func TestInfiniteValidityAndCustomTTLParsing(t *testing.T) {
	cfg := ScopeSettings{TTLSeconds: TTLInfinite}
	if err := cfg.Normalize(); err != nil || cfg.TTLSeconds != TTLInfinite {
		t.Fatalf("infinite TTL normalize: cfg=%+v err=%v", cfg, err)
	}
	cfg = ScopeSettings{TTLSeconds: 365 * 86400}
	if err := cfg.Normalize(); err != nil || cfg.TTLSeconds != 365*86400 {
		t.Fatalf("custom 365d TTL normalize: cfg=%+v err=%v", cfg, err)
	}
	cfg = ScopeSettings{TTLSeconds: 30}
	if err := cfg.Normalize(); err == nil {
		t.Fatal("TTL below 60s should fail")
	}

	alg, _ := Lookup("ed25519")
	pub, priv, err := alg.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	key := &KeyRecord{KeyID: "K0123456789AB", OwnerUID: 7, Algorithm: alg.ID,
		PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
	data := []byte("never expiring signature payload")
	digest, size, _ := HashBytesWithAlg(data, HashSHA512)
	now := time.Now().Unix()
	env, err := SignArtifact(SignParams{Key: key, Mode: ModeHash, Prehash: PrehashStandard, HashAlg: HashSHA512,
		FileName: "forever.txt", ContentType: "text/plain", FileSize: size, Digest: digest,
		IssuedAt: now - 10*365*86400, ExpiresAt: 0, Nonce: "0123456789abcdef0123456789abcdef"})
	if err != nil {
		t.Fatalf("SignArtifact infinite: %v", err)
	}
	if env.ExpiresAt != 0 {
		t.Fatalf("ExpiresAt=%d want 0", env.ExpiresAt)
	}
	raw, _ := MarshalEnvelope(env)
	parsed, _, _, _, err := ParseEnvelope(raw)
	if err != nil {
		t.Fatalf("ParseEnvelope infinite: %v", err)
	}
	res, err := VerifyArtifact(parsed, nil, digest, size, "forever.txt", "text/plain")
	if err != nil || !res.CryptoValid || !res.MetadataMatch || !res.ContentMatch {
		t.Fatalf("VerifyArtifact infinite: %+v err=%v", res, err)
	}
	// 把 ExpiresAt 改为未来时间但不重签：元数据签名必须失败。
	bad := *parsed
	bad.ExpiresAt = now + 3600
	res, err = VerifyArtifact(&bad, nil, digest, size, "forever.txt", "text/plain")
	if err != nil || res.CryptoValid {
		t.Fatalf("tampered ExpiresAt should fail metadata signature: %+v err=%v", res, err)
	}
	// 外部兼容签名也支持永久有效。
	envExt, err := SignExternal(key, "forever.txt", "text/plain", HashSHA256, data, now, 0, "0123456789abcdef0123456789abcdef")
	if err != nil || envExt.ExpiresAt != 0 {
		t.Fatalf("SignExternal infinite: env=%+v err=%v", envExt, err)
	}
	// 重放记录 expiresAt=0 永不过期、不会被清理。
	dir := t.TempDir()
	st := NewStore(dir)
	if already, err := st.MarkSignatureUsed(9, 7, "S0123456789AB", 0, now); err != nil || already {
		t.Fatalf("mark infinite used: already=%v err=%v", already, err)
	}
	if used, _ := st.IsSignatureUsed(9, 7, "S0123456789AB"); !used {
		t.Fatal("infinite used record should stay used")
	}
	// 即使经过很久并触发清理，永久记录仍存在。
	if already, err := st.MarkSignatureUsed(9, 7, "S0123456789AB", 0, now+100*365*86400); err != nil || !already {
		t.Fatalf("infinite used record should not be pruned: already=%v err=%v", already, err)
	}
}

// 签名者/签名群聊溯源信息纳入独立模式元数据签名保护。
func TestSignerProvenanceSigned(t *testing.T) {
	alg, _ := Lookup("ed25519")
	pub, priv, err := alg.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	key := &KeyRecord{KeyID: "K0123456789AB", OwnerUID: 42, Algorithm: alg.ID,
		PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
	data := []byte("provenance signed payload")
	digest, size, _ := HashBytesWithAlg(data, HashSHA256)
	now := time.Now().Unix()
	env, err := SignArtifact(SignParams{
		Key: key, Mode: ModeHash, Prehash: PrehashLegacy, HashAlg: HashSHA256,
		FileName: "prov.txt", ContentType: "text/plain", FileSize: size, Digest: digest,
		IssuedAt: now, ExpiresAt: now + 3600, Nonce: "0123456789abcdef0123456789abcdef",
		SignerUID: 42, SignerName: "签名者甲", SignGroupID: 123456789, SignGroupName: "测试签名群",
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.SignerUID != 42 || env.SignerName != "签名者甲" || env.SignGroupID != 123456789 || env.SignGroupName != "测试签名群" {
		t.Fatalf("provenance fields not stored: %+v", env)
	}
	if !strings.Contains(string(env.ManifestBytes()), `"signer_name":"签名者甲"`) {
		t.Fatalf("manifest missing provenance: %s", env.ManifestBytes())
	}
	res, err := VerifyArtifact(env, nil, digest, size, "prov.txt", "text/plain")
	if err != nil || !res.CryptoValid {
		t.Fatalf("verify provenance envelope: %+v err=%v", res, err)
	}
	// 篡改签名者或群聊信息：元数据签名必须失败。
	for name, mutate := range map[string]func(*Envelope){
		"signer_name": func(e *Envelope) { e.SignerName = "冒充者" },
		"signer_uid":  func(e *Envelope) { e.SignerUID = 99 },
		"group_id":    func(e *Envelope) { e.SignGroupID = 1 },
		"group_name":  func(e *Envelope) { e.SignGroupName = "别的群" },
	} {
		bad := *env
		mutate(&bad)
		res, err := VerifyArtifact(&bad, nil, digest, size, "prov.txt", "text/plain")
		if err != nil || res.CryptoValid {
			t.Fatalf("tampered %s should fail: %+v err=%v", name, res, err)
		}
	}
}

// 文件名是否纳入签名范围：默认纳入；不纳入后改名仍可通过，但媒体类型仍校验；
// 信封的 file_name_signed 标志本身也纳入清单签名，不能偷偷改回纳入。
func TestFileNameSigningScope(t *testing.T) {
	def := DefaultScopeSettings()
	if def.FileNameSigned != FileNameSignedInclude {
		t.Fatalf("default filename signed=%q", def.FileNameSigned)
	}
	for in, want := range map[string]string{"纳入": FileNameSignedInclude, "不纳入": FileNameSignedExclude, "exclude": FileNameSignedExclude, "include": FileNameSignedInclude} {
		got, err := NormalizeFileNameSigned(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeFileNameSigned(%q)=(%q,%v) want %q", in, got, err, want)
		}
	}
	cfg := ScopeSettings{FileNameSigned: "不纳入"}
	if err := cfg.Normalize(); err != nil || cfg.FileNameSigned != FileNameSignedExclude {
		t.Fatalf("normalize exclude: %+v err=%v", cfg, err)
	}

	alg, _ := Lookup("ed25519")
	pub, priv, _ := alg.KeyGen()
	key := &KeyRecord{KeyID: "K0123456789AB", OwnerUID: 1, Algorithm: alg.ID,
		PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
	data := []byte("rename allowed payload")
	digest, size, _ := HashBytesWithAlg(data, HashSHA256)
	now := time.Now().Unix()
	mk := func(exclude bool, name string) *Envelope {
		env, err := SignArtifact(SignParams{
			Key: key, Mode: ModeHash, Prehash: PrehashStandard, HashAlg: HashSHA256,
			FileName: name, ContentType: "text/plain", FileSize: size, Digest: digest,
			IssuedAt: now, ExpiresAt: now + 3600, Nonce: "0123456789abcdef0123456789abcdef",
			ExcludeFileName: exclude,
		})
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	// 不纳入文件名：改名后仍通过。
	ex := mk(true, "orig.txt")
	if ex.FileNameSigned == nil || *ex.FileNameSigned {
		t.Fatal("exclude envelope should carry FileNameSigned=false")
	}
	if strings.Contains(string(ex.ManifestBytes()), `"file_name":"orig.txt"`) {
		t.Fatalf("excluded filename leaked into manifest: %s", ex.ManifestBytes())
	}
	if !strings.Contains(string(ex.ManifestBytes()), `"file_name_signed":false`) {
		t.Fatalf("manifest should mark file_name_signed=false: %s", ex.ManifestBytes())
	}
	res, err := VerifyArtifact(ex, nil, digest, size, "renamed.txt", "text/plain")
	if err != nil || !res.CryptoValid || !res.MetadataMatch || !res.ContentMatch {
		t.Fatalf("exclude filename should allow rename: %+v err=%v", res, err)
	}
	// 媒体类型仍必须一致。
	res, err = VerifyArtifact(ex, nil, digest, size, "renamed.txt", "image/png")
	if err != nil || res.CryptoValid || res.MetadataMatch {
		t.Fatalf("exclude filename should still reject media type change: %+v err=%v", res, err)
	}
	// 篡改信封中的标志（把 exclude 改回默认 include）：清单变化，签名失败。
	flipped := *ex
	flipped.FileNameSigned = nil
	res, err = VerifyArtifact(&flipped, nil, digest, size, "renamed.txt", "text/plain")
	if err != nil || res.MetadataMatch || res.CryptoValid {
		t.Fatalf("flipping file_name_signed should fail metadata signature: %+v err=%v", res, err)
	}
	// 纳入文件名（默认）：改名被拒绝。
	inc := mk(false, "orig.txt")
	if inc.FileNameSigned != nil {
		t.Fatal("default include envelope should keep nil FileNameSigned")
	}
	res, err = VerifyArtifact(inc, nil, digest, size, "renamed.txt", "text/plain")
	if err != nil || res.CryptoValid || res.MetadataMatch {
		t.Fatalf("include filename should reject rename: %+v err=%v", res, err)
	}
	res, err = VerifyArtifact(inc, nil, digest, size, "orig.txt", "text/plain")
	if err != nil || !res.CryptoValid || !res.MetadataMatch {
		t.Fatalf("include filename same name should pass: %+v err=%v", res, err)
	}
}
