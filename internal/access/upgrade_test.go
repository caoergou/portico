package access

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/seal"
)

const (
	upgradeOld = "v0.1.0"
	upgradeNew = "v0.2.0"
)

func TestUpgradeBackupOnVersionChange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _, key := seedUpgradeStore(t, dir)
	mustUpgrade(t, s.Close())
	mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeNew}).Close())

	db := openUpgradeSnapshot(t, onlyUpgradeBackup(t, dir, upgradeOld))
	var hash, status string
	mustUpgrade(t, db.QueryRow(`SELECT key_hash FROM api_keys WHERE id = ?`, key.ID).Scan(&hash))
	mustUpgrade(t, db.QueryRow(`SELECT status FROM ledger_events WHERE request_id = 'old-request' AND key_id = ?`, key.ID).Scan(&status))
	if hash != key.Hash || status != "ok" {
		t.Fatal("snapshot lost the old key hash or settled ledger status")
	}
}

func TestUpgradeBackupBeforeMigrate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld, migrations: []sqliteMigration{}})
	_, err := old.SQLiteStore().DB().Exec(`DROP INDEX idx_ledger_events_created`)
	mustUpgrade(t, err)
	mustUpgrade(t, old.Close())
	called := false
	set := UpgradeOptions{ProgramVersion: upgradeOld, migrations: []sqliteMigration{{2, upgradeNew, func(*sql.Tx) error {
		called = true
		db := openUpgradeSnapshot(t, onlyUpgradeBackup(t, dir, upgradeOld))
		assertUpgradeVersion(t, db, 1)
		var indexes int
		mustUpgrade(t, db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name = 'idx_ledger_events_created'`).Scan(&indexes))
		if indexes != 0 {
			t.Fatal("additive DDL ran before the snapshot")
		}
		return nil
	}}}}
	s := startUpgradeService(t, dir, set)
	assertUpgradeVersion(t, s.SQLiteStore().DB(), 2)
	if !called {
		t.Fatal("pending migration was skipped")
	}
	mustUpgrade(t, s.Close())
	refused, err := openSQLiteDB(dir, "", UpgradeOptions{ProgramVersion: upgradeOld, migrations: []sqliteMigration{}})
	if refused != nil {
		mustUpgrade(t, refused.Close())
	}
	if err == nil || !strings.Contains(err.Error(), "requires Tollarch "+upgradeNew) {
		t.Fatalf("refusal did not report minimum program version: %v", err)
	}
}

func TestUpgradeNoBackupSameVersion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i := 0; i < 2; i++ {
		mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld}).Close())
		if files := upgradeBackups(t, filepath.Join(dir, "backups")); len(files) != 0 {
			t.Fatalf("start %d created snapshots: %v", i+1, files)
		}
	}
}

func TestUpgradeBackupFailureBlocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "tollarch.db")
	// A legacy rollback-mode DB detects an early switch to WAL in the checksum.
	legacy, err := sql.Open("sqlite", path)
	mustUpgrade(t, err)
	_, err = legacy.Exec(`CREATE TABLE schema_migrations (id INTEGER PRIMARY KEY CHECK (id = 1), version INTEGER NOT NULL CHECK (version > 0)); INSERT INTO schema_migrations VALUES (1, 1); PRAGMA user_version=1`)
	mustUpgrade(t, err)
	mustUpgrade(t, legacy.Close())
	before := upgradeChecksum(t, path)
	mustUpgrade(t, os.Mkdir(filepath.Join(dir, "backups"), 0o500))
	called := false
	store, err := openSQLiteDB(dir, path, UpgradeOptions{ProgramVersion: upgradeNew, migrations: []sqliteMigration{{2, upgradeNew, func(*sql.Tx) error {
		called = true
		return nil
	}}}})
	if store != nil {
		_ = store.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "backup directory") || called || before != upgradeChecksum(t, path) {
		t.Fatalf("backup failure did not block all source writes: err=%v, migration called=%v", err, called)
	}
}

func TestUpgradeNewerDBRefusedBeforeDDL(t *testing.T) {
	t.Parallel()
	for _, journalMode := range []string{"DELETE", "WAL"} {
		t.Run(journalMode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "tollarch.db")
			raw, err := sql.Open("sqlite", path)
			mustUpgrade(t, err)
			defer raw.Close()
			_, err = raw.Exec("CREATE TABLE schema_migrations (id INTEGER PRIMARY KEY CHECK (id = 1), version INTEGER NOT NULL CHECK (version > 0)); INSERT INTO schema_migrations VALUES (1, 9); PRAGMA journal_mode=" + journalMode + "; PRAGMA user_version=9")
			mustUpgrade(t, err)
			if journalMode == "DELETE" {
				mustUpgrade(t, raw.Close())
			}
			before := upgradeChecksum(t, path)
			var walBefore [32]byte
			if journalMode == "WAL" {
				walBefore = upgradeChecksum(t, path+"-wal")
			}
			store, err := openSQLiteDB(dir, path, UpgradeOptions{ProgramVersion: upgradeOld})
			if store != nil {
				_ = store.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "supports data version 9") {
				t.Fatalf("expected newer-data refusal: %v", err)
			}
			t.Logf("%v", err)
			// SQLite may rebuild the transient -shm index; database and WAL bytes must not change.
			if before != upgradeChecksum(t, path) || (journalMode == "WAL" && walBefore != upgradeChecksum(t, path+"-wal")) {
				t.Fatal("refusal modified database or WAL")
			}
			u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
			check, err := sql.Open("sqlite", u.String())
			mustUpgrade(t, err)
			defer check.Close()
			var n int
			mustUpgrade(t, check.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name IN ('idx_ledger_events_created', 'tollarch_upgrade_metadata')`).Scan(&n))
			if n != 0 || len(upgradeBackups(t, filepath.Join(dir, "backups"))) != 0 {
				t.Fatal("refused start ran additive DDL or created a backup")
			}
		})
	}
}

