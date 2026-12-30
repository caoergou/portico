// Package extension verifies and catalogs data-only extensions. Operators
// stage packages and reports separately. Only the host supplies destinations and credentials.
package extension

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	// LoadErrorInvalidKey indicates TOLLARCH_EXTENSION_PUBLIC_KEY is missing,
	// malformed, not base64 PKIX DER (e.g. base64 of a PEM file), or not Ed25519.
	LoadErrorInvalidKey = "invalid_public_key"
	// LoadErrorUnreadableDir indicates TOLLARCH_EXTENSION_DIR could not be opened or listed.
	LoadErrorUnreadableDir = "directory_unreadable"
)

type Catalog struct {
	Configured   bool    `json:"configured"`
	LoadError    string  `json:"load_error,omitempty"`
	Unreadable   int     `json:"unreadable"`
	BadSignature int     `json:"bad_signature"`
	Rejected     int     `json:"rejected"`
	Offers       []Offer `json:"offers"`
}

var (
	slug                   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	version                = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}$`)
	invalid                = errors.New("invalid extension or input")
	ErrInvalidPublicKey    = errors.New("extension public key is not usable")
	ErrDirectoryUnreadable = errors.New("extension directory is not readable")
	errBadSignature        = errors.New("extension signature does not match")
)

func ValidID(s string) bool { return slug.MatchString(s) }

func label(s string) bool {
	return s != "" && len(s) <= 96 && strings.TrimSpace(s) == s && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

func Decode(data []byte, to any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(to) != nil || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}

// Limit both the number of entries and the bytes per file; an administrator
// cannot use the report selector to reach any other file on the host.
func Read(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 32768 {
		return nil, invalid
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, invalid
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 32769))
	if err != nil || len(data) > 32768 {
		return nil, invalid
	}
	return data, nil
}

func verify(data []byte, key ed25519.PublicKey, origin string) ([]Offer, error) {
	var envelope struct {
		Payload   []byte `json:"payload"`
		Signature []byte `json:"signature"`
	}
	if !canonicalFields(data) || Decode(data, &envelope) != nil || len(key) != ed25519.PublicKeySize {
		return nil, invalid
	}
	if !ed25519.Verify(key, envelope.Payload, envelope.Signature) {
		return nil, errBadSignature
	}
	var spec Manifest
	if !canonicalFields(envelope.Payload) || Decode(envelope.Payload, &spec) != nil || !spec.valid() {
		return nil, invalid
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(envelope.Payload))
	var offers []Offer
	for _, entry := range spec.Entries {
		item := Offer{Entry: entry, ID: spec.ID + "." + entry.ID, EntryID: entry.ID, Package: spec.ID, Publisher: spec.Publisher, Version: spec.Version, Digest: digest, Origin: origin}
		if preset, ok := entry.HostPreset(); ok {
			item.Preset = &preset
		}
		offers = append(offers, item)
	}
	return offers, nil
}

func Load(path, publicKey string) (Catalog, error) {
	c := Catalog{Configured: path != "" || publicKey != "", Offers: []Offer{}}
	if !c.Configured {
		return c, nil
	}
	der, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil {
		c.LoadError = LoadErrorInvalidKey
		return c, ErrInvalidPublicKey
	}
	key, err := x509.ParsePKIXPublicKey(der)
	pub, ok := key.(ed25519.PublicKey)
	if err != nil || !ok {
		c.LoadError = LoadErrorInvalidKey
		return c, ErrInvalidPublicKey
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		c.LoadError = LoadErrorUnreadableDir
		return c, ErrDirectoryUnreadable
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		c.LoadError = LoadErrorUnreadableDir
		return c, ErrDirectoryUnreadable
	}
	defer dir.Close()
	names, err := dir.Readdirnames(513)
	if err != nil && err != io.EOF || len(names) > 512 {
		c.LoadError = LoadErrorUnreadableDir
		return c, ErrDirectoryUnreadable
	}
	slices.Sort(names)
	origin := fmt.Sprintf("%x", sha256.Sum256(der))
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".tollarch.json")
		if !ok {
			continue
		}
		data, err := Read(root, name)
		if err != nil {
			c.Unreadable++
			continue
		}
		offers, e := verify(data, pub, origin)
		if errors.Is(e, errBadSignature) {
			c.BadSignature++
			continue
		}
		if e != nil || len(offers) == 0 || id != offers[0].Package || len(c.Offers)+len(offers) > 512 {
			c.Rejected++
			continue
		}
		c.Offers = append(c.Offers, offers...)
	}
	return c, nil
}

func (c Catalog) Lookup(id, digest string) (Offer, bool) {
	for _, o := range c.Offers {
		if o.ID == id && o.Digest == digest {
			return o, true
		}
	}
	return Offer{}, false
}
