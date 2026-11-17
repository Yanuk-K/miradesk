package relations

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Repo persists measured metrics only, in <data>/relations.json. Price series
// never reach it.
type Repo struct {
	path    string
	mu      sync.Mutex
	records map[string]Relation
}

type diskFile struct {
	UpdatedAt int64               `json:"updated_at"`
	Relations map[string]Relation `json:"relations"`
}

// OpenRepo loads (or creates in memory) the relations file under dir.
func OpenRepo(dir string) (*Repo, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "data"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("relations: create data dir: %w", err)
	}
	r := &Repo{path: filepath.Join(dir, "relations.json"), records: map[string]Relation{}}
	b, err := os.ReadFile(r.path)
	switch {
	case err == nil:
		var f diskFile
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, fmt.Errorf("relations: read %s: %w", r.path, err)
		}
		for k, v := range f.Relations {
			r.records[k] = v
		}
	case errors.Is(err, os.ErrNotExist):
		// First run: the file appears on the first Put.
	default:
		return nil, fmt.Errorf("relations: read %s: %w", r.path, err)
	}
	return r, nil
}

// Key is stable across runs: signal market/token → instrument + bucket.
func Key(rel Relation) string {
	return strings.Join([]string{
		rel.SignalMarketID, rel.SignalTokenID, rel.InstrumentVenue, rel.InstrumentSymbol, rel.Bucket,
	}, "|")
}

// Put updates one record in place and rewrites the file atomically.
func (r *Repo) Put(rel Relation) error {
	if r == nil {
		return fmt.Errorf("relations: nil repo")
	}
	key := Key(rel)
	if key == "" {
		return fmt.Errorf("relations: empty relation key")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[key] = rel
	return r.writeLocked()
}

// Get returns one record by its key.
func (r *Repo) Get(key string) (Relation, bool) {
	if r == nil {
		return Relation{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.records[key]
	return v, ok
}

// List returns every record, newest measurement first.
func (r *Repo) List() []Relation {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Relation, 0, len(r.records))
	for _, v := range r.records {
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].MeasuredAt != out[j].MeasuredAt {
			return out[i].MeasuredAt > out[j].MeasuredAt
		}
		return Key(out[i]) < Key(out[j])
	})
	return out
}

// Path is where this repo writes, for the CLI's reply.
func (r *Repo) Path() string {
	if r == nil {
		return ""
	}
	return r.path
}

func (r *Repo) writeLocked() error {
	f := diskFile{UpdatedAt: nowMillis(), Relations: r.records}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("relations: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, r.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("relations: replace %s: %w", r.path, err)
	}
	return nil
}