func TestUpgradeNewerWALDoesNotCreateSharedMemory(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", source)
	mustUpgrade(t, err)
	defer db.Close()
	_, err = db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE schema_migrations (id INTEGER PRIMARY KEY CHECK (id = 1), version INTEGER NOT NULL CHECK (version > 0)); INSERT INTO schema_migrations VALUES (1, 9); PRAGMA user_version=9`)
	mustUpgrade(t, err)

	// Model an offline volume with committed WAL frames but no transient index.
	dir := t.TempDir()
	path := filepath.Join(dir, "tollarch.db")
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(source + suffix)
		mustUpgrade(t, err)
		mustUpgrade(t, os.WriteFile(path+suffix, data, 0o600))
	}
	before, walBefore := upgradeChecksum(t, path), upgradeChecksum(t, path+"-wal")
	store, err := openSQLiteDB(dir, path, UpgradeOptions{ProgramVersion: upgradeOld})
	if store != nil {
		mustUpgrade(t, store.Close())
	}
	if err == nil || !strings.Contains(err.Error(), "supports data version 9") {
		t.Fatalf("expected newer-data refusal: %v", err)
	}
	files, err := os.ReadDir(dir)
	mustUpgrade(t, err)
	for _, file := range files {
		switch file.Name() {
		case "tollarch.db", "tollarch.db-wal", ".tollarch.lock":
		default:
			t.Fatalf("refusal created %s", file.Name())
		}
	}
	if before != upgradeChecksum(t, path) || walBefore != upgradeChecksum(t, path+"-wal") {
		t.Fatal("refusal modified database or WAL")
	}
}

func TestUpgradeRetention(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setting int
		want    int
	}{{"default", 0, 5}, {"configured", 2, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			backupDir := filepath.Join(dir, "snapshots")
			mustUpgrade(t, os.Mkdir(backupDir, 0o700))
			unmanaged := filepath.Join(backupDir, "personal.db")
			mustUpgrade(t, os.WriteFile(unmanaged, nil, 0o600))
			versions := []string{"v5", "v1", "v7", "v2", "v6", "v3", "v4", "v8"}
			for _, version := range versions {
				mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: version, BackupDir: "snapshots", BackupRetention: tc.setting}).Close())
			}
			files := upgradeBackups(t, backupDir)
			if len(files) != tc.want {
				t.Fatalf("retained %d snapshots, want %d", len(files), tc.want)
			}
			for _, version := range versions[7-tc.want : 7] {
				found := false
				for _, file := range files {
					found = found || strings.HasPrefix(filepath.Base(file), "pre-"+version+"-")
				}
				if !found {
					t.Fatalf("missing recent snapshot for %s: %v", version, files)
				}
			}
			_, err := os.Stat(unmanaged)
			mustUpgrade(t, err)
		})
	}
}

func TestUpgradeRetentionSurvivesClockRollback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld}).Close())
	backupDir := filepath.Join(dir, "backups")
	mustUpgrade(t, os.Mkdir(backupDir, 0o700))
	future := filepath.Join(backupDir, "pre-v0-"+time.Now().AddDate(1, 0, 0).UTC().Format(backupTimeFormat)+".db")
	mustUpgrade(t, os.WriteFile(future, nil, 0o600))
	mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeNew, BackupRetention: 1}).Close())
	_ = onlyUpgradeBackup(t, dir, upgradeOld)
}

func TestUpgradeFailedRestartsKeepOriginalBackup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld, migrations: []sqliteMigration{}})
	_, key, errKey := old.CreateKey("member", "old key")
	mustUpgrade(t, errKey)
	mustUpgrade(t, old.Close())
	backupDir := filepath.Join(dir, "backups")
	mustUpgrade(t, os.Mkdir(backupDir, 0o700))
	for i := range DefaultBackupRetention {
		stamp := time.Now().AddDate(-1, 0, -i).UTC().Format(backupTimeFormat)
		mustUpgrade(t, os.WriteFile(filepath.Join(backupDir, "pre-historical-"+stamp+".db"), nil, 0o600))
	}
	options := UpgradeOptions{ProgramVersion: upgradeNew, migrations: []sqliteMigration{{2, upgradeNew, func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM api_keys`)
		return err
	}}}}
	var original string
	for i := range 6 {
		s, err := openSQLiteDB(dir, "", options)
		mustUpgrade(t, err)
		assertUpgradeVersion(t, s.DB(), 2)
		// Simulate a startup failure after migration, before MarkProgramStarted.
		mustUpgrade(t, s.Close())
		files := upgradeBackups(t, backupDir)
		if len(files) != DefaultBackupRetention+1 {
			t.Fatalf("failed startup %d: got %d snapshots; want existing history plus one pre-upgrade snapshot", i+1, len(files))
		}
		for _, file := range files {
			if strings.HasPrefix(filepath.Base(file), "pre-"+upgradeOld+"-") {
				if original != "" && original != file {
					t.Fatal("startup retry replaced the original pre-upgrade snapshot")
				}
				original = file
			}
		}
	}
	if original == "" {
		t.Fatal("missing original pre-upgrade snapshot")
	}
	db := openUpgradeSnapshot(t, original)
	assertUpgradeVersion(t, db, 1)
	var hash string
	mustUpgrade(t, db.QueryRow(`SELECT key_hash FROM api_keys WHERE id = ?`, key.ID).Scan(&hash))
	if hash != key.Hash {
		t.Fatal("pre-upgrade snapshot lost the old key")
	}
	mustUpgrade(t, startUpgradeService(t, dir, options).Close())
	if files := upgradeBackups(t, backupDir); len(files) != DefaultBackupRetention {
		t.Fatalf("successful startup retained %d snapshots, want %d", len(files), DefaultBackupRetention)
	}
	_, err := os.Stat(original)
	mustUpgrade(t, err)
}

