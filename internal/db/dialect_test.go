package db

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDialectHelpers(t *testing.T) {
	if !DialectSQLite.Valid() || DialectSQLite.Validate() != nil {
		t.Fatal("DialectSQLite should be valid")
	}
	if !DialectPostgres.Valid() || DialectPostgres.Validate() != nil {
		t.Fatal("DialectPostgres should be valid")
	}
	for _, bad := range []Dialect{"", "mysql", "SQLITE", "postgresql"} {
		if bad.Valid() || bad.Validate() == nil {
			t.Fatalf("dialect %q should be invalid", bad)
		}
	}

	if got := DialectSQLite.String(); got != "sqlite" {
		t.Fatalf("DialectSQLite.String() = %q, want sqlite", got)
	}
	if got := DialectPostgres.String(); got != "postgres" {
		t.Fatalf("DialectPostgres.String() = %q, want postgres", got)
	}

	if got := DialectSQLite.Placeholder(1); got != "?" {
		t.Fatalf("DialectSQLite.Placeholder(1) = %q, want ?", got)
	}
	if got := DialectSQLite.Placeholder(12); got != "?" {
		t.Fatalf("DialectSQLite.Placeholder(12) = %q, want ?", got)
	}
	if got := DialectPostgres.Placeholder(1); got != "$1" {
		t.Fatalf("DialectPostgres.Placeholder(1) = %q, want $1", got)
	}
	if got := DialectPostgres.Placeholder(12); got != "$12" {
		t.Fatalf("DialectPostgres.Placeholder(12) = %q, want $12", got)
	}
	if got := DialectPostgres.Placeholder(0); got != "$1" {
		t.Fatalf("DialectPostgres.Placeholder(0) = %q, want $1", got)
	}

	if DialectSQLite.SupportsAdvisoryLock() {
		t.Fatal("DialectSQLite should not support advisory locks")
	}
	if !DialectPostgres.SupportsAdvisoryLock() {
		t.Fatal("DialectPostgres should support advisory locks")
	}
	if !DialectSQLite.IsSingleWriter() {
		t.Fatal("DialectSQLite should be single writer")
	}
	if DialectPostgres.IsSingleWriter() {
		t.Fatal("DialectPostgres should not be single writer")
	}
}

