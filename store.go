package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Store keeps per-series results (SQLite, one source of truth) and downloaded
// covers on disk, with a small hot cache in front so page views never wait on IO.
type Store struct {
	dir string
	db  *DB

	mu       sync.RWMutex
	payloads map[string]*Payload
	imageURL map[string]string // ASIN -> remote cover URL cache
}

func NewStore(dataDir string) (*Store, error) {
	db, err := OpenDB(dataDir)
	if err != nil {
		return nil, err
	}
	s := &Store{
		dir:      dataDir,
		db:       db,
		payloads: map[string]*Payload{},
		imageURL: map[string]string{},
	}
	if err := os.MkdirAll(s.coversDir(), 0o755); err != nil {
		return nil, err
	}
	// One-time import of the pre-SQLite cache: only when the database is empty,
	// otherwise a restart would push stale JSON back over fresher rows.
	if series, _ := db.Stats(); series == 0 {
		if n := db.ImportJSONDir(filepath.Join(dataDir, "series")); n > 0 {
			logf("imported %d cached series from JSON into the database", n)
		}
	}
	series, volumes := db.Stats()
	logf("database %s ready (%d series, %d volumes)", db.path, series, volumes)
	return s, nil
}

// DB exposes the database for the worker and handlers.
func (s *Store) DB() *DB { return s.db }

func (s *Store) coversDir() string { return filepath.Join(s.dir, "covers") }

func (s *Store) Get(seriesID string) *Payload {
	s.mu.RLock()
	p := s.payloads[seriesID]
	s.mu.RUnlock()
	if p != nil {
		return p
	}

	loaded, err := s.db.GetPayload(seriesID)
	if err != nil || loaded == nil {
		return nil
	}
	s.indexAsins(loaded)
	s.mu.Lock()
	s.payloads[seriesID] = loaded
	s.mu.Unlock()
	return loaded
}

func (s *Store) Put(p *Payload) {
	if p == nil || p.SeriesID == "" {
		return
	}
	s.indexAsins(p)
	s.mu.Lock()
	s.payloads[p.SeriesID] = p
	s.mu.Unlock()
	if err := s.db.PutPayload(p); err != nil {
		logf("cannot store series %s: %v", p.SeriesID, err)
	}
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

// cacheVersion is bumped whenever the payload shape changes in a way that
// makes older cached results unusable (e.g. a new field the UI needs).
const cacheVersion = 3

// Fresh reports whether a stored payload is younger than ttl.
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
	if ok && u != "" {
		return u, true
	}
	if u, ok := s.db.ImageURL(asin); ok {
		s.mu.Lock()
		s.imageURL[asin] = u
		s.mu.Unlock()
		return u, true
	}
	return "", false
}

func (s *Store) coverPath(asin string) string {
	return filepath.Join(s.coversDir(), strings.ReplaceAll(asin, string(os.PathSeparator), "_")+".jpg")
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