func TestUpgradeBackupDirectoryModes(t *testing.T) {
	for _, name := range []string{"setgid parent", "umask 0277", "symlink"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld}).Close())
			backupDir := filepath.Join(dir, "backups")
			switch name {
			case "setgid parent":
				mustUpgrade(t, os.Chmod(dir, fs.ModeSetgid|0o700))
			case "umask 0277":
				before := syscall.Umask(0o277)
				defer syscall.Umask(before)
			case "symlink":
				target := t.TempDir()
				mustUpgrade(t, os.Chmod(target, 0o700))
				mustUpgrade(t, os.Symlink(target, backupDir))
				s, err := openSQLiteDB(dir, "", UpgradeOptions{ProgramVersion: upgradeNew})
				if s != nil {
					mustUpgrade(t, s.Close())
				}
				if err == nil || !strings.Contains(err.Error(), "backup directory") {
					t.Fatalf("expected symlink refusal, got %v", err)
				}
				return
			}
			mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeNew}).Close())
			for path, want := range map[string]fs.FileMode{onlyUpgradeBackup(t, dir, upgradeOld): 0o600, backupDir: 0o700} {
				info, err := os.Stat(path)
				mustUpgrade(t, err)
				if info.Mode().Perm() != want {
					t.Errorf("%s: permissions %o, want %o", filepath.Base(path), info.Mode().Perm(), want)
				}
			}
		})
	}
}

