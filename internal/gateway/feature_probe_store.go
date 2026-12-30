package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/model"
)

var probeFeatures = []string{"tool_call", "vision", "video", "structured_output", "streaming", "disconnect", "reasoning"}

var probeStatuses = []string{"passed", "failed", "unsupported"}

const revisionsPerProbe = 4

type featureProbeResult struct {
	ChannelID  string    `json:"channel_id"`
	Revision   uint64    `json:"revision"`
	Protocol   string    `json:"protocol"`
	Feature    string    `json:"feature"`
	Status     string    `json:"status"`
	Detail     string    `json:"detail"`
	RequestIDs []string  `json:"request_ids"`
	CheckedAt  time.Time `json:"checked_at"`
	Current    bool      `json:"current"`
}

// The channel file owns the evidence. Restoring a pre-probe snapshot or
// creating a fresh channel file therefore cannot attach an old sidecar.
type savedFeatureProbe struct {
	featureProbeResult
	ConfigHash string          `json:"config_hash"`
	later      json.RawMessage // a test of a later release as it was stored, see later_values.go
}

type featureProbeKey struct{ channel, protocol, feature string }

var (
	probeDetailCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,79}$`)
	probeRequestID  = regexp.MustCompile(`^[a-f0-9]{16}$`)
)

type featureProbeBinding struct {
	generation uint64
	configHash string
}

func deriveProbeKeyFromSecret(secret string) (key [sha256.Size]byte, ok bool) {
	if len(secret) < 32 {
		return key, false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("tollarch/feature-probe-runtime/v1"))
	copy(key[:], mac.Sum(nil))
	return key, true
}

func newProbeKey(cfg *config.Config) (key [sha256.Size]byte) {
	if cfg != nil && cfg.OIDC != nil {
		if derived, ok := deriveProbeKeyFromSecret(cfg.OIDC.SessionSecret); ok {
			return derived
		}
	}
	// An installation without a stable signing secret can only attest
	// secret-dependent runtime values for the lifetime of this process.
	_, _ = rand.Read(key[:])
	return key
}

// Include the shared connection identity (not encoded in Channel JSON) as
// well as the resolved endpoint, input policy and deployment revision. Only
// a keyed runtime tag leaves the transport layer, never secret values.
func (g *Gateway) probeConfigHash(c Channel) string {
	encoded, _ := json.Marshal(struct {
		Channel
		Connection string
		Runtime    string
	}{c, c.ConnectionID, model.ChannelRuntimeTag(c.Proxy, c.BaseURL, c.CredentialEnv, g.probeKey[:], c.proxyURL)})
	hash := sha256.Sum256(encoded)
	return hex.EncodeToString(hash[:])
}

func (p savedFeatureProbe) valid() bool {
	hash, err := hex.DecodeString(p.ConfigHash)
	if err != nil || len(hash) != sha256.Size || !channelID.MatchString(p.ChannelID) || p.Revision == 0 ||
		!supportsChannelProtocol(p.Protocol) || !slices.Contains(probeFeatures, p.Feature) ||
		!slices.Contains(probeStatuses, p.Status) ||
		!probeDetailCode.MatchString(p.Detail) || p.CheckedAt.IsZero() || len(p.RequestIDs) > 2 ||
		(p.Status == "passed" && len(p.RequestIDs) == 0) {
		return false
	}
	for _, id := range p.RequestIDs {
		if !probeRequestID.MatchString(id) {
			return false
		}
	}
	return true
}

func validateFeatureProbeHistory(history map[string][]savedFeatureProbe, deployments map[string]bool) error {
	for id, all := range history {
		records := slices.DeleteFunc(slices.Clone(all), func(p savedFeatureProbe) bool { return p.later != nil })
		if !deployments[id] || len(records) > len(probeFeatures)*len(channelProtocols)*revisionsPerProbe {
			return errors.New("unknown deployment or too many records")
		}
		seen := make(map[[3]string]bool, len(records))
		counts := make(map[[2]string]int)
		for _, p := range records {
			binding := [3]string{p.Protocol, p.Feature, p.ConfigHash}
			kind := [2]string{p.Protocol, p.Feature}
			counts[kind]++
			if p.ChannelID != id || !p.valid() || seen[binding] || counts[kind] > revisionsPerProbe {
				return errors.New("invalid or duplicate probe record")
			}
			seen[binding] = true
		}
	}
	return nil
}

func (g *Gateway) featureProbeResults(c Channel) []featureProbeResult {
	g.channels.mu.RLock()
	records := g.channels.probeHistory[c.ID] // immutable after publication
	g.channels.mu.RUnlock()
	out := make([]featureProbeResult, 0, len(records))
	if len(records) == 0 {
		return out
	}
	hash := g.probeConfigHash(c)
	for _, saved := range records {
		if saved.later != nil {
			continue
		}
		p := saved.featureProbeResult
		p.Current = p.Revision == c.Revision && saved.ConfigHash == hash
		p.RequestIDs = slices.Clone(p.RequestIDs)
		out = append(out, p)
	}
	return out
}

// Both a stale page and duplicate clicks must be detected before incurring
// inference costs. Other probes and normal routing never wait on the network.
func (g *Gateway) beginFeatureProbe(key featureProbeKey, revision uint64) (Channel, featureProbeBinding, error) {
	s := &g.channels
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.rows {
		if c.ID != key.channel {
			continue
		}
		if c.Revision != revision {
			return Channel{}, featureProbeBinding{}, fmt.Errorf("%w: deployment revision changed, reload before testing", channelConflict)
		}
		if !slices.Contains(modelClientProtocols(c.Protocol, true), key.protocol) {
			return Channel{}, featureProbeBinding{}, badRequestHint("This client protocol cannot use the selected deployment.")
		}
		if !c.configured() {
			return Channel{}, featureProbeBinding{}, badRequestHint("Configure the channel credential and proxy before testing.")
		}
		if s.probing[key] {
			return Channel{}, featureProbeBinding{}, fmt.Errorf("%w: this test is already running", channelConflict)
		}
		if s.probing == nil {
			s.probing = make(map[featureProbeKey]bool)
		}
		s.probing[key] = true
		return c, featureProbeBinding{s.loadGeneration, g.probeConfigHash(c)}, nil
	}
	return Channel{}, featureProbeBinding{}, channelNotFound
}

func (g *Gateway) endFeatureProbe(key featureProbeKey) {
	g.channels.mu.Lock()
	delete(g.channels.probing, key)
	g.channels.mu.Unlock()
}

func (g *Gateway) saveFeatureProbe(c Channel, binding featureProbeBinding, result featureProbeResult) (featureProbeResult, error) {
	s := &g.channels
	s.mu.Lock()
	defer s.mu.Unlock()
	if binding.generation != s.loadGeneration {
		return result, fmt.Errorf("%w: channel state was reloaded during the test", channelConflict)
	}
	saved := savedFeatureProbe{featureProbeResult: result, ConfigHash: binding.configHash}
	if result.ChannelID != c.ID || result.Revision != c.Revision || !saved.valid() {
		return result, errors.New("invalid feature probe evidence")
	}
	history := maps.Clone(s.probeHistory)
	if history == nil {
		history = make(map[string][]savedFeatureProbe)
	}
	// Retain the latest result per tested configuration and up to four
	// revisions for each protocol and feature, newest completion first.
	next := []savedFeatureProbe{saved}
	sameTest := 1
	for _, old := range history[c.ID] {
		if old.Protocol == result.Protocol && old.Feature == result.Feature {
			if old.ConfigHash == saved.ConfigHash || sameTest >= revisionsPerProbe {
				continue
			}
			sameTest++
		}
		next = append(next, old)
	}
	history[c.ID] = next
	if repo := g.configRepo(); repo != nil {
		if err := syncFeatureProbesRepo(context.Background(), repo, history); err != nil {
			return result, err
		}
	} else if g.requiresPersistentDatabase() {
		return result, errors.New("database store is closed")
	}
	s.probeHistory = history
	for _, now := range s.rows {
		if now.ID == c.ID {
			result.Current = now.Revision == c.Revision && g.probeConfigHash(now) == saved.ConfigHash
			break
		}
	}
	return result, nil
}