func TestParseDatabaseURLValid(t *testing.T) {
	tests := []struct {
		name           string
		raw            string
		wantDialect    Dialect
		wantPath       string
		wantMemory     bool
		wantSQLitePath string
		wantRedacted   string
	}{
		{
			name:           "empty defaults to sqlite memory",
			raw:            "",
			wantDialect:    DialectSQLite,
			wantPath:       "",
			wantMemory:     true,
			wantSQLitePath: "",
			wantRedacted:   "sqlite://:memory:",
		},
		{
			name:           "whitespace defaults to sqlite memory",
			raw:            "   \t  ",
			wantDialect:    DialectSQLite,
			wantPath:       "",
			wantMemory:     true,
			wantSQLitePath: "",
			wantRedacted:   "sqlite://:memory:",
		},
		{
			name:           "sqlite memory scheme",
			raw:            "sqlite://:memory:",
			wantDialect:    DialectSQLite,
			wantPath:       ":memory:",
			wantMemory:     true,
			wantSQLitePath: "",
			wantRedacted:   "sqlite://:memory:",
		},
		{
			name:           "sqlite memory uppercase scheme",
			raw:            "SQLITE://:MEMORY:",
			wantDialect:    DialectSQLite,
			wantPath:       ":memory:",
			wantMemory:     true,
			wantSQLitePath: "",
			wantRedacted:   "sqlite://:memory:",
		},
		{
			name:           "bare memory token",
			raw:            ":memory:",
			wantDialect:    DialectSQLite,
			wantPath:       ":memory:",
			wantMemory:     true,
			wantSQLitePath: "",
			wantRedacted:   "sqlite://:memory:",
		},
		{
			name:           "sqlite file url",
			raw:            "sqlite:///var/lib/tollarch/tollarch.db",
			wantDialect:    DialectSQLite,
			wantPath:       "/var/lib/tollarch/tollarch.db",
			wantMemory:     false,
			wantSQLitePath: "/var/lib/tollarch/tollarch.db",
			wantRedacted:   "sqlite:///var/lib/tollarch/tollarch.db",
		},
		{
			name:           "sqlite relative url",
			raw:            "sqlite://./data/tollarch.db",
			wantDialect:    DialectSQLite,
			wantPath:       "./data/tollarch.db",
			wantMemory:     false,
			wantSQLitePath: "./data/tollarch.db",
			wantRedacted:   "./data/tollarch.db",
		},
		{
			name:           "plain absolute sqlite path",
			raw:            "/var/lib/tollarch/tollarch.db",
			wantDialect:    DialectSQLite,
			wantPath:       "/var/lib/tollarch/tollarch.db",
			wantMemory:     false,
			wantSQLitePath: "/var/lib/tollarch/tollarch.db",
			wantRedacted:   "sqlite:///var/lib/tollarch/tollarch.db",
		},
		{
			name:           "plain relative sqlite path",
			raw:            "data/tollarch.db",
			wantDialect:    DialectSQLite,
			wantPath:       "data/tollarch.db",
			wantMemory:     false,
			wantSQLitePath: "data/tollarch.db",
			wantRedacted:   "data/tollarch.db",
		},
		{
			name:         "postgres url",
			raw:          "postgres://tollarch:supersecret@db.internal:5432/tollarch?sslmode=require",
			wantDialect:  DialectPostgres,
			wantPath:     "",
			wantMemory:   false,
			wantRedacted: "postgres://tollarch:REDACTED@db.internal:5432/tollarch?sslmode=require",
		},
		{
			name:         "postgresql url",
			raw:          "postgresql://tollarch:supersecret@db.internal/tollarch",
			wantDialect:  DialectPostgres,
			wantPath:     "",
			wantMemory:   false,
			wantRedacted: "postgresql://tollarch:REDACTED@db.internal/tollarch",
		},
		{
			name:         "postgres unix socket host query",
			raw:          "postgres://tollarch@/tollarch?host=/var/run/postgresql",
			wantDialect:  DialectPostgres,
			wantPath:     "",
			wantMemory:   false,
			wantRedacted: "postgres://tollarch@/tollarch?host=/var/run/postgresql",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseDatabaseURL(tc.raw)
			if err != nil {
				t.Fatalf("ParseDatabaseURL(%q) error = %v", tc.raw, err)
			}
			if cfg.Dialect != tc.wantDialect {
				t.Fatalf("Dialect = %q, want %q", cfg.Dialect, tc.wantDialect)
			}
			if cfg.Path != tc.wantPath {
				t.Fatalf("Path = %q, want %q", cfg.Path, tc.wantPath)
			}
			if cfg.IsMemory() != tc.wantMemory {
				t.Fatalf("IsMemory() = %v, want %v", cfg.IsMemory(), tc.wantMemory)
			}
			if tc.wantDialect == DialectSQLite && cfg.SQLitePath() != tc.wantSQLitePath {
				t.Fatalf("SQLitePath() = %q, want %q", cfg.SQLitePath(), tc.wantSQLitePath)
			}
			if got := cfg.RedactedURL(); got != tc.wantRedacted {
				t.Fatalf("RedactedURL() = %q, want %q", got, tc.wantRedacted)
			}
			if got := cfg.String(); got != tc.wantRedacted {
				t.Fatalf("String() = %q, want %q", got, tc.wantRedacted)
			}
		})
	}
}

