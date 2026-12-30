package core

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"testing"
	"time"

	"gosuda.org/pqc/sign/mldsa"
	pqcslh "gosuda.org/pqc/sign/slhdsa"
	"gosuda.org/pqc/x509key"
)

// externalVerifyStandalone 是完全独立于插件 core 验签路径的标准库/gosuda 校验，
// 模拟外部验证器：只用 PEM 公钥 + 原始文件字节 + 原始签名字节。
func externalVerifyStandalone(t *testing.T, algID, hashAlg string, pemBytes, data, sig []byte) bool {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "PUBLIC KEY" {
		t.Fatalf("%s: invalid PEM PUBLIC KEY", algID)
	}
	hashBytes := func(d []byte) []byte {
		switch hashAlg {
		case HashSHA384:
			s := sha512.Sum384(d)
			return s[:]
		case HashSHA512:
			s := sha512.Sum512(d)
			return s[:]
		default:
			s := sha256.Sum256(d)
			return s[:]
		}
	}
	switch algID {
	case "ed25519":
		pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			t.Fatalf("x509 parse ed25519: %v", err)
		}
		pub, ok := pubAny.(ed25519.PublicKey)
		if !ok {
			t.Fatalf("not ed25519 key: %T", pubAny)
		}
		return ed25519.Verify(pub, data, sig)
	case "ecdsa-p256", "ecdsa-p384":
		pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			t.Fatalf("x509 parse ecdsa: %v", err)
		}
		pub, ok := pubAny.(*ecdsa.PublicKey)
		if !ok {
			t.Fatalf("not ecdsa key: %T", pubAny)
		}
		return ecdsa.VerifyASN1(pub, hashBytes(data), sig)
	case "rsa-pss-2048", "rsa-pss-3072":
		pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			t.Fatalf("x509 parse rsa: %v", err)
		}
		pub, ok := pubAny.(*rsa.PublicKey)
		if !ok {
			t.Fatalf("not rsa key: %T", pubAny)
		}
		var ch crypto.Hash
		switch hashAlg {
		case HashSHA384:
			ch = crypto.SHA384
		case HashSHA512:
			ch = crypto.SHA512
		default:
			ch = crypto.SHA256
		}
		return rsa.VerifyPSS(pub, ch, hashBytes(data), sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: ch}) == nil
	default:
		// ML-DSA / SLH-DSA：外部工具解析标准 SPKI PEM（RFC 9881 / FIPS 205 OID），
		// 用 pure 模式验证原始文件签名。
		pubAny, err := x509key.ParsePublicKeyPEM(pemBytes)
		if err != nil {
			t.Fatalf("x509key parse %s: %v", algID, err)
		}
		switch pk := pubAny.(type) {
		case *mldsa.PublicKey:
			if pk.Parameters().String() != map[string]string{"ml-dsa-44": "ML-DSA-44", "ml-dsa-65": "ML-DSA-65", "ml-dsa-87": "ML-DSA-87"}[algID] {
				t.Fatalf("MLDSA params mismatch: %s", pk.Parameters())
			}
			return mldsa.Verify(pk, data, sig, nil) == nil
		case *pqcslh.PublicKey:
			return pqcslh.Verify(pk, data, sig, nil) == nil
		default:
			t.Fatalf("unexpected parsed pubkey type %T for %s", pubAny, algID)
			return false
		}
	}
}

func TestExternalCompatibleRawSignaturesAndPEM(t *testing.T) {
	data := []byte("external compatible raw file signature payload")
	for _, alg := range ListAlgorithms() {
		alg := alg
		t.Run(alg.ID, func(t *testing.T) {
			pub, priv, err := alg.KeyGen()
			if err != nil {
				t.Fatal(err)
			}
			key := &KeyRecord{KeyID: "K0123456789AB", OwnerUID: 8, Algorithm: alg.ID,
				PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
			pemBytes, err := MarshalPublicKeyPEM(alg.ID, pub)
			if err != nil {
				t.Fatalf("MarshalPublicKeyPEM: %v", err)
			}
			if block, _ := pem.Decode(pemBytes); block == nil || block.Type != "PUBLIC KEY" {
				t.Fatalf("PEM output is not standard PUBLIC KEY: %q", string(pemBytes))
			}
			for _, hname := range []string{HashSHA256, HashSHA384, HashSHA512} {
				now := time.Now().Unix()
				nonce, _ := RandomNonce()
				env, err := SignExternal(key, "photo.png", "image/png", hname, data, now, now+3600, nonce)
				if err != nil {
					t.Fatalf("SignExternal %s %s: %v", alg.ID, hname, err)
				}
				if env.Mode != ModeExternal || env.EffectiveMode() != ModeExternal || env.Format != EnvelopeFormat {
					t.Fatalf("unexpected envelope: mode=%s format=%s", env.Mode, env.Format)
				}
				if env.MetadataSignature != "" {
					t.Fatal("external compatible envelope should not carry plugin metadata signature")
				}
				sig, err := base64.StdEncoding.DecodeString(env.Signature)
				if err != nil {
					t.Fatal(err)
				}
				// 外部独立验证器只用 PEM + 原文件 + 原始签名即可验证通过
				if !externalVerifyStandalone(t, alg.ID, hname, pemBytes, data, sig) {
					t.Fatalf("%s %s: external standalone verifier rejected valid signature", alg.ID, hname)
				}
				// 改一个字节：外部验签失败
				bad := append([]byte(nil), data...)
				bad[0] ^= 1
				if externalVerifyStandalone(t, alg.ID, hname, pemBytes, bad, sig) {
					t.Fatalf("%s: external verifier accepted tampered data", alg.ID)
				}
				// 插件侧仍可验证（会额外检查服务端保存的元数据/时间等）
				digest, size, _ := HashBytesWithAlg(data, hname)
				res, err := VerifyArtifact(env, data, digest, size, "photo.png", "image/png")
				if err != nil || !res.CryptoValid || !res.ContentMatch || !res.MetadataMatch || res.Legacy {
					t.Fatalf("plugin VerifyArtifact external: %+v err=%v", res, err)
				}
				res, _ = VerifyArtifact(env, data, digest, size, "renamed.png", "image/png")
				if res.CryptoValid || res.MetadataMatch {
					t.Fatalf("plugin side should still catch metadata mismatch: %+v", res)
				}
				// 原始签名长度应符合算法标准
				if alg.SignatureBytes > 0 && len(sig) != alg.SignatureBytes {
					t.Fatalf("sig len=%d want %d", len(sig), alg.SignatureBytes)
				}
			}
		})
	}
}

func TestExternalCompatibleSettingDefaultAndNormalize(t *testing.T) {
	cfg := DefaultScopeSettings()
	if cfg.ExternalCompat != ExternalIndependent {
		t.Fatalf("default external compat = %q, want independent", cfg.ExternalCompat)
	}
	for in, want := range map[string]string{"独立": ExternalIndependent, "兼容": ExternalCompatible, "compatible": ExternalCompatible, "independent": ExternalIndependent} {
		got, err := NormalizeExternalCompat(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeExternalCompat(%q)=(%q,%v), want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeExternalCompat("bogus"); err == nil {
		t.Fatal("invalid external compat value should fail")
	}
}
