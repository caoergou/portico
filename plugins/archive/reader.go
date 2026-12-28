package archive

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Query filters archived records for a single mandatory principal scope.
type Query struct {
	Principal   string
	KeyID       string
	ExternalID  string
	Fingerprint string
	RequestID   string
	Since       time.Time
	Until       time.Time
	View        View
	Limit       int
}

// Reader queries both ARC0 versioned records and legacy unversioned records.
type Reader struct {
	Root string
}

// LegacyReader is an alias emphasizing compatibility with pre-ARC0 gateway archives.
type LegacyReader = Reader

// NewReader creates a Reader rooted at dir.
func NewReader(dir string) *Reader {
	return &Reader{Root: filepath.Clean(dir)}
}

// Query returns identity-trimmed, redacted records for q.Principal sorted by timestamp ascending.
// Empty q.Principal is rejected to prevent cross-tenant record disclosure.
func (r *Reader) Query(q Query) ([]Record, error) {
	if strings.TrimSpace(q.Principal) == "" {
		return nil, ErrPrincipalRequired
	}
	if err := ValidateSegment(q.Principal); err != nil {
		return nil, err
	}
	if q.KeyID != "" {
		if err := ValidateSegment(q.KeyID); err != nil {
			return nil, err
		}
	}
	if q.RequestID != "" {
		if err := ValidateSegment(q.RequestID); err != nil {
			return nil, err
		}
	}
	view := q.View
	if view == "" {
		view = ViewFull
	}
	if view != ViewInputs && view != ViewText && view != ViewFull {
		return nil, ErrInvalidView
	}

	absRoot, err := filepath.Abs(r.Root)
	if err != nil {
		return nil, err
	}
	rootPrefix := absRoot + string(filepath.Separator)

	var results []Record
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path != absRoot && !strings.HasPrefix(path, rootPrefix) {
			return ErrInvalidPath
		}
		if d.IsDir() {
			name := d.Name()
			if strings.HasPrefix(name, "p=") && name != "p="+q.Principal {
				return fs.SkipDir
			}
			if q.KeyID != "" && strings.HasPrefix(name, "k=") && name != "k="+q.KeyID {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rec, parseErr := decodeRecord(data)
		if parseErr != nil {
			return fmt.Errorf("archive: corrupt record %s: %w", filepath.Base(path), parseErr)
		}
		if !matchesQuery(rec, q) {
			return nil
		}
		projected, projErr := ProjectView(RedactRecord(rec), view)
		if projErr != nil {
			return projErr
		}
		results = append(results, projected)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(results, func(i, j int) bool {
		if !results[i].Timestamp.Equal(results[j].Timestamp) {
			return results[i].Timestamp.Before(results[j].Timestamp)
		}
		return results[i].RequestID < results[j].RequestID
	})

	if q.Limit > 0 && len(results) > q.Limit {
		results = results[:q.Limit]
	}
	return results, nil
}

// Get fetches a single record for principal and requestID with view projection.
func (r *Reader) Get(principal, requestID string, view View) (Record, error) {
	if strings.TrimSpace(principal) == "" {
		return Record{}, ErrPrincipalRequired
	}
	items, err := r.Query(Query{
		Principal: principal,
		RequestID: requestID,
		View:      view,
		Limit:     1,
	})
	if err != nil {
		return Record{}, err
	}
	if len(items) == 0 {
		return Record{}, ErrNotFound
	}
	return items[0], nil
}

func decodeRecord(data []byte) (Record, error) {
	var probe struct {
		SchemaVersion string `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return Record{}, err
	}
	if probe.SchemaVersion != "" {
		var rec Record
		if err := json.Unmarshal(data, &rec); err != nil {
			return Record{}, err
		}
		return rec, nil
	}
	var legacy LegacyRecord
	if err := json.Unmarshal(data, &legacy); err != nil {
		return Record{}, err
	}
	return legacy.ToRecord(), nil
}

func matchesQuery(rec Record, q Query) bool {
	if rec.Principal != q.Principal {
		return false
	}
	if q.KeyID != "" && rec.KeyID != q.KeyID {
		return false
	}
	if q.ExternalID != "" && rec.ExternalID != q.ExternalID {
		return false
	}
	if q.Fingerprint != "" && rec.KeyFingerprint != q.Fingerprint {
		return false
	}
	if q.RequestID != "" && rec.RequestID != q.RequestID {
		return false
	}
	if !q.Since.IsZero() && rec.Timestamp.Before(q.Since) {
		return false
	}
	if !q.Until.IsZero() && rec.Timestamp.After(q.Until) {
		return false
	}
	return true
}