func TestParseDatabaseURLRejectsInvalidAndNeverLeaksSecrets(t *testing.T) {
	const secret = "s3cr3t_MARKER_98765"

	invalidURLs := []struct {
		name string
		raw  string
	}{
		{name: "mysql scheme", raw: "mysql://user:" + secret + "@localhost:3306/tollarch"},
		{name: "http scheme", raw: "http://user:" + secret + "@example.com/db"},
		{name: "https scheme", raw: "https://example.com/db?password=" + secret},
		{name: "redis scheme", raw: "redis://:" + secret + "@localhost:6379/0"},
		{name: "missing scheme", raw: "://user:" + secret + "@localhost/db"},
		{name: "scheme without slashes", raw: "mysql:user:" + secret + "@tcp(localhost)/db"},
		{name: "postgres without slashes", raw: "postgres:user=" + secret},
		{name: "sqlite empty path", raw: "sqlite://"},
		{name: "sqlite root only", raw: "sqlite:///"},
		{name: "sqlite unexpected host", raw: "sqlite://remote-host/var/lib/tollarch.db"},
		{name: "postgres missing host", raw: "postgres://user:" + secret + "@:5432/tollarch"},
		{name: "postgres empty host", raw: "postgres://"},
		{name: "postgres bad port text", raw: "postgres://user:" + secret + "@db.local:notaport/tollarch"},
		{name: "postgres port out of range", raw: "postgres://user:" + secret + "@db.local:70000/tollarch"},
		{name: "postgres malformed url", raw: "postgres://user:" + secret + "@bad host/tollarch"},
		{name: "embedded newline", raw: "postgres://user:" + secret + "@db.local/port\nico"},
		{name: "embedded nul byte", raw: "postgres://user:" + secret + "@db.local/tollarch\x00"},
	}

	for _, tc := range invalidURLs {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseDatabaseURL(tc.raw)
			if err == nil {
				t.Fatalf("ParseDatabaseURL(%s) succeeded, want error", tc.name)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error message leaked secret marker: %q", err.Error())
			}
		})
	}
}

func TestConfigRedactsAllPasswordLocations(t *testing.T) {
	const secret = "top_s3cr3t_pwd_42"

	urls := []string{
		"postgres://alice:" + secret + "@db.example.com:5432/tollarch?sslmode=require",
		"postgres://:" + secret + "@db.example.com/tollarch",
		"postgres://alice@db.example.com/tollarch?sslmode=require&password=" + secret,
		"postgres://alice@db.example.com/tollarch?PASSWORD=" + secret + "&application_name=tollarch",
		"postgres://alice@db.example.com/tollarch?sslpassword=" + secret,
		"postgres://alice@db.example.com/tollarch?%70assword=" + secret,
		"postgres://alice:" + secret + "@db.example.com/tollarch?password=" + secret + "&sslmode=verify-full",
	}

	for _, raw := range urls {
		cfg, err := ParseDatabaseURL(raw)
		if err != nil {
			t.Fatalf("ParseDatabaseURL failed unexpectedly: %v", err)
		}
		for _, out := range []string{cfg.RedactedURL(), cfg.String(), fmt.Sprint(cfg)} {
			if strings.Contains(out, secret) {
				t.Fatalf("redacted output leaked secret: %q", out)
			}
			if !strings.Contains(out, "REDACTED") {
				t.Fatalf("redacted output missing REDACTED marker: %q", out)
			}
		}
	}

	// Manually constructed Config with unparseable postgres DSN must still not leak.
	malformed := Config{
		Dialect: DialectPostgres,
		DSN:     "postgres://alice:" + secret + "@bad host/tollarch",
	}
	if out := malformed.RedactedURL(); strings.Contains(out, secret) {
		t.Fatalf("malformed Config.RedactedURL() leaked secret: %q", out)
	}
}

