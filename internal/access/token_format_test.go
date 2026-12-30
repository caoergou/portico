package access

import (
	"fmt"
	"hash/crc32"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestGeneratePersonalKeyAndValidateKeyFormat(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		plain, prefix, err := GeneratePersonalKey()
		if err != nil {
			t.Fatalf("GeneratePersonalKey: %v", err)
		}
		if !strings.HasPrefix(plain, KeyPrefix) {
			t.Fatalf("expected prefix %q, got %q", KeyPrefix, plain)
		}
		if len(plain) != len(KeyPrefix)+personalKeyBodyLen+personalKeyChecksumLen {
			t.Fatalf("unexpected key length %d (%q)", len(plain), plain)
		}
		if !strings.HasPrefix(prefix, KeyPrefix) || !strings.HasSuffix(prefix, "…") {
			t.Fatalf("unexpected display prefix %q", prefix)
		}
		if !ValidateKeyFormat(plain) {
			t.Fatalf("ValidateKeyFormat rejected newly generated key %q", plain)
		}
		if seen[plain] {
			t.Fatalf("duplicate key generated: %q", plain)
		}
		seen[plain] = true
	}
}

func TestValidateKeyFormatRejectsMutations(t *testing.T) {
	plain, _, err := GeneratePersonalKey()
	if err != nil {
		t.Fatal(err)
	}
	if !ValidateKeyFormat(plain) {
		t.Fatalf("valid key failed validation: %q", plain)
	}

	// Single character flip at every position must fail validation.
	for i := 0; i < len(plain); i++ {
		mut := []byte(plain)
		switch mut[i] {
		case 'a':
			mut[i] = 'b'
		default:
			mut[i] = 'a'
		}
		if ValidateKeyFormat(string(mut)) {
			t.Fatalf("mutation at index %d unexpectedly validated: %q", i, string(mut))
		}
	}

	// Uppercase hex in CRC32 suffix must be rejected (canonical lowercase hex).
	craftedBody := "0123456789ABCDEFabcdef012345678a"
	sumHex := fmt.Sprintf("%08X", crc32.ChecksumIEEE([]byte(KeyPrefix+craftedBody)))
	if !strings.ContainsAny(sumHex, "ABCDEF") {
		craftedBody = "0123456789ABCDEFabcdef012345678b"
		sumHex = fmt.Sprintf("%08X", crc32.ChecksumIEEE([]byte(KeyPrefix+craftedBody)))
	}
	if !strings.ContainsAny(sumHex, "ABCDEF") {
		t.Fatalf("test fixture needs A-F hex digit in CRC32, got %q", sumHex)
	}
	if !ValidateKeyFormat(KeyPrefix + craftedBody + strings.ToLower(sumHex)) {
		t.Fatalf("lowercase crafted key should validate")
	}
	if ValidateKeyFormat(KeyPrefix + craftedBody + sumHex) {
		t.Fatalf("uppercase checksum unexpectedly validated: %q", sumHex)
	}

	// Length and character-set edge cases.
	for _, bad := range []string{
		"",
		"pk-1234567890",
		plain[:len(plain)-1],
		plain + "0",
		KeyPrefix + "short" + "00000000",
		KeyPrefix + strings.Repeat("a", 65) + "00000000",
		KeyPrefix + strings.Repeat("-", 32) + "00000000",
	} {
		if ValidateKeyFormat(bad) {
			t.Fatalf("invalid key %q unexpectedly passed ValidateKeyFormat", bad)
		}
	}
}

