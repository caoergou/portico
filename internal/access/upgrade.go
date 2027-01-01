package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/caoergou/tollarch/internal/db"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	DefaultBackupRetention = 5
	backupTimeFormat       = "20060102T150405.000000000Z"
	upgradeMetadataDDL     = `CREATE TABLE IF NOT EXISTS tollarch_upgrade_metadata (name TEXT PRIMARY KEY, value TEXT NOT NULL)`
	versionPattern         = `[A-Za-z0-9][A-Za-z0-9.+_-]{0,127}`
)

var (
	programVersionPattern = regexp.MustCompile(`^` + versionPattern + `$`)
	backupNamePattern     = regexp.MustCompile(`^pre-` + versionPattern + `-([0-9]{8}T[0-9]{6}\.[0-9]{9}Z)\.db$`)
	// 后续生产迁移按数据版本递增追加。
	sqliteMigrations = []sqliteMigration{
		// v0.1.0 is the first public release target. The withdrawn private
		// preview with that label predates data version 2.
		{version: 2, minimumProgram: "v0.1.0", apply: migrateV2LimitCurrencies},
		{version: 3, minimumProgram: "v0.1.0", apply: migrateV3BillingGroupID},
		{version: 4, minimumProgram: "v0.1.0", apply: migrateV4CostEstimated},
	}
)

// TargetSchemaVersion returns the latest SQLite/PostgreSQL schema data version.
func TargetSchemaVersion() int {
	if len(sqliteMigrations) == 0 {
		return 1
	}
	return sqliteMigrations[len(sqliteMigrations)-1].version
}

func sqliteTableHasColumnTx(ctx context.Context, q db.RowQuerier, table, column string) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('%s') WHERE name = ?)`, table), column).Scan(&exists)
	return exists, err
}

func migrateV2LimitCurrencies(tx *sql.Tx) error {
	ctx := context.Background()
	for _, col := range []struct {
		table, name string
	}{
		{"groups", "shared_pool_currency"},
		{"api_keys", "sub_budget_currency"},
	} {
		has, err := sqliteTableHasColumnTx(ctx, tx, col.table, col.name)
		if err != nil {
			return err
		}
		if !has {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s TEXT NOT NULL DEFAULT 'USD'`, col.table, col.name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// migrateV3BillingGroupID renames the billing-group columns of the existing
// tables. New databases already have the new name and skip each rename.
func migrateV3BillingGroupID(tx *sql.Tx) error {
	ctx := context.Background()
	for _, table := range []string{"principals", "api_keys", "ledger_events", "audit_events"} {
		if err := renameSQLiteColumnTx(ctx, tx, table, "team_id", "billing_group_id"); err != nil {
			return err
		}
	}
	return nil
}

