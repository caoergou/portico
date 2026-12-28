package seal

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func testEnvKeyMaterial(seed byte) string {
	raw := bytes.Repeat([]byte{seed}, 32)
	return base64.StdEncoding.EncodeToString(raw)
}

func clearSealEnv(t *testing.T) {
	t.Helper()
	t.Setenv(EnvSealKeys, "")
	t.Setenv(EnvSealKey, "")
	t.Setenv(EnvPreviousSealKey, "")
}

func TestEnvFingerprintBranchesAndCollisions(t *testing.T) {
	t.Run("empty_and_whitespace_fallback", func(t *testing.T) {
		clearSealEnv(t)
		fpEmpty := EnvFingerprint()
		if _, fp, err := NewKeyringFromEnvWithFingerprint(); err != ErrUnavailable || fp != fpEmpty {
			t.Fatalf("empty env: err=%v fpMatch=%v", err, fp == fpEmpty)
		}

		// 空白 EnvSealKeys 必须回退到空状态，与全空完全一致。
		t.Setenv(EnvSealKeys, "   \t  ")
		if got := EnvFingerprint(); got != fpEmpty {
			t.Fatalf("whitespace EnvSealKeys should match empty fingerprint")
		}

		// EnvSealKeys 仅含空白时应回退到单钥 EnvSealKey + EnvPreviousSealKey。
		k1 := testEnvKeyMaterial(1)
		k2 := testEnvKeyMaterial(2)
		t.Setenv(EnvSealKeys, "")
		t.Setenv(EnvSealKey, k1)
		t.Setenv(EnvPreviousSealKey, k2)
		fpSingle := EnvFingerprint()
		t.Setenv(EnvSealKeys, "   ")
		t.Setenv(EnvSealKey, " "+k1+" ")
		t.Setenv(EnvPreviousSealKey, " "+k2+" ")
		if got := EnvFingerprint(); got != fpSingle {
			t.Fatalf("trimmed single-key fallback mismatch")
		}

		// 非空 EnvSealKeys（即使无效）优先级高于单钥，不得与单钥碰撞。
		t.Setenv(EnvSealKeys, "invalid-spec")
		if got := EnvFingerprint(); got == fpSingle || got == fpEmpty {
			t.Fatalf("invalid non-empty EnvSealKeys must have distinct fingerprint")
		}
	})

	t.Run("multi_streaming_equal_length_replacement", func(t *testing.T) {
		clearSealEnv(t)
		var parts []string
		for i := range 12 {
			parts = append(parts, fmt.Sprintf("k%d:%s", i+1, testEnvKeyMaterial(byte(10+i))))
		}
		specA := strings.Join(parts, ",")
		if len(specA) <= 512 {
			t.Fatalf("expected >512 byte multi spec, got %d", len(specA))
		}
		// 仅替换首个密钥字节（保持总长度完全一致），覆盖流式 M 路径。
		parts[0] = fmt.Sprintf("k1:%s", testEnvKeyMaterial(99))
		specB := strings.Join(parts, ",")
		if len(specB) != len(specA) {
			t.Fatalf("expected equal length specs: %d != %d", len(specA), len(specB))
		}

		t.Setenv(EnvSealKeys, specA)
		krA, fpA, errA := NewKeyringFromEnvWithFingerprint()
		if errA != nil || krA == nil {
			t.Fatalf("specA load failed: %v", errA)
		}
		if fpA != EnvFingerprint() {
			t.Fatalf("specA EnvFingerprint mismatch")
		}

		t.Setenv(EnvSealKeys, specB)
		krB, fpB, errB := NewKeyringFromEnvWithFingerprint()
		if errB != nil || krB == nil {
			t.Fatalf("specB load failed: %v", errB)
		}
		if fpB != EnvFingerprint() {
			t.Fatalf("specB EnvFingerprint mismatch")
		}
		if fpA == fpB {
			t.Fatalf("streaming multi keyring equal-length replacement collided")
		}
	})

	t.Run("single_stack_and_streaming_prev_and_split", func(t *testing.T) {
		clearSealEnv(t)
		// 长度前缀防切分碰撞（覆盖栈路径 S <= 512B）。
		t.Setenv(EnvSealKey, "ab")
		t.Setenv(EnvPreviousSealKey, "c")
		fpAB_C := EnvFingerprint()

		t.Setenv(EnvSealKey, "a")
		t.Setenv(EnvPreviousSealKey, "bc")
		fpA_BC := EnvFingerprint()

		if fpAB_C == fpA_BC {
			t.Fatalf("stack S fingerprint collided across split boundary (ab,c) vs (a,bc)")
		}

		// 流式 S 路径（> 512B）修改或清空 EnvPreviousSealKey 必须改变指纹。
		primary := strings.Repeat("A", 300)
		prevA := strings.Repeat("B", 300)
		prevB := strings.Repeat("C", 300)
		t.Setenv(EnvSealKey, primary)
		t.Setenv(EnvPreviousSealKey, prevA)
		fpPrevA := EnvFingerprint()

		t.Setenv(EnvPreviousSealKey, prevB)
		fpPrevB := EnvFingerprint()

		t.Setenv(EnvPreviousSealKey, "")
		fpPrevEmpty := EnvFingerprint()

		if fpPrevA == fpPrevB || fpPrevA == fpPrevEmpty || fpPrevB == fpPrevEmpty {
			t.Fatalf("streaming S fingerprint failed to distinguish EnvPreviousSealKey changes")
		}

		// 流式 S 路径同样校验长度前缀防切分碰撞。
		t.Setenv(EnvSealKey, strings.Repeat("X", 270)+"ab")
		t.Setenv(EnvPreviousSealKey, "c"+strings.Repeat("Y", 270))
		fpLongAB_C := EnvFingerprint()

		t.Setenv(EnvSealKey, strings.Repeat("X", 270)+"a")
		t.Setenv(EnvPreviousSealKey, "bc"+strings.Repeat("Y", 270))
		fpLongA_BC := EnvFingerprint()

		if fpLongAB_C == fpLongA_BC {
			t.Fatalf("streaming S fingerprint collided across split boundary")
		}
	})

	t.Run("domain_tags_never_collide", func(t *testing.T) {
		clearSealEnv(t)
		k := testEnvKeyMaterial(42)
		t.Setenv(EnvSealKeys, k)
		fpMulti := EnvFingerprint()

		t.Setenv(EnvSealKeys, "")
		t.Setenv(EnvSealKey, k)
		t.Setenv(EnvPreviousSealKey, "")
		fpSingle := EnvFingerprint()

		if fpMulti == fpSingle {
			t.Fatalf("M and S domain tags collided for identical value")
		}
	})
}