func TestAuthenticateOfflineRejectsInvalidTLAWithoutStoreOrConfigMatch(t *testing.T) {
	plain, _, err := GeneratePersonalKey()
	if err != nil {
		t.Fatal(err)
	}
	// Construct a malformed tla_ key by mutating one byte; even if present in
	// config keys, Authenticate must fail closed at format validation before lookup.
	tampered := plain[:10] + map[byte]string{'x': "y", 'y': "x"}[plain[10]] + plain[11:]
	if tampered == plain {
		tampered = plain[:10] + "Z" + plain[11:]
	}
	if ValidateKeyFormat(tampered) {
		t.Fatalf("expected tampered key to fail format check")
	}

	svc := New(&config.Config{
		Users: map[string]config.User{"alice": {Name: "Alice"}},
		Keys: []config.Key{
			{Key: plain, User: "alice", Name: "valid-tla"},
			{Key: tampered, User: "alice", Name: "tampered-tla"},
			{Key: "pk-legacy-config-key", User: "alice", Name: "legacy-pk"},
		},
	})

	if p, err := svc.Authenticate(tampered); err != ErrUnauthenticated || p != nil {
		t.Fatalf("tampered tla_ key should fail offline with ErrUnauthenticated, got p=%v err=%v", p, err)
	}
	if p, err := svc.Authenticate(plain); err != nil || p.User != "alice" {
		t.Fatalf("valid tla_ key auth failed: p=%v err=%v", p, err)
	}
	if p, err := svc.Authenticate("pk-legacy-config-key"); err != nil || p.User != "alice" {
		t.Fatalf("legacy pk- key auth failed: p=%v err=%v", p, err)
	}
}

func TestW1B_TLACRC32FormatCheck(t *testing.T) {
	dir := t.TempDir()
	const legacyKey = "pk-TEST_ONLY_MARKER_legacy_hash_login"
	statePath := filepath.Join(dir, "state.json")
	seedStore, err := OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := "2026-12-01T00:00:00Z"
	if _, err := seedStore.DB().Exec(`
		INSERT INTO principals (id, name, groups_json, source, provisioned, principal_kind, created_at, updated_at)
		VALUES ('alice', 'Alice', '["eng"]', 'sign-in', 1, 'human', ?, ?)
	`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := seedStore.DB().Exec(`
		INSERT INTO api_keys (id, user_id, name, prefix, key_hash, crc32_valid, principal_kind, created_at)
		VALUES ('legacy-1', 'alice', 'old-cli', 'pk-TEST_O…', ?, 0, 'human', ?)
	`, hashKey(legacyKey), now); err != nil {
		t.Fatal(err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatal(err)
	}

	svc := New(&config.Config{Groups: map[string]config.Group{"eng": {}}})
	if err := svc.UseStore(statePath); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	defer svc.Close()

	// Historical non-tla_ key imported into SQLite must still authenticate via hash.
	if p, err := svc.Authenticate(legacyKey); err != nil || p.User != "alice" || p.KeyName != "old-cli" {
		t.Fatalf("historical key login failed: p=%v err=%v", p, err)
	}

	// Newly issued personal key must carry tla_ prefix, valid CRC32, and crc32_valid=1 in DB.
	plain, meta, err := svc.CreateKey("alice", "new-laptop")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if !strings.HasPrefix(plain, KeyPrefix) || !ValidateKeyFormat(plain) {
		t.Fatalf("issued key failed tla_ CRC32 check: %q", plain)
	}
	var crcValid int
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT crc32_valid FROM api_keys WHERE id = ?`, meta.ID).Scan(&crcValid); err != nil || crcValid != 1 {
		t.Fatalf("expected crc32_valid=1 in sqlite, got %d err=%v", crcValid, err)
	}
	if p, err := svc.Authenticate(plain); err != nil || p.User != "alice" || p.KeyName != "new-laptop" {
		t.Fatalf("issued tla_ key auth failed: p=%v err=%v", p, err)
	}

	// Mutating 1 character fails offline validation without touching SQLite.
	tampered := []byte(plain)
	if tampered[len(tampered)-1] == '0' {
		tampered[len(tampered)-1] = '1'
	} else {
		tampered[len(tampered)-1] = '0'
	}
	if ValidateKeyFormat(string(tampered)) {
		t.Fatalf("tampered tla_ key passed ValidateKeyFormat")
	}
	if p, err := svc.Authenticate(string(tampered)); err != ErrUnauthenticated || p != nil {
		t.Fatalf("tampered tla_ key authenticated: p=%v err=%v", p, err)
	}
}
