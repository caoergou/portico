package seal

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestHKDFSubdomainIsolation(t *testing.T) {
	t.Parallel()

	rawA := bytes.Repeat([]byte{0x42}, 32)
	rawB := bytes.Repeat([]byte{0x7a}, 32)
	b64A := base64.StdEncoding.EncodeToString(rawA)
	b64B := base64.StdEncoding.EncodeToString(rawB)

	if PurposeUpstreamVault != "tollarch-upstream-vault-v1" ||
		PurposeUserVault != "tollarch-user-vault-v1" ||
		PurposeGuardrailRedact != "tollarch-guard1b-redact-v1" ||
		PurposeReasoningEnvelope != "tollarch-reasoning-envelope-v1" {
		t.Fatalf("unexpected HKDF purpose constants: %q %q %q %q",
			PurposeUpstreamVault, PurposeUserVault, PurposeGuardrailRedact, PurposeReasoningEnvelope)
	}

	krA, err := ParseKeyring("v1:" + b64A)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	purposes := []string{
		PurposeUpstreamVault,
		PurposeUserVault,
		PurposeGuardrailRedact,
		PurposeReasoningEnvelope,
	}

	derived := make([][]byte, len(purposes))
	for i, p := range purposes {
		k, err := krA.DerivePurposeKey(p)
		if err != nil {
			t.Fatalf("DerivePurposeKey(%q): %v", p, err)
		}
		if len(k) != 32 {
			t.Fatalf("DerivePurposeKey(%q) len = %d, want 32", p, len(k))
		}
		if bytes.Equal(k, rawA) {
			t.Fatalf("DerivePurposeKey(%q) returned raw master key bytes", p)
		}
		again, err := krA.DerivePurposeKey(p)
		if err != nil || !bytes.Equal(k, again) {
			t.Fatalf("DerivePurposeKey(%q) is not deterministic", p)
		}
		derived[i] = k
	}

	// Mutual cryptographic isolation across all 4 subdomains.
	for i := 0; i < len(derived); i++ {
		for j := i + 1; j < len(derived); j++ {
			if bytes.Equal(derived[i], derived[j]) {
				t.Fatalf("subdomain collision between %q and %q", purposes[i], purposes[j])
			}
		}
	}

	// Re-labeling the storage key_version ID with identical master key material
	// must not break GUARD1b placeholders or reasoning envelope signatures.
	krRelabeled, err := ParseKeyring("v2:" + b64A)
	if err != nil {
		t.Fatalf("ParseKeyring relabeled: %v", err)
	}
	for i, p := range purposes {
		got, err := krRelabeled.DerivePurposeKey(p)
		if err != nil {
			t.Fatalf("relabeled DerivePurposeKey(%q): %v", p, err)
		}
		if !bytes.Equal(got, derived[i]) {
			t.Fatalf("changing key_version altered purpose key for %q", p)
		}
	}

	// Distinct master keys must produce completely distinct subdomain keys.
	krB, err := ParseKeyring("v1:" + b64B)
	if err != nil {
		t.Fatalf("ParseKeyring B: %v", err)
	}
	for i, p := range purposes {
		gotB, err := krB.DerivePurposeKey(p)
		if err != nil {
			t.Fatalf("krB.DerivePurposeKey(%q): %v", p, err)
		}
		if bytes.Equal(gotB, derived[i]) {
			t.Fatalf("distinct master keys collided on purpose %q", p)
		}
	}

	// Error paths: nil/empty keyring or blank purpose must fail closed.
	var nilKR *Keyring
	if _, err := nilKR.DerivePurposeKey(PurposeUpstreamVault); err == nil {
		t.Fatal("nil Keyring unexpectedly succeeded")
	}
	if _, err := (&Keyring{}).DerivePurposeKey(PurposeUpstreamVault); err == nil {
		t.Fatal("empty Keyring unexpectedly succeeded")
	}
	if _, err := krA.DerivePurposeKey("   "); err == nil {
		t.Fatal("empty purpose unexpectedly succeeded")
	}
}

func TestDeriveAllPurposeKeys_MultiKeyRingOrderAndIsolation(t *testing.T) {
	t.Parallel()

	raw1 := bytes.Repeat([]byte{0x11}, 32)
	raw2 := bytes.Repeat([]byte{0x22}, 32)
	b64_1 := base64.StdEncoding.EncodeToString(raw1)
	b64_2 := base64.StdEncoding.EncodeToString(raw2)

	kr, err := ParseKeyring("k2:" + b64_2 + ",k1:" + b64_1)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	allPurposes := []string{
		PurposeUpstreamVault,
		PurposeUserVault,
		PurposeGuardrailRedact,
		PurposeReasoningEnvelope,
		PurposeSessionPin,
		PurposeTraceCorrelation,
		PurposeChannelProbe,
	}
	seen := make([][]byte, 0, len(allPurposes))
	for _, p := range allPurposes {
		keys, err := kr.DeriveAllPurposeKeys(p)
		if err != nil {
			t.Fatalf("DeriveAllPurposeKeys(%q): %v", p, err)
		}
		if len(keys) != 2 {
			t.Fatalf("DeriveAllPurposeKeys(%q) len = %d, want 2", p, len(keys))
		}
		wantK2, err := kr.DerivePurposeKeyForVersion("k2", p)
		if err != nil || !bytes.Equal(keys[0], wantK2) {
			t.Fatalf("primary key[0] mismatch for %q", p)
		}
		wantK1, err := kr.DerivePurposeKeyForVersion("k1", p)
		if err != nil || !bytes.Equal(keys[1], wantK1) {
			t.Fatalf("retired key[1] mismatch for %q", p)
		}
		if bytes.Equal(keys[0], keys[1]) {
			t.Fatalf("k2 and k1 derived identical purpose key for %q", p)
		}
		for _, prev := range seen {
			if bytes.Equal(keys[0], prev) {
				t.Fatalf("cross-purpose collision for %q", p)
			}
		}
		seen = append(seen, keys[0])
	}
}
