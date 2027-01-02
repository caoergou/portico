package access

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"math/big"
	"strings"
	"time"
)

// CLILoginTTL 是一次命令行登录从发起到领取密钥的总时限。
const CLILoginTTL = 10 * time.Minute

const (
	// 结束后的记录再保留一小时，用来区分“已过期”和“不存在”。
	cliLoginRetention    = time.Hour
	maxCLILogins         = 1000
	maxCLILoginsBySource = 30
	// 去掉 0/O、1/I/L、U 等容易看错的字符。
	cliLoginAlphabet = "23456789ABCDEFGHJKMNPQRSTVWXYZ"
)

const (
	CLILoginPending   = "pending"
	CLILoginApproved  = "approved"
	CLILoginDenied    = "denied"
	CLILoginCancelled = "cancelled"
	CLILoginUsed      = "used"
	// CLILoginExpired 由时间推出，不写入数据库。
	CLILoginExpired = "expired"
)

var (
	ErrCLILoginLimit   = errors.New("too many command-line sign-ins are waiting")
	ErrCLILoginUnknown = errors.New("unknown command-line sign-in")
	ErrCLILoginClosed  = errors.New("command-line sign-in is no longer waiting")
)

// CLILogin 是网页确认时可见的登录信息，不含密文与摘要。
type CLILogin struct {
	Name      string
	System    string
	Address   string // 发起登录的 IP；无法确定时为空，处理后清空
	Status    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// StartCLILogin 登记一次等待确认的登录。code 出现在链接里，secret 只交给终端，库里只存两者的摘要。
// source 是限流用的来源，address 是给成员核对的 IP。
func (s *Service) StartCLILogin(ctx context.Context, name, system, source, address string) (code, secret string, expires time.Time, err error) {
	st := s.activeStore()
	if st == nil {
		return "", "", time.Time{}, ErrKeysDisabled
	}
	if code, err = newCLILoginCode(); err != nil {
		return "", "", time.Time{}, err
	}
	var raw [32]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", "", time.Time{}, err
	}
	secret = base64.RawURLEncoding.EncodeToString(raw[:])
	sourceHash := hashKey("cli-login-source:" + source)
	st.mu.Lock()
	defer st.mu.Unlock()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC().Truncate(time.Millisecond)
		expires = now.Add(CLILoginTTL)
		if _, err := tx.ExecContext(ctx, `DELETE FROM cli_logins WHERE expires_ms <= ?`, now.Add(-cliLoginRetention).UnixMilli()); err != nil {
			return err
		}
		// 未到期的记录全部计入，包括已拒绝和已取消的，反复发起不能绕过上限。
		var total, fromSource int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM cli_logins WHERE expires_ms > ?`, now.UnixMilli()).Scan(&total); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM cli_logins WHERE source_hash = ? AND expires_ms > ?`, sourceHash, now.UnixMilli()).Scan(&fromSource); err != nil {
			return err
		}
		if total >= maxCLILogins || fromSource >= maxCLILoginsBySource {
			return ErrCLILoginLimit
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO cli_logins (code_hash, secret_hash, source_hash, name, system, address, status, user_id, created_ms, expires_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?)`, hashKey(code), hashKey(secret), sourceHash, name, system, address, CLILoginPending, now.UnixMilli(), expires.UnixMilli())
		return err
	})
	if err != nil {
		return "", "", time.Time{}, err
	}
	return code, secret, expires, nil
}

func newCLILoginCode() (string, error) {
	out := make([]byte, 0, 9)
	size := big.NewInt(int64(len(cliLoginAlphabet)))
	for i := range 8 {
		if i == 4 {
			out = append(out, '-')
		}
		n, err := rand.Int(rand.Reader, size)
		if err != nil {
			return "", err
		}
		out = append(out, cliLoginAlphabet[n.Int64()])
	}
	return string(out), nil
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type rowsQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// readCLILogin 按 column（code_hash 或 secret_hash）读取一行，并按当前时间推出是否过期。
func readCLILogin(ctx context.Context, q rowQuerier, column, value string, now time.Time) (CLILogin, string, error) {
	var out CLILogin
	var user string
	var created, expires int64
	err := q.QueryRowContext(ctx, `SELECT name, system, address, status, user_id, created_ms, expires_ms FROM cli_logins WHERE `+column+` = ?`, hashKey(value)).
		Scan(&out.Name, &out.System, &out.Address, &out.Status, &user, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return CLILogin{}, "", ErrCLILoginUnknown
	}
	if err != nil {
		return CLILogin{}, "", err
	}
	out.CreatedAt, out.ExpiresAt = time.UnixMilli(created).UTC(), time.UnixMilli(expires).UTC()
	if (out.Status == CLILoginPending || out.Status == CLILoginApproved) && !out.ExpiresAt.After(now) {
		out.Status = CLILoginExpired
	}
	return out, user, nil
}

// LookupCLILogin 供已登录成员按链接里的 code 查看这次登录。
func (s *Service) LookupCLILogin(ctx context.Context, code string) (CLILogin, error) {
	st := s.activeStore()
	if st == nil {
		return CLILogin{}, ErrKeysDisabled
	}
	out, _, err := readCLILogin(ctx, st.sql.db, "code_hash", code, time.Now())
	return out, err
}

// DecideCLILogin 记录成员的允许或拒绝。只有仍在等待且未过期的登录能被处理一次。
func (s *Service) DecideCLILogin(ctx context.Context, code, user string, allow bool, requestID string) error {
	_, err := s.DecideCLILoginWithKeyID(ctx, code, user, allow, requestID)
	return err
}

// cliLoginKeyID 让确认和领取这次登录的两个副本使用同一个公开 ID。
// 输入是这次登录独有的 256 位随机值的摘要。另加用途前缀再散列，ID 本身不能领取密钥。
// 个人密钥仍在领取时独立随机生成。
func cliLoginKeyID(secretHash string) string {
	return hashKey("cli-login-key-id:" + secretHash)[:32]
}

// DecideCLILoginWithKeyID 只在允许登录并提交审计后返回这次登录将签发的密钥 ID。
func (s *Service) DecideCLILoginWithKeyID(ctx context.Context, code, user string, allow bool, requestID string) (string, error) {
	st := s.activeStore()
	if st == nil {
		return "", ErrKeysDisabled
	}
	status, action := CLILoginDenied, "cli_login.deny"
	if allow {
		status, action = CLILoginApproved, "cli_login.allow"
	}
	hash := hashKey(code)
	st.mu.Lock()
	defer st.mu.Unlock()
	var secretHash string
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		if err := humanEnabledTx(ctx, tx, user); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `UPDATE cli_logins SET status = ?, user_id = ?, address = ''
			WHERE code_hash = ? AND status = ? AND expires_ms > ? RETURNING secret_hash`,
			status, user, hash, CLILoginPending, now.UnixMilli()).Scan(&secretHash)
		if errors.Is(err, sql.ErrNoRows) {
			if _, _, err := readCLILogin(ctx, tx, "code_hash", code, now); err != nil {
				return err
			}
			return ErrCLILoginClosed
		}
		if err != nil {
			return err
		}
		_, err = st.sql.InsertAuditEventTx(ctx, tx, AuditEvent{RequestID: requestID, Actor: user,
			AuthMethod: "oidc_session", Action: action, TargetKind: "cli_login", TargetID: hash,
			ChangedFields: []string{"status"}, CreatedAt: now})
		return err
	})
	if err != nil || !allow {
		return "", err
	}
	return cliLoginKeyID(secretHash), nil
}

// CollectCLILogin 供终端凭 secret 查询结果。已允许时在同一事务里把登录标为已使用、
// 签发个人密钥并写审计，因此明文密钥从不落库，也只会返回一次。
func (s *Service) CollectCLILogin(ctx context.Context, secret, requestID string) (status, key, user string, err error) {
	st := s.activeStore()
	if st == nil {
		return "", "", "", ErrKeysDisabled
	}
	login, user, err := readCLILogin(ctx, st.sql.db, "secret_hash", secret, time.Now())
	if err != nil || login.Status != CLILoginApproved {
		return login.Status, "", "", err
	}
	// 允许之后账号可能已停用或被移出组织。
	if _, err := s.PrincipalFor(user); errors.Is(err, ErrUnauthenticated) {
		return CLILoginDenied, "", "", nil
	} else if err != nil {
		return "", "", "", err
	}
	key, err = s.issueCLILoginKey(ctx, secret, user, login, requestID)
	switch {
	case errors.Is(err, ErrUnauthenticated):
		return CLILoginDenied, "", "", nil
	case errors.Is(err, ErrCLILoginClosed):
		// 另一个请求先完成了领取，或允许被撤回；按最新状态回答。
		login, _, err := readCLILogin(ctx, st.sql.db, "secret_hash", secret, time.Now())
		return login.Status, "", "", err
	case err != nil:
		return "", "", "", err
	}
	return CLILoginApproved, key, user, nil
}

// issueCLILoginKey 只在登录仍为已允许且未过期时签发；并发领取中只有第一个能改动该行。
func (s *Service) issueCLILoginKey(ctx context.Context, secret, user string, login CLILogin, requestID string) (string, error) {
	st := s.activeStore()
	plain, prefix, err := GeneratePersonalKey()
	if err != nil {
		return "", err
	}
	secretHash := hashKey(secret)
	id, name := cliLoginKeyID(secretHash), login.Name+cliKeySuffix
	st.mu.Lock()
	defer st.mu.Unlock()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		result, err := tx.ExecContext(ctx, `UPDATE cli_logins SET status = ? WHERE secret_hash = ? AND user_id = ? AND status = ? AND expires_ms > ?`,
			CLILoginUsed, secretHash, user, CLILoginApproved, now.UnixMilli())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrCLILoginClosed
		}
		if _, err := st.sql.InsertAuditEventTx(ctx, tx, AuditEvent{RequestID: requestID, Actor: user,
			AuthMethod: "cli_login", Action: "cli_login.collect", TargetKind: "api_key", TargetID: id,
			TargetName: SafeKeyLabel(name, prefix), ChangedFields: []string{"api_key.created"}, Changes: []AuditChange{{Field: "system", To: login.System}}, CreatedAt: now}); err != nil {
			return err
		}
		return st.createPersonalKeyTx(ctx, tx, StoredKey{ID: id, User: user, Name: name,
			Prefix: prefix, Hash: hashKey(plain), Created: now})
	})
	if err != nil {
		return "", err
	}
	return plain, nil
}

// CancelCLILogin 供终端在退出时放弃登录，返回最终状态。
func (s *Service) CancelCLILogin(ctx context.Context, secret string) (string, error) {
	st := s.activeStore()
	if st == nil {
		return "", ErrKeysDisabled
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var status string
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE cli_logins SET status = ?, address = '' WHERE secret_hash = ? AND status IN (?, ?)`,
			CLILoginCancelled, hashKey(secret), CLILoginPending, CLILoginApproved); err != nil {
			return err
		}
		login, _, err := readCLILogin(ctx, tx, "secret_hash", secret, time.Now())
		status = login.Status
		return err
	})
	return status, err
}

