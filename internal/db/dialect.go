package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Dialect identifies the SQL backend targeted by a Tollarch database connection.
type Dialect string

const (
	// DialectSQLite targets the embedded local SQLite backend.
	DialectSQLite Dialect = "sqlite"
	// DialectPostgres targets a PostgreSQL backend.
	DialectPostgres Dialect = "postgres"
)

// String returns the canonical dialect name.
func (d Dialect) String() string {
	return string(d)
}

// Valid reports whether d is a supported Tollarch SQL dialect.
func (d Dialect) Valid() bool {
	return d == DialectSQLite || d == DialectPostgres
}

// Validate returns an error if d is not a supported SQL dialect.
func (d Dialect) Validate() error {
	if !d.Valid() {
		return errors.New("unsupported sql dialect")
	}
	return nil
}

// Placeholder returns the 1-based SQL bind parameter placeholder for d.
// SQLite uses "?"; PostgreSQL uses "$1", "$2", and so on.
func (d Dialect) Placeholder(n int) string {
	if d == DialectPostgres {
		if n < 1 {
			return "$1"
		}
		return "$" + strconv.Itoa(n)
	}
	return "?"
}

// SupportsAdvisoryLock reports whether the dialect supports transactional
// advisory locks (pg_advisory_xact_lock) for multi-replica coordination.
func (d Dialect) SupportsAdvisoryLock() bool {
	return d == DialectPostgres
}

// IsSingleWriter reports whether the dialect serializes writes through a
// single writer connection.
func (d Dialect) IsSingleWriter() bool {
	return d == DialectSQLite
}

// Config holds the parsed database dialect and connection details.
// Never log DSN directly; use RedactedURL or String instead.
type Config struct {
	Dialect Dialect
	// Path is the local filesystem path (or ":memory:" / "") for SQLite.
	// It is empty for PostgreSQL connections.
	Path string
	// DSN is the resolved connection string for the underlying driver.
	// It may contain credentials for PostgreSQL and must never be logged directly.
	DSN string
}

// IsMemory reports whether the configuration targets an in-memory SQLite database.
func (c Config) IsMemory() bool {
	if c.Dialect != DialectSQLite {
		return false
	}
	trimmed := strings.TrimSpace(c.Path)
	return trimmed == "" || strings.EqualFold(trimmed, ":memory:")
}

// SQLitePath returns the path argument expected by OpenSQLiteWriter:
// empty string for in-memory databases, or the filesystem path otherwise.
func (c Config) SQLitePath() string {
	if c.IsMemory() {
		return ""
	}
	return c.Path
}

// String returns the credential-safe redacted URL representation of c.
func (c Config) String() string {
	return c.RedactedURL()
}

// RedactedURL returns a log-safe representation of the database URL with any
// userinfo password or sensitive query parameters replaced by REDACTED.
func (c Config) RedactedURL() string {
	switch c.Dialect {
	case DialectSQLite:
		if c.IsMemory() {
			return "sqlite://:memory:"
		}
		if strings.HasPrefix(c.Path, "/") {
			return "sqlite://" + c.Path
		}
		return c.Path
	case DialectPostgres:
		return redactPostgresURL(c.DSN)
	default:
		return ""
	}
}

func redactPostgresURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "postgres://<redacted>"
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			u.User = url.UserPassword(u.User.Username(), "REDACTED")
		}
	}
	if u.RawQuery != "" {
		u.RawQuery = redactRawQuery(u.RawQuery)
	}
	return u.String()
}

func redactRawQuery(rawQuery string) string {
	parts := strings.Split(rawQuery, "&")
	changed := false
	for i, part := range parts {
		if part == "" {
			continue
		}
		key, _, _ := strings.Cut(part, "=")
		decodedKey, err := url.QueryUnescape(key)
		if err != nil {
			decodedKey = key
		}
		if isSensitiveQueryKey(decodedKey) {
			parts[i] = key + "=REDACTED"
			changed = true
		}
	}
	if !changed {
		return rawQuery
	}
	return strings.Join(parts, "&")
}

func isSensitiveQueryKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "password", "passwd", "pwd", "sslpassword":
		return true
	default:
		return false
	}
}