func TestRebind(t *testing.T) {
	tests := []struct {
		name    string
		dialect Dialect
		query   string
		want    string
	}{
		{
			name:    "sqlite unchanged",
			dialect: DialectSQLite,
			query:   "SELECT * FROM users WHERE id = ? AND status = ?",
			want:    "SELECT * FROM users WHERE id = ? AND status = ?",
		},
		{
			name:    "empty string",
			dialect: DialectPostgres,
			query:   "",
			want:    "",
		},
		{
			name:    "no placeholders",
			dialect: DialectPostgres,
			query:   "SELECT count(*) FROM schema_migrations",
			want:    "SELECT count(*) FROM schema_migrations",
		},
		{
			name:    "multiple placeholders",
			dialect: DialectPostgres,
			query:   "INSERT INTO ledger (a, b, c, d, e, f, g, h, i, j) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			want:    "INSERT INTO ledger (a, b, c, d, e, f, g, h, i, j) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)",
		},
		{
			name:    "single quoted string with question mark and escaped quotes",
			dialect: DialectPostgres,
			query:   "SELECT 'it''s a ? literal?' FROM t WHERE a = ? AND b = '?' AND c = ?",
			want:    "SELECT 'it''s a ? literal?' FROM t WHERE a = $1 AND b = '?' AND c = $2",
		},
		{
			name:    "postgres escape string literal",
			dialect: DialectPostgres,
			query:   `SELECT E'it\'s ? escaped\\' FROM t WHERE id = ?`,
			want:    `SELECT E'it\'s ? escaped\\' FROM t WHERE id = $1`,
		},
		{
			name:    "double quoted identifier with question mark and escaped quotes",
			dialect: DialectPostgres,
			query:   `SELECT "col?name", "weird""?col" FROM "tbl?" WHERE "col?name" = ? AND id = ?`,
			want:    `SELECT "col?name", "weird""?col" FROM "tbl?" WHERE "col?name" = $1 AND id = $2`,
		},
		{
			name:    "line comment containing question mark",
			dialect: DialectPostgres,
			query:   "SELECT * FROM t -- filter by ?\nWHERE a = ? -- trailing ? comment",
			want:    "SELECT * FROM t -- filter by ?\nWHERE a = $1 -- trailing ? comment",
		},
		{
			name:    "block comment containing question mark",
			dialect: DialectPostgres,
			query:   "SELECT /* why? ? */ id FROM t WHERE a = ? /* nested /* inner ? */ outer ? */ AND b = ?",
			want:    "SELECT /* why? ? */ id FROM t WHERE a = $1 /* nested /* inner ? */ outer ? */ AND b = $2",
		},
		{
			name:    "postgres jsonb double question escape",
			dialect: DialectPostgres,
			query:   "SELECT id FROM docs WHERE payload ?? 'owner' AND tenant_id = ? AND tags ?? ? AND active = ?",
			want:    "SELECT id FROM docs WHERE payload ? 'owner' AND tenant_id = $1 AND tags ? $2 AND active = $3",
		},
		{
			name:    "unicode literals and identifiers",
			dialect: DialectPostgres,
			query:   `SELECT '你好？?世界', "标签?" FROM 账本 WHERE 用户 = ? AND 备注 != '问号?' AND 金额 > ?`,
			want:    `SELECT '你好？?世界', "标签?" FROM 账本 WHERE 用户 = $1 AND 备注 != '问号?' AND 金额 > $2`,
		},
		{
			name:    "unterminated string does not panic or rewrite inside",
			dialect: DialectPostgres,
			query:   "SELECT ? FROM t WHERE note = 'unterminated ?",
			want:    "SELECT $1 FROM t WHERE note = 'unterminated ?",
		},
		{
			name:    "unterminated block comment does not panic or rewrite inside",
			dialect: DialectPostgres,
			query:   "SELECT ? /* unterminated ?",
			want:    "SELECT $1 /* unterminated ?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Rebind(tc.dialect, tc.query); got != tc.want {
				t.Fatalf("Rebind(%q, %q)\n got: %q\nwant: %q", tc.dialect, tc.query, got, tc.want)
			}
		})
	}
}

func TestAdvisoryLockKey(t *testing.T) {
	k1 := AdvisoryLockKey("quota.user", "user-123")
	k2 := AdvisoryLockKey("quota.user", "user-123")
	if k1 != k2 {
		t.Fatalf("AdvisoryLockKey not deterministic: %d != %d", k1, k2)
	}
	if k1 == 0 {
		t.Fatal("AdvisoryLockKey unexpectedly returned 0")
	}

	// Different namespaces with the same ID must not collide.
	otherNS := AdvisoryLockKey("quota.group", "user-123")
	if k1 == otherNS {
		t.Fatalf("different namespaces collided: %d", k1)
	}

	// Same namespace with different IDs must not collide.
	otherID := AdvisoryLockKey("quota.user", "user-124")
	if k1 == otherID {
		t.Fatalf("different ids collided: %d", k1)
	}

	// Boundary-shifting inputs must not collide.
	if AdvisoryLockKey("a:b", "c") == AdvisoryLockKey("a", "b:c") {
		t.Fatal("colon boundary shift collided")
	}
	if AdvisoryLockKey("ab", "c") == AdvisoryLockKey("a", "bc") {
		t.Fatal("concatenation boundary shift collided")
	}
	if AdvisoryLockKey("a\x00b", "c") == AdvisoryLockKey("a", "b\x00c") {
		t.Fatal("null-byte boundary shift collided")
	}
}