// CLIComputer 是用 tollarch login 登录过、密钥仍然有效的一台电脑。同一台电脑登录几次就有几把密钥，各占一条。
type CLIComputer struct {
	KeyID      string
	Name       string
	System     string // 旧版本没有记录时为空
	Address    string // 密钥最近一次使用的 IP
	SignedInAt time.Time
	LastUsedAt *time.Time
}

const cliKeySuffix = "-tollarch"

// cliComputersTx 列出成员的电脑，最近登录的在前。密钥的来源以操作审计为准，成员可以给自己的密钥起任何名字。
func (s *SQLiteStore) cliComputersTx(ctx context.Context, tx rowsQuerier, user string, now time.Time) ([]CLIComputer, error) {
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT k.id, k.name, COALESCE(k.last_used_ip, ''), k.created_at, k.last_used_at, k.expires_at, a.summary
		FROM api_keys k JOIN audit_events a ON a.target_kind = 'api_key' AND a.target_id = k.id AND a.action = 'cli_login.collect'
		WHERE k.user_id = ? AND k.principal_kind <> 'service' AND k.revoked_at IS NULL
		ORDER BY k.created_at DESC, k.id`), user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CLIComputer{}
	for rows.Next() {
		var c CLIComputer
		var ev AuditEvent
		var created string
		var used, expires sql.NullString
		if err := rows.Scan(&c.KeyID, &c.Name, &c.Address, &created, &used, &expires, &ev.Summary); err != nil {
			return nil, err
		}
		until, err := parseNullTime(expires)
		if err != nil {
			return nil, err
		}
		if until != nil && !until.After(now) {
			continue
		}
		if c.SignedInAt, err = parseTimeFlexible(created); err != nil {
			return nil, err
		}
		if c.LastUsedAt, err = parseNullTime(used); err != nil {
			return nil, err
		}
		if name, ok := strings.CutSuffix(c.Name, cliKeySuffix); ok {
			c.Name = name
		} else {
			c.Name = strings.TrimSuffix(c.Name, "-portico")
		}
		decodeAuditSummary(&ev)
		for _, change := range ev.Changes {
			if change.Field == "system" {
				c.System = change.To
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CLILoginComputers 统计成员仍在用 tollarch login 所发密钥的电脑数。同一台电脑多次登录的密钥同名，只算一次。
func (s *Service) CLILoginComputers(ctx context.Context, user string, now time.Time) (int, error) {
	st := s.activeStore()
	if st == nil {
		return 0, ErrKeysDisabled
	}
	computers, err := st.sql.cliComputersTx(ctx, st.sql.readDB(), user, now)
	if err != nil {
		return 0, err
	}
	names := make(map[string]bool)
	for _, c := range computers {
		names[c.Name] = true
	}
	return len(names), nil
}