func renameSQLiteColumnTx(ctx context.Context, tx *sql.Tx, table, from, to string) error {
	hasOld, err := sqliteTableHasColumnTx(ctx, tx, table, from)
	if err != nil {
		return err
	}
	if !hasOld {
		return nil
	}
	hasNew, err := sqliteTableHasColumnTx(ctx, tx, table, to)
	if err != nil {
		return err
	}
	if hasNew {
		return nil
	}
	_, err = tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s RENAME COLUMN %s TO %s`, table, from, to))
	return err
}

const costEstimatedColumn = `cost_estimated INTEGER NOT NULL DEFAULT 0 CHECK (cost_estimated IN (0, 1))`

func migrateV4CostEstimated(tx *sql.Tx) error {
	return addSQLiteCostEstimated(context.Background(), tx, tx)
}

func addSQLiteCostEstimated(ctx context.Context, q db.RowQuerier, exec db.TxExecer) error {
	has, err := sqliteTableHasColumnTx(ctx, q, "ledger_events", "cost_estimated")
	if err != nil || has {
		return err
	}
	_, err = exec.ExecContext(ctx, `ALTER TABLE ledger_events ADD COLUMN `+costEstimatedColumn)
	return err
}

// UpgradeOptions controls backups for a persistent SQLite store. BackupDir is a directory name inside the data volume.
type UpgradeOptions struct {
	ProgramVersion  string
	BackupDir       string
	BackupRetention int
	migrations      []sqliteMigration
}

type sqliteMigration struct {
	version        int
	minimumProgram string
	apply          func(*sql.Tx) error
}

func (o UpgradeOptions) validate() error {
	if o.ProgramVersion != "" && !programVersionPattern.MatchString(o.ProgramVersion) {
		return errors.New("invalid program version for SQLite upgrades")
	}
	if o.BackupDir != "" && (filepath.Base(o.BackupDir) != o.BackupDir || o.BackupDir == "." || o.BackupDir == "..") {
		return errors.New("backup directory must be a directory name inside the data volume")
	}
	if o.BackupRetention < 0 {
		return errors.New("backup retention must be positive")
	}
	for i, m := range o.migrations {
		if m.version != sqliteSchemaVersion+i+1 || !programVersionPattern.MatchString(m.minimumProgram) || m.apply == nil {
			return errors.New("invalid SQLite migration list")
		}
	}
	return nil
}

type sqliteUpgrade struct {
	dataVersion int
	transition  string
	dir, name   string
	retain      int
	record      bool
}

// SQLite locates journals next to the real database name. Looking for them
// next to a symlink can make a live WAL database appear safe for immutable=1.
func sqliteDatabasePath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", upgradeError("resolve SQLite database", err)
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", upgradeError("resolve SQLite database", err)
	}
	return abs, nil
}

// Hard links have no canonical filename, so another name can have a different WAL.
func checkSQLiteLinks(info fs.FileInfo) error {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
		return errors.New("SQLite database has multiple hard links and may have separate journals. Use a standalone SQLite backup with a single filename")
	}
	return nil
}

// openSQLitePreflight reads committed WAL frames under the data directory lock.
func openSQLitePreflight(path string) (*sql.DB, error) {
	dbPath, err := sqliteDatabasePath(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath), RawQuery: "mode=ro&_pragma=busy_timeout(5000)&_pragma=trusted_schema(OFF)&_pragma=temp_store(MEMORY)"}
	immutable, hasWAL := true, false
	for _, suffix := range []string{"-wal", "-journal"} {
		journal, err := os.Stat(dbPath + suffix)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, upgradeError("inspect SQLite journal", err)
		}
		if journal != nil && journal.Size() != 0 {
			immutable = false
			hasWAL = hasWAL || suffix == "-wal"
		}
	}
	if immutable {
		// 目录已锁定，且没有待重放的日志。
		u.RawQuery += "&immutable=1"
	} else if hasWAL {
		if _, err := os.Lstat(dbPath + "-shm"); errors.Is(err, fs.ErrNotExist) {
			// 目录锁保护只读连接；unix-none 让 SQLite 不写 -shm，也不申请写锁。
			u.RawQuery += "&vfs=unix-none&_pragma=locking_mode(EXCLUSIVE)"
		} else if err != nil {
			return nil, upgradeError("inspect SQLite WAL index", err)
		}
	}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, upgradeError("open SQLite database read-only", err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func prepareSQLiteUpgrade(dataDir, dbPath string, o UpgradeOptions) (sqliteUpgrade, error) {
	info, err := os.Stat(dbPath)
	if errors.Is(err, fs.ErrNotExist) {
		return sqliteUpgrade{}, nil
	}
	if err != nil {
		return sqliteUpgrade{}, upgradeError("inspect SQLite database", err)
	}
	if !info.Mode().IsRegular() {
		return sqliteUpgrade{}, errors.New("SQLite database path is not a regular file")
	}
	if err := checkSQLiteLinks(info); err != nil {
		return sqliteUpgrade{}, err
	}
	if info.Size() == 0 {
		return sqliteUpgrade{}, nil
	}
	db, err := openSQLitePreflight(dbPath)
	if err != nil {
		return sqliteUpgrade{}, err
	}
	defer db.Close()
	version, tracked, err := readSQLiteVersion(context.Background(), db)
	if err != nil {
		return sqliteUpgrade{}, err
	}
	if !tracked {
		return sqliteUpgrade{}, errors.New("unversioned SQLite database: missing schema_migrations table")
	}
	maxVersion := sqliteSchemaVersion + len(o.migrations)
	if version > maxVersion {
		minimum, _ := readUpgradeMetadata(db, fmt.Sprintf("minimum_program_%d", version))
		return sqliteUpgrade{}, unsupportedSchemaVersionError("SQLite", int64(version), int64(maxVersion), minimum, o.ProgramVersion)
	}
	previous, err := readUpgradeMetadata(db, "last_program")
	if err != nil {
		return sqliteUpgrade{}, upgradeError("read last successful Tollarch version", err)
	}
	startup := sqliteUpgrade{dataVersion: version}
	if version >= maxVersion && o.ProgramVersion == "" {
		return startup, nil
	}
	startup.transition = fmt.Sprintf("backup/%s/%s/%d", previous, o.ProgramVersion, maxVersion)
	startup.dir, err = upgradeBackupDir(dataDir, o.BackupDir)
	if err != nil {
		return sqliteUpgrade{}, err
	}
	startup.retain = o.BackupRetention
	if startup.retain == 0 {
		startup.retain = DefaultBackupRetention
	}
	name, err := readUpgradeMetadata(db, startup.transition)
	if err != nil {
		return sqliteUpgrade{}, upgradeError("read SQLite upgrade backup record", err)
	}
	if name != "" {
		if !backupNamePattern.MatchString(name) {
			return sqliteUpgrade{}, errors.New("invalid SQLite upgrade backup record")
		}
		if err := verifyUpgradeBackup(startup.dir, name); err != nil {
			return sqliteUpgrade{}, err
		}
		startup.name = name
		return startup, nil
	}
	if version >= maxVersion && previous == o.ProgramVersion {
		return sqliteUpgrade{dataVersion: version}, nil
	}
	if !programVersionPattern.MatchString(previous) {
		previous = "unknown"
	}
	startup.name, err = backupSQLite(db, startup.dir, previous)
	startup.record = err == nil
	return startup, err
}

// Inspect both spellings before backup or DDL. Never combine histories
// after two server versions have independently initialized the database.
func legacyMetadata(ctx context.Context, q db.RowQuerier, d db.Dialect) (bool, error) {
	query := `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='portico_upgrade_metadata'),
                  EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='tollarch_upgrade_metadata')`
	if d == db.DialectPostgres {
		query = "SELECT to_regclass('portico_upgrade_metadata') IS NOT NULL, to_regclass('tollarch_upgrade_metadata') IS NOT NULL"
	}
	var old, current bool
	if err := q.QueryRowContext(ctx, query).Scan(&old, &current); err != nil {
		return false, err
	}
	if old && current {
		return false, errors.New("conflicting upgrade metadata tables: restore a single consistent database backup")
	}
	return old, nil
}

func renameLegacyMetadata(ctx context.Context, d db.Dialect, exec db.TxExecer) error {
	q, ok := exec.(db.RowQuerier)
	if !ok {
		return errors.New("cannot inspect upgrade metadata")
	}
	old, err := legacyMetadata(ctx, q, d)
	if err != nil || !old {
		return err
	}
	_, err = exec.ExecContext(ctx, "ALTER TABLE portico_upgrade_metadata RENAME TO tollarch_upgrade_metadata")
	return err
}

func readUpgradeMetadata(conn *sql.DB, name string) (string, error) {
	old, err := legacyMetadata(context.Background(), conn, db.DialectSQLite)
	if err != nil {
		return "", err
	}
	if old {
		var value string
		err = conn.QueryRow("SELECT value FROM portico_upgrade_metadata WHERE name = ?", name).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return value, err
	}
	return readCurrentMetadata(conn, name)
}

func readCurrentMetadata(db *sql.DB, name string) (string, error) {
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='tollarch_upgrade_metadata')`).Scan(&exists); err != nil || !exists {
		return "", err
	}
	var value string
	err := db.QueryRow(`SELECT value FROM tollarch_upgrade_metadata WHERE name = ?`, name).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *SQLiteStore) recordUpgradeBackup() error {
	if !s.upgrade.record {
		return nil
	}
	// 待启动记录要先于任何迁移提交，失败重启才能找到原始快照。
	if _, err := s.db.Exec(`PRAGMA synchronous=FULL`); err != nil {
		return upgradeError("enable durable SQLite upgrade log", err)
	}
	if err := renameLegacyMetadata(context.Background(), db.DialectSQLite, s.db); err != nil {
		return upgradeError("rename SQLite upgrade metadata", err)
	}
	if _, err := s.db.Exec(upgradeMetadataDDL); err != nil {
		return upgradeError("initialize SQLite upgrade metadata", err)
	}
	if _, err := s.db.Exec(`INSERT INTO tollarch_upgrade_metadata(name, value) VALUES (?, ?)`, s.upgrade.transition, s.upgrade.name); err != nil {
		return upgradeError("record SQLite upgrade backup", err)
	}
	return nil
}

