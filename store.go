package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Store keeps per-series results and downloaded covers on disk so restarts and
// Audible outages never empty the UI.
type Store struct {
	dir string

	mu       sync.RWMutex
	payloads map[string]*Payload
	imageURL map[string]string // ASIN -> remote cover URL
}

func NewStore(dataDir string) (*Store, error) {
	s := &Store{
		dir:      dataDir,
		payloads: map[string]*Payload{},
		imageURL: map[string]string{},
	}
	for _, d := range []string{s.seriesDir(), s.coversDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	if !s.loadIndex() {
		s.rebuildIndex()
	}
	return s, nil
}

func (s *Store) indexPath() string { return filepath.Join(s.dir, "asin-index.json") }

func (s *Store) loadIndex() bool {
	data, err := os.ReadFile(s.indexPath())
	if err != nil {
		return false
	}
	var m map[string]string
	if json.Unmarshal(data, &m) != nil {
		return false
	}
	s.mu.Lock()
	for k, v := range m {
		if k != "" && v != "" {
			s.imageURL[k] = v
		}
	}
	s.mu.Unlock()
	return len(m) > 0
}

// rebuildIndex re-reads cached payloads so upgrades keep their cover URLs.
func (s *Store) rebuildIndex() {
	files, _ := filepath.Glob(filepath.Join(s.seriesDir(), "*.json"))
	count := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var p Payload
		if json.Unmarshal(data, &p) != nil {
			continue
		}
		s.indexAsins(&p)
		count++
	}
	if count > 0 {
		s.persistIndex()
		logf("cover index rebuilt from %d cached series", count)
	}
}

func (s *Store) persistIndex() {
	s.mu.RLock()
	m := make(map[string]string, len(s.imageURL))
	for k, v := range s.imageURL {
		m[k] = v
	}
	s.mu.RUnlock()
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	tmp := s.indexPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.indexPath())
}

func (s *Store) seriesDir() string { return filepath.Join(s.dir, "series") }
func (s *Store) coversDir() string { return filepath.Join(s.dir, "covers") }

func (s *Store) path(seriesID string) string {
	return filepath.Join(s.seriesDir(), strings.ReplaceAll(seriesID, string(os.PathSeparator), "_")+".json")
}

func (s *Store) Get(seriesID string) *Payload {
	s.mu.RLock()
	p := s.payloads[seriesID]
	s.mu.RUnlock()
	if p != nil {
		return p
	}

	data, err := os.ReadFile(s.path(seriesID))
	if err != nil {
		return nil
	}
	var loaded Payload
	if err := json.Unmarshal(data, &loaded); err != nil {
		return nil
	}
	s.indexAsins(&loaded)
	s.mu.Lock()
	s.payloads[seriesID] = &loaded
	s.mu.Unlock()
	s.persistIndex()
	return &loaded
}

func (s *Store) Put(p *Payload) {
	if p == nil || p.SeriesID == "" {
		return
	}
	s.indexAsins(p)
	s.mu.Lock()
	s.payloads[p.SeriesID] = p
	s.mu.Unlock()
	s.persist(p)
	s.persistIndex()
}

func (s *Store) indexAsins(p *Payload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, list := range [][]Book{p.Missing, p.Upcoming} {
		for _, b := range list {
			if b.ASIN != "" && b.ImageURL != "" {
				s.imageURL[b.ASIN] = b.ImageURL
			}
		}
	}
}

func (s *Store) persist(p *Payload) {
	data, err := json.Marshal(p)
	if err != nil {
		return
	}
	tmp := s.path(p.SeriesID) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path(p.SeriesID))
}

// cacheVersion is bumped whenever the payload shape changes in a way that
// makes older cached files unusable (e.g. a new field the UI needs).
const cacheVersion = 3

// Fresh reports whether a cached payload is younger than ttl.
func Fresh(p *Payload, ttl int64) bool {
	if p == nil || p.FetchedAt == 0 || p.Version != cacheVersion {
		return false
	}
	return nowUnix()-p.FetchedAt < ttl
}

// ImageURL returns the remote cover URL for an ASIN we have seen.
func (s *Store) ImageURL(asin string) (string, bool) {
	s.mu.RLock()
	u, ok := s.imageURL[asin]
	s.mu.RUnlock()
	return u, ok
}

func (s *Store) coverPath(asin string) string {
	return filepath.Join(s.coversDir(), asin+".jpg")
}

func (s *Store) ReadCover(asin string) ([]byte, bool) {
	data, err := os.ReadFile(s.coverPath(asin))
	if err != nil {
		return nil, false
	}
	return data, true
}

func (s *Store) WriteCover(asin string, data []byte) {
	tmp := s.coverPath(asin) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.coverPath(asin))
}
