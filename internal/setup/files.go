package setup

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func distinct(a, b string) bool {
	r, err := filepath.Rel(a, b)
	return err == nil && (r == ".." || strings.HasPrefix(r, ".."+string(os.PathSeparator)))
}

// CheckDirs rejects overlapping roots, including symlink aliases.
func CheckDirs(data, keys string) error {
	a, err := resolved(data)
	if err != nil {
		return err
	}
	b, err := resolved(keys)
	if err != nil {
		return err
	}
	if !distinct(a, b) || !distinct(b, a) {
		return errors.New("data and keys directories must be separate")
	}
	return nil
}

func resolved(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	out, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("invalid directory symlink")
	}
	parent, err := resolved(filepath.Dir(path))
	return filepath.Join(parent, filepath.Base(path)), err
}

const TokenLifetime = time.Hour

func checkDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("keys directory must not be group- or world-writable")
	}
	return nil
}

func Read(dir, name string) (string, error) { return read(dir, name, time.Time{}) }

var errExpired = errors.New("setup token has expired, restart an uninitialized Tollarch to generate a new token")

// The database remains authoritative. This empty file lets the separate CLI
// distinguish a completed installation from a server still starting up.
// A read-only key volume must not prevent the server from starting.
func MarkComplete(dir string) {
	if checkDir(dir) != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "setup-complete"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_ = f.Close()
	}
}

func complete(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, "setup-complete"))
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && info.Size() == 0 && ownedBy(info, os.Geteuid())
}

// GenerateToken starts a fresh local setup, including when a key volume
// outlives its database.
func GenerateToken(dir string) (string, error) {
	token, err := Generate(dir, "setup-token", true)
	if err == nil && complete(dir) {
		_ = os.Remove(filepath.Join(dir, "setup-complete"))
	}
	return token, err
}

// ReadToken waits only for a missing file. Unsafe files, I/O errors and
// tokens that are already too old must not look like a starting server.
func ReadToken(dir string, now time.Time) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		value, err := read(dir, "setup-token", now)
		if !errors.Is(err, os.ErrNotExist) {
			return value, err
		}
		if complete(dir) {
			return "", errors.New("setup is complete, sign in with your existing account")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", errors.New("no setup token found: the server may still be starting, the token may have expired, or setup may be complete. Try again after startup. Restart only an uninitialized Tollarch with an expired token")
		}
		time.Sleep(min(remaining, 100*time.Millisecond))
		now = time.Now()
	}
}

func read(dir, name string, now time.Time) (string, error) {
	if err := checkDir(dir); err != nil {
		return "", err
	}
	fd, err := syscall.Open(filepath.Join(dir, name), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedBy(info, os.Geteuid()) {
		return "", errors.New("key file must be a regular file with mode 0600 owned by the current uid")
	}
	if !now.IsZero() && !now.Before(info.ModTime().Add(TokenLifetime)) {
		return "", errExpired
	}
	b, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(b))
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(raw) != 32 {
		return "", errors.New("invalid key file")
	}
	return value, nil
}

func ownedBy(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(uid)
}

func Generate(dir, name string, replace bool) (string, error) {
	if !replace {
		value, err := Read(dir, name)
		if !errors.Is(err, os.ErrNotExist) {
			return value, err
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := checkDir(dir); err != nil {
		return "", err
	}
	value := base64.StdEncoding.EncodeToString(randBytes())
	f, err := os.CreateTemp(dir, ".key-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(value + "\n")
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, name)
	if replace {
		err = os.Rename(f.Name(), dest)
	} else {
		err = os.Link(f.Name(), dest)
	}
	if !replace && errors.Is(err, os.ErrExist) {
		return Read(dir, name)
	}
	return value, err
}

func randBytes() []byte {
	b := make([]byte, 32)
	rand.Read(b)
	return b
}