func TestUpgradeRepairsRemountedBackupModes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld, migrations: []sqliteMigration{}}).Close())
	backupDir := filepath.Join(dir, "backups")
	mustUpgrade(t, os.Mkdir(backupDir, 0o700))
	mustUpgrade(t, os.Chmod(backupDir, fs.ModeSetgid|0o770))
	options := UpgradeOptions{ProgramVersion: upgradeNew, migrations: []sqliteMigration{{2, upgradeNew, func(*sql.Tx) error { return nil }}}}
	s, err := openSQLiteDB(dir, "", options)
	mustUpgrade(t, err)
	assertUpgradeVersion(t, s.DB(), 2)
	mustUpgrade(t, s.Close())
	backup := onlyUpgradeBackup(t, dir, upgradeOld)
	mustUpgrade(t, os.Chmod(backupDir, fs.ModeSetgid|0o770))
	mustUpgrade(t, os.Chmod(backup, 0o660))
	mustUpgrade(t, startUpgradeService(t, dir, options).Close())
	if got := onlyUpgradeBackup(t, dir, upgradeOld); got != backup {
		t.Fatal("remount caused a replacement snapshot")
	}
	for path, want := range map[string]fs.FileMode{backup: 0o600, backupDir: fs.ModeDir | 0o700} {
		info, err := os.Lstat(path)
		mustUpgrade(t, err)
		if info.Mode() != want {
			t.Errorf("%s: mode %v, want %v", filepath.Base(path), info.Mode(), want)
		}
	}
}

