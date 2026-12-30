package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

// A session pin lets a member return to the deployment that served an earlier
// reply without learning which deployment or account that was. The token
// holds only an expiry and a MAC over (member, public model, deployment,
// expiry); verification recomputes the MAC for each deployment of the model.
const (
	sessionPinHeader  = "X-Tollarch-Session-Pin"
	sessionPinTTL     = 24 * time.Hour
	sessionPinPrefix  = "pp1."
	sessionPinMACSize = 16
	// sessionPinSkew tolerates a replica whose clock runs ahead of this one.
	sessionPinSkew = time.Minute
	// unusablePin stands in for two disagreeing pin headers. Header values
	// cannot contain NUL, so it never resolves and is refused like any
	// other unusable pin.
	unusablePin = "\x00"
)

var (
	// errSessionPinRequired refuses provider-bound history sent to a model
	// with several deployments and no pin.
	errSessionPinRequired = errors.New("provider-bound history needs the session pin of the reply that produced it")
	// errInvalidSessionPin is the one answer for every pin that cannot be
	// used: malformed, expired, issued to another member or model, unknown, a
	// raw deployment ID from a member, or excluded by the provider filter.
	// One answer keeps the header from probing which deployments exist.
	errInvalidSessionPin = errors.New("session pin cannot be used for this request")
)

// newSessionPinKey derives the pin key from the session secret with its own
// label, so the operator sets no new secret. Without a stable session secret
// pins last only for the lifetime of this process.
func deriveSessionPinKeyFromSecret(secret string) (key [sha256.Size]byte, ok bool) {
	if len(secret) < 32 {
		return key, false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("tollarch/session-pin/v1"))
	copy(key[:], mac.Sum(nil))
	return key, true
}

func newSessionPinKey(cfg *config.Config) (key [sha256.Size]byte) {
	if cfg != nil && cfg.OIDC != nil {
		if derived, ok := deriveSessionPinKeyFromSecret(cfg.OIDC.SessionSecret); ok {
			return derived
		}
	}
	_, _ = rand.Read(key[:])
	return key
}

func (g *Gateway) pinTime() time.Time {
	if g.pinNow != nil {
		return g.pinNow()
	}
	return time.Now()
}

func sessionPinMACWithKey(key [sha256.Size]byte, user, public, deploymentID string, expiry uint64) []byte {
	mac := hmac.New(sha256.New, key[:])
	for _, part := range []string{user, public, deploymentID} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(part)))
		mac.Write(n[:])
		mac.Write([]byte(part))
	}
	var e [8]byte
	binary.BigEndian.PutUint64(e[:], expiry)
	mac.Write(e[:])
	return mac.Sum(nil)[:sessionPinMACSize]
}

func (g *Gateway) sessionPinMAC(user, public, deploymentID string, expiry uint64) []byte {
	return sessionPinMACWithKey(g.pinKey, user, public, deploymentID, expiry)
}

// issueSessionPin returns a fresh pin valid for sessionPinTTL.
func (g *Gateway) issueSessionPin(p *access.Principal, public, deploymentID string) string {
	expiry := uint64(g.pinTime().Add(sessionPinTTL).Unix())
	raw := make([]byte, 8, 8+sessionPinMACSize)
	binary.BigEndian.PutUint64(raw, expiry)
	raw = append(raw, g.sessionPinMAC(p.User, public, deploymentID, expiry)...)
	return sessionPinPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

// resolvePin maps the request's pin to a deployment of the public model.
// Administrators may still name a deployment ID directly; members only
// through a pin issued to them for this model. deployments lists every
// deployment of the model, including ones that cannot serve right now.
func (g *Gateway) resolvePin(p *access.Principal, public, value string, deployments []string) (string, error) {
	if p.Admin && channelID.MatchString(value) {
		for _, id := range deployments {
			if id == value {
				return id, nil
			}
		}
		return "", errInvalidSessionPin
	}
	encoded, ok := strings.CutPrefix(value, sessionPinPrefix)
	if !ok {
		return "", errInvalidSessionPin
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) != 8+sessionPinMACSize {
		return "", errInvalidSessionPin
	}
	expiry := binary.BigEndian.Uint64(raw[:8])
	now := g.pinTime()
	if expiry <= uint64(now.Unix()) || expiry > uint64(now.Add(sessionPinTTL+sessionPinSkew).Unix()) {
		return "", errInvalidSessionPin
	}
	ring := g.pinKeys
	if len(ring) == 0 {
		ring = [][sha256.Size]byte{g.pinKey}
	}
	for _, key := range ring {
		for _, id := range deployments {
			if hmac.Equal(raw[8:], sessionPinMACWithKey(key, p.User, public, id, expiry)) {
				return id, nil
			}
		}
	}
	return "", errInvalidSessionPin
}

// requestPin reads the pin from X-Tollarch-Channel, or from X-Tollarch-Session-Pin
// so clients can echo the reply header under its own name. Two different
// values are refused.
func requestPin(h http.Header) string {
	channel, pin := h.Get("X-Tollarch-Channel"), h.Get(sessionPinHeader)
	if channel != "" && pin != "" && channel != pin {
		return unusablePin
	}
	if channel != "" {
		return channel
	}
	return pin
}