// ParseDatabaseURL parses a Tollarch database URL or local SQLite path into a Config.
//
// Supported forms:
//   - "" (empty string): defaults to SQLite with empty Path so callers may use
//     in-memory SQLite or substitute a default file path.
//   - ":memory:" or "sqlite://:memory:": in-memory SQLite.
//   - "sqlite:///path/to/tollarch.db": file-backed SQLite.
//   - "/var/lib/tollarch/tollarch.db" or "./tollarch.db": plain local SQLite path.
//   - "postgres://..." or "postgresql://...": PostgreSQL connection URL.
//
// Errors returned by ParseDatabaseURL never include the raw URL or credentials.
func ParseDatabaseURL(rawURL string) (Config, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return Config{Dialect: DialectSQLite}, nil
	}
	if containsControlChar(trimmed) {
		return Config{}, errors.New("invalid database URL: contains control characters")
	}

	if strings.EqualFold(trimmed, ":memory:") {
		return Config{
			Dialect: DialectSQLite,
			Path:    ":memory:",
			DSN:     "sqlite://:memory:",
		}, nil
	}

	if idx := strings.Index(trimmed, "://"); idx >= 0 {
		scheme := strings.ToLower(trimmed[:idx])
		if scheme == "" {
			return Config{}, errors.New("invalid database URL: missing scheme")
		}
		switch scheme {
		case "sqlite":
			return parseSQLiteURL(trimmed)
		case "postgres", "postgresql":
			return parsePostgresURL(trimmed)
		default:
			return Config{}, errors.New("unsupported database URL scheme: " + scheme)
		}
	}

	// Reject malformed scheme-like prefixes without "://" (e.g. "mysql:...", "postgres:...").
	if scheme, ok := leadingSchemePrefix(trimmed); ok {
		return Config{}, errors.New("unsupported database URL scheme: " + scheme)
	}

	// Plain local filesystem path defaults to SQLite.
	return Config{
		Dialect: DialectSQLite,
		Path:    trimmed,
		DSN:     trimmed,
	}, nil
}

func parseSQLiteURL(raw string) (Config, error) {
	rest := raw[len("sqlite://"):]
	if rest == "" {
		return Config{}, errors.New("invalid sqlite database URL: missing path")
	}
	if strings.EqualFold(rest, ":memory:") {
		return Config{
			Dialect: DialectSQLite,
			Path:    ":memory:",
			DSN:     "sqlite://:memory:",
		}, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Config{}, errors.New("invalid sqlite database URL")
	}
	var path string
	switch u.Host {
	case "":
		path = u.Path
	case ".", "..":
		path = u.Host + u.Path
	default:
		return Config{}, errors.New("invalid sqlite database URL: unexpected host")
	}
	if path == "" || path == "/" {
		return Config{}, errors.New("invalid sqlite database URL: missing path")
	}
	return Config{
		Dialect: DialectSQLite,
		Path:    path,
		DSN:     raw,
	}, nil
}

func parsePostgresURL(raw string) (Config, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// Never return err directly because *url.Error embeds raw (including passwords).
		return Config{}, errors.New("invalid postgres database URL")
	}
	host := u.Hostname()
	if host == "" && strings.TrimSpace(u.Query().Get("host")) == "" {
		return Config{}, errors.New("invalid postgres database URL: missing host")
	}
	if portStr := u.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return Config{}, errors.New("invalid postgres database URL: invalid port")
		}
	}
	return Config{
		Dialect: DialectPostgres,
		DSN:     raw,
	}, nil
}

func containsControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// leadingSchemePrefix detects "scheme:..." prefixes without "://" while
// avoiding false positives on single-letter Windows drive paths like "C:\...".
func leadingSchemePrefix(s string) (string, bool) {
	colon := strings.IndexByte(s, ':')
	if colon <= 1 {
		return "", false
	}
	prefix := s[:colon]
	if !unicode.IsLetter(rune(prefix[0])) {
		return "", false
	}
	for i := 1; i < len(prefix); i++ {
		c := prefix[i]
		isValid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
		if !isValid {
			return "", false
		}
	}
	return strings.ToLower(prefix), true
}