func TestUpgradeSQLiteFullError(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "tollarch.db"))
	mustUpgrade(t, err)
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE limited(body); PRAGMA max_page_count=2; INSERT INTO limited VALUES (zeroblob(16384))`)
	if err == nil || !strings.Contains(upgradeError("write SQLite backup", err).Error(), "no space left on the data volume") {
		t.Fatalf("expected a clear SQLite full diagnostic, got %v", err)
	}
}

func TestUpgradePermissions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld}).Close())
	mustUpgrade(t, startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeNew}).Close())
	backup := onlyUpgradeBackup(t, dir, upgradeOld)
	for path, want := range map[string]fs.FileMode{backup: 0o600, filepath.Dir(backup): 0o700} {
		info, err := os.Stat(path)
		mustUpgrade(t, err)
		if info.Mode().Perm() != want {
			t.Errorf("%s: mode %o, want %o", filepath.Base(path), info.Mode().Perm(), want)
		}
	}
}

func TestUpgradeDocumentedRestore(t *testing.T) {
	t.Parallel()
	const marker = "synthetic-upstream-credential-for-restore-test"
	const origin = "https://provider.example"
	const channelID = "old-connection"
	ctx := context.Background()
	dir := t.TempDir()
	old, key, _ := seedUpgradeStore(t, dir)
	ring, err := seal.NewKeyringFromRawKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	mustUpgrade(t, err)
	sealed, err := ring.SealOriginSecret("channel", channelID, origin, []byte(marker))
	mustUpgrade(t, err)
	mustUpgrade(t, old.SQLiteStore().UpsertChannel(ctx, ChannelRecord{
		ID: channelID, Name: channelID, BaseURL: origin, SealedSecret: &sealed.Envelope,
	}))
	mustUpgrade(t, old.Close())
	current := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeNew})
	_, err = current.SQLiteStore().DB().Exec(`DELETE FROM api_keys; DELETE FROM ledger_events; DELETE FROM channels`)
	mustUpgrade(t, err)
	// 停机后复制快照到临时数据库，删除旁路文件，再换回旧版本启动。
	mustUpgrade(t, current.Close())
	backup := onlyUpgradeBackup(t, dir, upgradeOld)
	info, err := os.Stat(backup)
	mustUpgrade(t, err)
	data, err := os.ReadFile(backup)
	mustUpgrade(t, err)
	if bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte(key)) {
		t.Fatal("backup contains a plaintext credential")
	}
	db := filepath.Join(dir, "tollarch.db")
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		mustUpgrade(t, os.WriteFile(db+suffix, bytes.Repeat([]byte("stale sidecar"), 512), 0o600))
	}
	preserved := t.TempDir()
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		current, err := os.ReadFile(db + suffix)
		mustUpgrade(t, err)
		mustUpgrade(t, os.WriteFile(filepath.Join(preserved, "tollarch.db"+suffix), current, 0o600))
	}
	mustUpgrade(t, os.WriteFile(db+".restore", data, info.Mode().Perm()))
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		mustUpgrade(t, os.Remove(db+suffix))
	}
	mustUpgrade(t, os.Rename(db+".restore", db))
	restored := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld})
	principal, err := restored.Authenticate(key)
	mustUpgrade(t, err)
	if principal.User != "member" {
		t.Fatalf("unexpected restored principal: %s", principal.User)
	}
	rows, err := restored.SQLiteStore().QueryUsageHistory(ctx, UsageFilter{RequestID: "old-request"})
	mustUpgrade(t, err)
	if len(rows) != 1 || rows[0].Status != "ok" {
		t.Fatal("restoration lost the settled ledger row")
	}
	channels, err := restored.SQLiteStore().ListChannels(ctx)
	mustUpgrade(t, err)
	if len(channels) != 1 || channels[0].SealedSecret == nil {
		t.Fatal("restoration lost the sealed credential")
	}
	plain, err := ring.OpenOriginSecret("channel", channels[0].ID, channels[0].BaseURL, *channels[0].SealedSecret)
	if err != nil || !bytes.Equal(plain, []byte(marker)) {
		t.Fatal("restored credential could not be opened with the original key")
	}
	if len(upgradeBackups(t, filepath.Join(dir, "backups"))) != 1 {
		t.Fatal("restarting the restored version created another snapshot")
	}
}

func seedUpgradeStore(t *testing.T, dir string) (*Service, string, StoredKey) {
	t.Helper()
	ctx := context.Background()
	s := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld})
	plain, key, err := s.CreateKey("member", "old key")
	mustUpgrade(t, err)
	id, err := s.SQLiteStore().InsertAttemptIntent(ctx, AttemptIntent{RequestID: "old-request", UserID: key.User, KeyID: key.ID})
	mustUpgrade(t, err)
	mustUpgrade(t, s.SQLiteStore().SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "ok"}))
	return s, plain, key
}

func startUpgradeService(t *testing.T, dir string, options UpgradeOptions) *Service {
	t.Helper()
	s := New(&config.Config{Users: map[string]config.User{"member": {Name: "Member"}}})
	mustUpgrade(t, s.UseStore(filepath.Join(dir, "tollarch.db"), options))
	t.Cleanup(func() { mustUpgrade(t, s.Close()) })
	mustUpgrade(t, s.SQLiteStore().MarkProgramStarted(options.ProgramVersion))
	return s
}

func mustUpgrade(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func upgradeBackups(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	mustUpgrade(t, err)
	var paths []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "pre-") {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths
}

func onlyUpgradeBackup(t *testing.T, dir, version string) string {
	t.Helper()
	paths := upgradeBackups(t, filepath.Join(dir, "backups"))
	if len(paths) != 1 {
		t.Fatalf("expected one snapshot, found %v", paths)
	}
	name := filepath.Base(paths[0])
	stamp, ok := strings.CutPrefix(name, fmt.Sprintf("pre-%s-", version))
	if !ok || !strings.HasSuffix(stamp, ".db") {
		t.Fatalf("unexpected snapshot name: %s", name)
	}
	_, err := time.Parse(backupTimeFormat, strings.TrimSuffix(stamp, ".db"))
	mustUpgrade(t, err)
	return paths[0]
}

func openUpgradeSnapshot(t *testing.T, path string) *sql.DB {
	t.Helper()
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	mustUpgrade(t, err)
	t.Cleanup(func() { mustUpgrade(t, db.Close()) })
	return db
}

func assertUpgradeVersion(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var version int
	mustUpgrade(t, db.QueryRow(`PRAGMA user_version`).Scan(&version))
	if version != want {
		t.Fatalf("user_version=%d, want %d", version, want)
	}
}

func upgradeChecksum(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	mustUpgrade(t, err)
	return sha256.Sum256(data)
}