func TestParsePoolOptionsFromEnv(t *testing.T) {
	defaults := DefaultPoolOptions()

	// Nil getenv safely returns defaults.
	if got := ParsePoolOptionsFromEnv(nil); got != defaults {
		t.Fatalf("ParsePoolOptionsFromEnv(nil) = %+v, want %+v", got, defaults)
	}

	makeEnv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	// Empty env returns defaults.
	if got := ParsePoolOptionsFromEnv(makeEnv(nil)); got != defaults {
		t.Fatalf("empty env = %+v, want %+v", got, defaults)
	}

	// Valid env values are honored.
	valid := ParsePoolOptionsFromEnv(makeEnv(map[string]string{
		envMaxOpenConns:    "40",
		envMaxIdleConns:    "15",
		envConnMaxLifetime: "12m",
	}))
	if valid.MaxOpenConns != 40 || valid.MaxIdleConns != 15 || valid.ConnMaxLifetime != 12*time.Minute {
		t.Fatalf("valid env = %+v, want {40 15 12m}", valid)
	}

	// MaxIdleConns greater than MaxOpenConns is clamped to MaxOpenConns.
	clamped := ParsePoolOptionsFromEnv(makeEnv(map[string]string{
		envMaxOpenConns: "8",
		envMaxIdleConns: "20",
	}))
	if clamped.MaxOpenConns != 8 || clamped.MaxIdleConns != 8 {
		t.Fatalf("clamped = %+v, want MaxOpen=8 MaxIdle=8", clamped)
	}

	// Negative, zero, non-numeric, and oversized values safely fall back to defaults.
	invalidCases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "zero values",
			env: map[string]string{
				envMaxOpenConns:    "0",
				envMaxIdleConns:    "0",
				envConnMaxLifetime: "0s",
			},
		},
		{
			name: "negative values",
			env: map[string]string{
				envMaxOpenConns:    "-5",
				envMaxIdleConns:    "-1",
				envConnMaxLifetime: "-10m",
			},
		},
		{
			name: "non-numeric values",
			env: map[string]string{
				envMaxOpenConns:    "many",
				envMaxIdleConns:    "NaN",
				envConnMaxLifetime: "forever",
			},
		},
		{
			name: "oversized values",
			env: map[string]string{
				envMaxOpenConns:    "999999",
				envMaxIdleConns:    "50000",
				envConnMaxLifetime: "720h",
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParsePoolOptionsFromEnv(makeEnv(tc.env)); got != defaults {
				t.Fatalf("ParsePoolOptionsFromEnv(%s) = %+v, want defaults %+v", tc.name, got, defaults)
			}
		})
	}

	// Apply must be nil-safe and update a real *sql.DB.
	valid.Apply(nil)
	pool := openWriter(t, "")
	valid.Apply(pool)
	if got := pool.Stats().MaxOpenConnections; got != 40 {
		t.Fatalf("pool MaxOpenConnections after Apply = %d, want 40", got)
	}
}

func TestRebind_PostgresDollarQuotedStrings(t *testing.T) {
	got := Rebind(DialectPostgres, "SELECT $$what?$$, $fn$SELECT '?' WHERE a = ?$fn$, x FROM t WHERE id = ? AND k = ?")
	want := "SELECT $$what?$$, $fn$SELECT '?' WHERE a = ?$fn$, x FROM t WHERE id = $1 AND k = $2"
	if got != want {
		t.Fatalf("Rebind dollar-quoted mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}