const (
	// DefaultMaxOpenConns is the default upper bound on open database connections.
	DefaultMaxOpenConns = 25
	// DefaultMaxIdleConns is the default upper bound on idle database connections.
	DefaultMaxIdleConns = 10
	// DefaultConnMaxLifetime is the default maximum lifetime of a pooled connection.
	DefaultConnMaxLifetime = 30 * time.Minute

	// MaxAllowedOpenConns caps TOLLARCH_DB_MAX_OPEN_CONNS to prevent resource exhaustion.
	MaxAllowedOpenConns = 1000
	// MaxAllowedIdleConns caps TOLLARCH_DB_MAX_IDLE_CONNS to prevent resource exhaustion.
	MaxAllowedIdleConns = 1000
	// MaxAllowedConnMaxLifetime caps TOLLARCH_DB_CONN_MAX_LIFETIME to a finite bound.
	MaxAllowedConnMaxLifetime = 24 * time.Hour
)

const (
	envMaxOpenConns    = "TOLLARCH_DB_MAX_OPEN_CONNS"
	envMaxIdleConns    = "TOLLARCH_DB_MAX_IDLE_CONNS"
	envConnMaxLifetime = "TOLLARCH_DB_CONN_MAX_LIFETIME"
)

// PoolOptions holds validated, bounded connection pool settings.
type PoolOptions struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
}

// DefaultPoolOptions returns the safe finite default connection pool settings.
func DefaultPoolOptions() PoolOptions {
	return PoolOptions{
		MaxOpenConns:    DefaultMaxOpenConns,
		MaxIdleConns:    DefaultMaxIdleConns,
		ConnMaxLifetime: DefaultConnMaxLifetime,
	}
}

// ParsePoolOptionsFromEnv parses TOLLARCH_DB_MAX_OPEN_CONNS,
// TOLLARCH_DB_MAX_IDLE_CONNS, and TOLLARCH_DB_CONN_MAX_LIFETIME using getenv.
// Invalid, zero, negative, or out-of-range values fall back safely to finite
// defaults without logging raw environment values.
func ParsePoolOptionsFromEnv(getenv func(string) string) PoolOptions {
	opts := DefaultPoolOptions()
	if getenv == nil {
		return opts
	}

	if v, ok := parseBoundedInt(getenv(envMaxOpenConns), 1, MaxAllowedOpenConns); ok {
		opts.MaxOpenConns = v
	}
	if v, ok := parseBoundedInt(getenv(envMaxIdleConns), 1, MaxAllowedIdleConns); ok {
		opts.MaxIdleConns = v
	}
	if d, ok := parseBoundedDuration(getenv(envConnMaxLifetime), time.Nanosecond, MaxAllowedConnMaxLifetime); ok {
		opts.ConnMaxLifetime = d
	}

	if opts.MaxIdleConns > opts.MaxOpenConns {
		opts.MaxIdleConns = opts.MaxOpenConns
	}
	return opts
}

// Apply configures pool with the validated PoolOptions.
func (o PoolOptions) Apply(pool *sql.DB) {
	if pool == nil {
		return
	}
	pool.SetMaxOpenConns(o.MaxOpenConns)
	pool.SetMaxIdleConns(o.MaxIdleConns)
	pool.SetConnMaxLifetime(o.ConnMaxLifetime)
}

func parseBoundedInt(raw string, minVal, maxVal int) (int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < minVal || n > maxVal {
		return 0, false
	}
	return n, true
}

func parseBoundedDuration(raw string, minVal, maxVal time.Duration) (time.Duration, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d < minVal || d > maxVal {
		return 0, false
	}
	return d, true
}

