package affinity

import (
	"container/list"
	"sync"
	"time"
)

const (
	// DefaultTTL is the default idle expiration window for sticky session entries.
	DefaultTTL = 60 * time.Minute
	// DefaultCapacity is the default maximum number of entries kept in memory.
	DefaultCapacity = 10000
)

// Config configures an in-memory affinity Store.
type Config struct {
	// TTL is the idle lifetime of a recorded session entry. Defaults to DefaultTTL.
	TTL time.Duration
	// Capacity is the maximum number of entries held in memory. Defaults to DefaultCapacity.
	Capacity int
	// Now provides the current time. Defaults to time.Now.
	Now func() time.Time
	// DisabledModels lists public model names for which session affinity is disabled.
	DisabledModels []string
}

// Entry represents a privacy-safe sticky session binding stored in memory.
// It stores only the irreversible session fingerprint, never raw session keys
// or caller credentials.
type Entry struct {
	Fingerprint    string    `json:"fingerprint"`
	PublicModel    string    `json:"public_model"`
	DeploymentID   string    `json:"deployment_id"`
	ConfigRevision uint64    `json:"config_revision"`
	LastUsed       time.Time `json:"last_used"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// RecordOutcome describes the final outcome of an upstream attempt for affinity recording.
type RecordOutcome struct {
	Fingerprint      string
	PublicModel      string
	DeploymentID     string
	ConfigRevision   uint64
	Success          bool
	AcceptedStream   bool
	ZeroUsageFailure bool
}

type storeKey struct {
	fingerprint string
	publicModel string
}

type lruItem struct {
	key   storeKey
	entry Entry
}

type swrrKey struct {
	publicModel string
	priority    int
}

// Store maintains bounded, TTL-expiring, in-memory session-to-deployment
// bindings keyed by irreversible session fingerprint and public model.
// State is strictly in-memory and cleared on process restart.
type Store struct {
	mu             sync.Mutex
	ttl            time.Duration
	capacity       int
	now            func() time.Time
	lru            *list.List
	items          map[storeKey]*list.Element
	disabledModels map[string]bool
	swrr           map[swrrKey]map[string]int
}

// NewStore creates a bounded LRU+TTL in-memory affinity store.
func NewStore(cfg Config) *Store {
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	capLimit := cfg.Capacity
	if capLimit <= 0 {
		capLimit = DefaultCapacity
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	disabled := make(map[string]bool, len(cfg.DisabledModels))
	for _, m := range cfg.DisabledModels {
		if m != "" {
			disabled[m] = true
		}
	}
	return &Store{
		ttl:            ttl,
		capacity:       capLimit,
		now:            nowFn,
		lru:            list.New(),
		items:          make(map[storeKey]*list.Element),
		disabledModels: disabled,
		swrr:           make(map[swrrKey]map[string]int),
	}
}

// SetModelEnabled enables or disables session affinity for a public model.
func (s *Store) SetModelEnabled(publicModel string, enabled bool) {
	if publicModel == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if enabled {
		delete(s.disabledModels, publicModel)
		return
	}
	s.disabledModels[publicModel] = true
}

// IsModelEnabled reports whether session affinity is enabled for publicModel.
func (s *Store) IsModelEnabled(publicModel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.disabledModels[publicModel]
}

// Record stores the deployment that actually answered the request.
// Zero-usage failures are never recorded and preserve any previous binding.
// Accepted streams (e.g., partial output before disconnect) and successful
// completions (including failover backups) are recorded.
func (s *Store) Record(outcome RecordOutcome) bool {
	if outcome.Fingerprint == "" || outcome.PublicModel == "" || outcome.DeploymentID == "" {
		return false
	}
	if outcome.ZeroUsageFailure {
		return false
	}
	if !outcome.Success && !outcome.AcceptedStream {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.disabledModels[outcome.PublicModel] {
		return false
	}

	now := s.now()
	k := storeKey{fingerprint: outcome.Fingerprint, publicModel: outcome.PublicModel}
	entry := Entry{
		Fingerprint:    outcome.Fingerprint,
		PublicModel:    outcome.PublicModel,
		DeploymentID:   outcome.DeploymentID,
		ConfigRevision: outcome.ConfigRevision,
		LastUsed:       now,
		ExpiresAt:      now.Add(s.ttl),
	}

	if elem, ok := s.items[k]; ok {
		elem.Value.(*lruItem).entry = entry
		s.lru.MoveToFront(elem)
		return true
	}

	elem := s.lru.PushFront(&lruItem{key: k, entry: entry})
	s.items[k] = elem
	for s.lru.Len() > s.capacity {
		oldest := s.lru.Back()
		if oldest == nil {
			break
		}
		s.removeElementLocked(oldest)
	}
	return true
}

// Peek returns the raw stored entry for (fingerprint, publicModel) without
// mutating LRU order or pruning expired entries. Callers use it to inspect
// binding metadata before Rank evaluates expiry and release reasons.
func (s *Store) Peek(fingerprint, publicModel string) (Entry, bool) {
	if fingerprint == "" || publicModel == "" {
		return Entry{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.items[storeKey{fingerprint: fingerprint, publicModel: publicModel}]
	if !ok {
		return Entry{}, false
	}
	return elem.Value.(*lruItem).entry, true
}

// Len returns the current number of entries held in the store.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lru.Len()
}

// Snapshot returns copies of all non-expired entries ordered from most-recently
// used to least-recently used. Exported entries contain only fingerprints.
func (s *Store) Snapshot() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	out := make([]Entry, 0, s.lru.Len())
	for e := s.lru.Front(); e != nil; {
		next := e.Next()
		item := e.Value.(*lruItem)
		if !now.Before(item.entry.ExpiresAt) {
			s.removeElementLocked(e)
			e = next
			continue
		}
		out = append(out, item.entry)
		e = next
	}
	return out
}

func (s *Store) removeElementLocked(e *list.Element) {
	item := e.Value.(*lruItem)
	delete(s.items, item.key)
	s.lru.Remove(e)
}