// MarkProgramStarted records a version only after the application's startup checks pass.
func (s *SQLiteStore) MarkProgramStarted(version string) error {
	if s.Dialect() == db.DialectPostgres {
		if version == "" {
			return nil
		}
		if !programVersionPattern.MatchString(version) {
			return errors.New("invalid program version for SQLite upgrades")
		}
		return s.WithTx(context.Background(), func(tx *sql.Tx) error {
			if err := s.markSignInsRecorded(tx, version); err != nil {
				return err
			}
			_, err := tx.Exec(s.rebind(`INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('last_program', ?)
				ON CONFLICT(name) DO UPDATE SET value=excluded.value`), version)
			return err
		})
	}
	if s.dataDir == "" {
		return nil
	}
	if version != "" && !programVersionPattern.MatchString(version) {
		return errors.New("invalid program version for SQLite upgrades")
	}
	u := s.upgrade
	if u.name != "" {
		// 先持久化启动结果，再删除快照。
		if _, err := s.db.Exec(`PRAGMA synchronous=FULL`); err != nil {
			return upgradeError("enable durable SQLite startup record", err)
		}
		defer s.db.Exec(`PRAGMA synchronous=NORMAL`)
	}
	if version != "" || u.transition != "" {
		err := s.WithTx(context.Background(), func(tx *sql.Tx) error {
			if version != "" {
				if err := s.markSignInsRecorded(tx, version); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('last_program', ?)
					ON CONFLICT(name) DO UPDATE SET value=excluded.value WHERE value <> excluded.value`, version); err != nil {
					return err
				}
			}
			_, err := tx.Exec(`DELETE FROM tollarch_upgrade_metadata WHERE name LIKE 'backup/%'`)
			return err
		})
		if err != nil {
			return upgradeError("record successful Tollarch version", err)
		}
	}
	if u.name != "" {
		if err := pruneSQLiteBackups(u.dir, u.name, u.retain); err != nil {
			slog.Warn(upgradeError("prune SQLite upgrade backups", err).Error())
		}
	}
	return nil
}

func (s *SQLiteStore) applySQLiteMigrations(version int, migrations []sqliteMigration) error {
	version, err := s.initSQLiteVersion(version)
	if err != nil {
		return upgradeError("initialize SQLite data version", err)
	}
	for _, m := range migrations {
		if m.version > version {
			if err := s.applySQLiteMigration(m); err != nil {
				return upgradeError(fmt.Sprintf("apply SQLite data migration %d", m.version), err)
			}
		}
	}
	return nil
}

func (s *SQLiteStore) applySQLiteMigration(m sqliteMigration) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.apply(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO tollarch_upgrade_metadata(name, value) VALUES (?, ?)`,
		fmt.Sprintf("minimum_program_%d", m.version), m.minimumProgram); err != nil {
		return err
	}
	if err := db.AdvanceMigration(tx, m.version); err != nil {
		return err
	}
	if err := syncSQLiteVersion(tx, m.version); err != nil {
		return err
	}
	return tx.Commit()
}

func upgradeBackupDir(dataDir, dir string) (string, error) {
	if dir == "" {
		dir = "backups"
	}
	path, err := filepath.Abs(filepath.Join(dataDir, dir))
	if err != nil {
		return "", upgradeError("prepare SQLite backup directory", err)
	}
	return path, nil
}

func checkUpgradeBackupDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return upgradeError("inspect SQLite backup directory", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o007 != 0 || info.Mode().Perm()&0o220 == 0 {
		return errors.New("SQLite backup directory must be a writable directory with no permissions for other users")
	}
	return repairBackupMode(dir, info, 0o700)
}

func verifyUpgradeBackup(dir, name string) error {
	if err := checkUpgradeBackupDir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return upgradeError("inspect recorded SQLite upgrade backup", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o007 != 0 || info.Size() == 0 {
		return errors.New("recorded SQLite upgrade backup must be a non-empty regular file with no permissions for other users")
	}
	return repairBackupMode(path, info, 0o600)
}

func repairBackupMode(path string, info fs.FileInfo, want fs.FileMode) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || info.Mode()&^fs.ModeType == want {
		return nil
	}
	if err := os.Chmod(path, want); err != nil {
		return upgradeError("set SQLite backup permissions", err)
	}
	return nil
}

func backupSQLite(db *sql.DB, dir, previous string) (string, error) {
	if err := os.Mkdir(dir, 0o700); err == nil {
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", upgradeError("set SQLite backup directory permissions", err)
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return "", upgradeError("create SQLite backup directory", err)
	}
	if err := checkUpgradeBackupDir(dir); err != nil {
		return "", err
	}
	name := "pre-" + previous + "-" + time.Now().UTC().Format(backupTimeFormat) + ".db"
	if err := snapshotSQLite(db, dir, name); err != nil {
		return "", err
	}
	slog.Info("SQLite upgrade backup created", "backup", name)
	return name, nil
}

func snapshotSQLite(db *sql.DB, dir, name string) error {
	f, err := os.CreateTemp(dir, ".pre-*.tmp")
	if err != nil {
		return upgradeError("create SQLite backup file", err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return upgradeError("set SQLite backup permissions", err)
	}
	if _, err := db.Exec(`VACUUM INTO ?`, f.Name()); err != nil {
		return upgradeError("write SQLite backup (VACUUM INTO)", err)
	}
	if err := f.Sync(); err != nil {
		return upgradeError("sync SQLite backup", err)
	}
	path := filepath.Join(dir, name)
	if err := os.Link(f.Name(), path); err != nil {
		return upgradeError("publish SQLite backup", err)
	}
	if err := syncBackupDir(dir); err != nil {
		_ = os.Remove(path)
		return upgradeError("sync SQLite backup directory", err)
	}
	return nil
}

func syncBackupDir(dir string) error {
	// 首次创建备份目录后，父目录也需要同步。
	for _, path := range []string{dir, filepath.Dir(dir)} {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		err = f.Sync()
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func pruneSQLiteBackups(dir, newest string, retain int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type backup struct{ name, stamp string }
	var backups []backup
	for _, entry := range entries {
		if entry.Name() == newest {
			// 系统时间回拨也不能删掉本次迁移的备份。
			continue
		}
		if match := backupNamePattern.FindStringSubmatch(entry.Name()); match != nil && entry.Type().IsRegular() {
			backups = append(backups, backup{entry.Name(), match[1]})
		}
	}
	slices.SortFunc(backups, func(a, b backup) int { return strings.Compare(b.stamp, a.stamp) })
	for _, old := range backups[min(retain-1, len(backups)):] {
		if err := os.Remove(filepath.Join(dir, old.name)); err != nil {
			return err
		}
	}
	return nil
}

func upgradeError(operation string, err error) error {
	var sqliteErr *sqlite.Error
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s: file not found", operation)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%s: permission denied", operation)
	case errors.Is(err, syscall.EROFS):
		return fmt.Errorf("%s: read-only filesystem", operation)
	case errors.Is(err, syscall.ENOSPC), errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_FULL:
		return fmt.Errorf("%s: no space left on the data volume", operation)
	case errors.As(err, &sqliteErr):
		return fmt.Errorf("%s: SQLite error %d", operation, sqliteErr.Code())
	default:
		return fmt.Errorf("%s: filesystem operation failed", operation)
	}
}

func unsupportedSchemaVersionError(engine string, ver, maxVersion int64, minimum, programVersion string) error {
	if programVersionPattern.MatchString(minimum) && minimum != programVersion {
		return fmt.Errorf("%s data version %d is newer than supported version %d; requires Tollarch %s or a release that supports data version %d", engine, ver, maxVersion, minimum, ver)
	}
	return fmt.Errorf("%s data version %d is newer than supported version %d; use a Tollarch release that supports data version %d or restore a compatible backup", engine, ver, maxVersion, ver)
}