// Rebind rewrites SQL parameter placeholders ("?") for the target dialect.
//
// For DialectSQLite, query is returned unchanged.
// For DialectPostgres, unquoted "?" placeholders are rewritten sequentially to
// "$1", "$2", ... while strictly preserving "?" inside:
//   - single-quoted string literals (including ” escapes and E'...' backslash escapes)
//   - double-quoted identifiers (including "" escapes)
//   - line comments (-- ... to end of line)
//   - block comments (/* ... */, including PostgreSQL nested block comments)
//
// Outside quotes and comments, "??" is treated as an escape for a literal "?"
// (for example, PostgreSQL JSONB key-existence operators) and emits a single "?"
// without advancing the parameter counter.
func Rebind(d Dialect, query string) string {
	if d != DialectPostgres || !strings.ContainsRune(query, '?') {
		return query
	}

	var b strings.Builder
	b.Grow(len(query) + 16)

	paramIdx := 0
	n := len(query)
	for i := 0; i < n; {
		ch := query[i]

		// Single-quoted string literal ('...'), including PostgreSQL E'...' escape strings.
		if ch == '\'' {
			isEscapeStr := i > 0 && (query[i-1] == 'E' || query[i-1] == 'e') &&
				(i == 1 || !isIdentChar(query[i-2]))
			b.WriteByte(ch)
			i++
			for i < n {
				c := query[i]
				b.WriteByte(c)
				i++
				if isEscapeStr && c == '\\' && i < n {
					b.WriteByte(query[i])
					i++
					continue
				}
				if c == '\'' {
					if i < n && query[i] == '\'' {
						// Escaped single quote ('') inside string literal.
						b.WriteByte(query[i])
						i++
						continue
					}
					break
				}
			}
			continue
		}

		// Double-quoted identifier ("...").
		if ch == '"' {
			b.WriteByte(ch)
			i++
			for i < n {
				c := query[i]
				b.WriteByte(c)
				i++
				if c == '"' {
					if i < n && query[i] == '"' {
						// Escaped double quote ("") inside identifier.
						b.WriteByte(query[i])
						i++
						continue
					}
					break
				}
			}
			continue
		}

		// PostgreSQL dollar-quoted string literal ($$...$$ or $tag$...$tag$).
		if ch == '$' {
			if tag, ok := scanDollarQuoteTag(query, i); ok {
				b.WriteString(tag)
				i += len(tag)
				if end := strings.Index(query[i:], tag); end >= 0 {
					b.WriteString(query[i : i+end+len(tag)])
					i += end + len(tag)
				} else {
					b.WriteString(query[i:])
					i = n
				}
				continue
			}
		}

		// Line comment (-- ...).
		if ch == '-' && i+1 < n && query[i+1] == '-' {
			b.WriteString("--")
			i += 2
			for i < n {
				c := query[i]
				b.WriteByte(c)
				i++
				if c == '\n' {
					break
				}
			}
			continue
		}

		// Block comment (/* ... */), supporting PostgreSQL nested block comments.
		if ch == '/' && i+1 < n && query[i+1] == '*' {
			b.WriteString("/*")
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if query[i] == '/' && i+1 < n && query[i+1] == '*' {
					b.WriteString("/*")
					i += 2
					depth++
					continue
				}
				if query[i] == '*' && i+1 < n && query[i+1] == '/' {
					b.WriteString("*/")
					i += 2
					depth--
					continue
				}
				b.WriteByte(query[i])
				i++
			}
			continue
		}

		// Bind placeholder (?) or escaped literal (??).
		if ch == '?' {
			if i+1 < n && query[i+1] == '?' {
				b.WriteByte('?')
				i += 2
				continue
			}
			paramIdx++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(paramIdx))
			i++
			continue
		}

		b.WriteByte(ch)
		i++
	}

	return b.String()
}

func isIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '_' || c == '$'
}

const advisoryLockDomain = "tollarch:advisory_lock:v1"

// AdvisoryLockKey derives a deterministic signed 64-bit integer key from
// namespace and id using domain-separated SHA-256, suitable for PostgreSQL's
// pg_advisory_xact_lock(bigint).
func AdvisoryLockKey(namespace, id string) int64 {
	h := sha256.New()
	var lenBuf [8]byte

	_, _ = h.Write([]byte(advisoryLockDomain))
	_, _ = h.Write([]byte{0})

	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(namespace)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(namespace))
	_, _ = h.Write([]byte{0})

	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(id)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(id))

	sum := h.Sum(nil)
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

func scanDollarQuoteTag(s string, start int) (string, bool) {
	if start >= len(s) || s[start] != '$' {
		return "", false
	}
	// Match $$ or $[A-Za-z_][A-Za-z0-9_]*$ (never numeric $1, $2 bind parameters).
	if start+1 < len(s) && s[start+1] == '$' {
		return "$$", true
	}
	if start+1 >= len(s) {
		return "", false
	}
	c := s[start+1]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
		return "", false
	}
	for j := start + 2; j < len(s); j++ {
		ch := s[j]
		if ch == '$' {
			return s[start : j+1], true
		}
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_') {
			return "", false
		}
	}
	return "", false
}
