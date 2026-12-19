package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var errNoAuth = errors.New("missing or invalid Audiobookshelf token")

type tokenCache struct {
	mu sync.Mutex
	m  map[string]tokenEntry
}

type tokenEntry struct {
	userID string
	exp    time.Time
}

func newTokenCache() *tokenCache { return &tokenCache{m: map[string]tokenEntry{}} }

func (c *tokenCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || time.Now().After(e.exp) {
		delete(c.m, key)
		return "", false
	}
	return e.userID, true
}

func (c *tokenCache) set(key, userID string, ttl time.Duration) {
	c.mu.Lock()
	c.m[key] = tokenEntry{userID: userID, exp: time.Now().Add(ttl)}
	if len(c.m) > 500 {
		for k, v := range c.m {
			if time.Now().After(v.exp) {
				delete(c.m, k)
			}
		}
	}
	c.mu.Unlock()
}

// authUser validates an ABS bearer token against /api/me. Results are cached
// briefly so a page with several calls does not hammer ABS.
func (s *Server) authUser(r *http.Request) (string, error) {
	tok := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(h), "bearer ") {
		tok = strings.TrimSpace(h[7:])
	}
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	if tok == "" {
		return "", errNoAuth
	}

	sum := sha256.Sum256([]byte(tok))
	key := hex.EncodeToString(sum[:])
	if uid, ok := s.tokens.get(key); ok {
		return uid, nil
	}

	var me struct {
		ID       string `json:"id"`
		IsActive bool   `json:"isActive"`
	}
	if err := s.absGet(tok, "/api/me", &me); err != nil || me.ID == "" || !me.IsActive {
		return "", errNoAuth
	}
	s.tokens.set(key, me.ID, 3*time.Minute)
	return me.ID, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// extVersion is reported by /api/health and by the MCP server info.
const extVersion = "2.5"

func (s *Server) handleExt(w http.ResponseWriter, r *http.Request, tail string) {
	switch {
	case tail == "app.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(s.appJS)
		return

	case tail == "mcp" || tail == "mcp/":
		s.handleMCP(w, r)
		return

	case tail == "api/health":
		series, volumes := s.store.DB().Stats()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"inject":    s.cfg.Inject,
			"region":    s.cfg.AudibleHost,
			"version":   extVersion,
			"mcp":       s.cfg.MCPToken != "",
			"series":    series,
			"volumes":   volumes,
			"worker":    s.worker.snapshot(),
			"refreshIn": int(s.cfg.RefreshInterval.Hours()),
			"ttlHours":  int(s.cfg.CacheTTL.Hours()),
		})
		return
	}

	rest := strings.TrimPrefix(tail, "api/")
	if id, ok := strings.CutPrefix(rest, "series/"); ok {
		if seriesID, isRefresh := strings.CutSuffix(id, "/refresh"); isRefresh {
			s.handleSeries(w, r, seriesID, true)
			return
		}
		s.handleSeries(w, r, id, false)
		return
	}

	if asin, ok := strings.CutPrefix(tail, "img/"); ok {
		s.handleCover(w, r, strings.TrimSuffix(asin, ".jpg"))
		return
	}

	// /series-ext/go/<ASIN> — a hop the Audible app does not claim, so the phone
	// opens a browser instead of deep-linking into the store app for another region.
	if asin, ok := strings.CutPrefix(tail, "go/"); ok {
		asin = strings.ToUpper(strings.TrimSuffix(asin, "/"))
		if !asinRe.MatchString(asin) {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, audibleClick(asin), http.StatusFound)
		return
	}

	http.NotFound(w, r)
}

func (s *Server) handleSeries(w http.ResponseWriter, r *http.Request, seriesID string, force bool) {
	if seriesID == "" || strings.ContainsAny(seriesID, "/\\") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	_, err := s.authUser(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	token := bearerToken(r)
	cached := s.store.Get(seriesID)

	if !force && Fresh(cached, int64(s.cfg.CacheTTL.Seconds())) && cached.Status != "error" {
		writeJSON(w, http.StatusOK, cached)
		s.maybePrefetch(token, cached.LibraryID)
		return
	}

	unlock := s.lockSeries(seriesID)
	fresh, err := s.refreshSeries(token, seriesID)
	unlock()

	if err != nil {
		log.Printf("refresh series %s failed: %v", seriesID, err)
		if cached != nil && cached.Status == "ok" {
			w.Header().Set("X-Series-Ext-Stale", "1")
			writeJSON(w, http.StatusOK, cached)
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"status": "error", "error": "audible lookup failed"})
		return
	}

	writeJSON(w, http.StatusOK, fresh)
	if force {
		// A manual refresh is a good moment to deliver anything queued.
		go s.flushNotifications()
	}
	s.maybePrefetch(token, fresh.LibraryID)
}

func bearerToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return r.URL.Query().Get("token")
}

func (s *Server) refreshSeries(token, seriesID string) (*Payload, error) {
	meta, err := s.seriesMeta(token, seriesID)
	if err != nil {
		return nil, err
	}
	items, err := s.seriesItems(token, meta.LibraryID, seriesID)
	if err != nil {
		return nil, err
	}
	owned := ownedFromItems(items, seriesID)
	hadHistory := s.store.DB().HadCheck(seriesID)
	prev := s.store.DB().VolumeStates(seriesID)

	products, lookupErr := s.audible.Lookup(meta.Name, owned.author)
	if lookupErr != nil && len(products) == 0 {
		return nil, lookupErr
	}

	p := preserveGaps(s.store.Get(seriesID), buildPayload(seriesID, meta.Name, meta.LibraryID, owned, products, time.Now()))
	s.store.Put(p)
	s.updateInvestment(token, seriesID, items)
	s.enqueueDiffs(p, prev, hadHistory)
	return p, nil
}

// preserveGaps keeps the volumes a previous check already found when the fresh
// lookup comes back without them. Audible occasionally answers with a partial
// product list (or nothing usable at all) and a gap must not vanish because of
// that. A volume whose sequence is owned now is still dropped.
func preserveGaps(prev, next *Payload) *Payload {
	if next == nil {
		return prev
	}
	if prev == nil || len(prev.Missing)+len(prev.Upcoming) == 0 {
		return next
	}
	if next.Status != "ok" {
		kept := *prev
		kept.FetchedAt = next.FetchedAt
		return &kept
	}

	have := map[string]bool{}
	for _, b := range next.Missing {
		have[b.ASIN] = true
	}
	for _, b := range next.Upcoming {
		have[b.ASIN] = true
	}
	ownedSeq := map[float64]bool{}
	for _, ob := range next.Owned {
		if f, ok := sequenceFloat(ob.Sequence); ok {
			ownedSeq[f] = true
		}
	}

	today := todayISO()
	added := 0
	keep := func(b Book) {
		if b.ASIN == "" || have[b.ASIN] {
			return
		}
		if f, ok := sequenceFloat(b.Sequence); ok && ownedSeq[f] {
			return
		}
		have[b.ASIN] = true
		if b.ReleaseDate != "" && b.ReleaseDate > today {
			next.Upcoming = append(next.Upcoming, b)
		} else {
			next.Missing = append(next.Missing, b)
		}
		added++
	}
	for _, b := range prev.Missing {
		keep(b)
	}
	for _, b := range prev.Upcoming {
		keep(b)
	}
	if added > 0 {
		bySeq := func(list []Book) {
			sort.SliceStable(list, func(i, j int) bool {
				a, _ := sequenceFloat(list[i].Sequence)
				b, _ := sequenceFloat(list[j].Sequence)
				return a < b
			})
		}
		bySeq(next.Missing)
		bySeq(next.Upcoming)
		next.AudibleCount = len(next.Missing) + len(next.Upcoming) + next.OwnedCount
	}
	return next
}

// ---------- covers ----------

var asinRe = regexp.MustCompile(`^[A-Z0-9]{10}$`)

func (s *Server) handleCover(w http.ResponseWriter, r *http.Request, asin string) {
	if !asinRe.MatchString(asin) {
		http.NotFound(w, r)
		return
	}
	if data, ok := s.store.ReadCover(asin); ok {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=2592000")
		_, _ = w.Write(data)
		return
	}

	remote, ok := s.store.ImageURL(asin)
	if !ok {
		http.NotFound(w, r)
		return
	}
	req, err := http.NewRequest(http.MethodGet, remote, nil)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	req.Header.Set("User-Agent", "abs-series-ext/1.0 (+self-hosted)")
	resp, err := s.client.Do(req)
	if err != nil {
		http.Error(w, "cover unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "cover unavailable", http.StatusBadGateway)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 6<<20))
	if err != nil || len(data) == 0 {
		http.Error(w, "cover unavailable", http.StatusBadGateway)
		return
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "image/") {
		http.Error(w, "not an image", http.StatusBadGateway)
		return
	}
	s.store.WriteCover(asin, data)
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=2592000")
	_, _ = w.Write(data)
}

// ---------- prefetch ----------

func (s *Server) maybePrefetch(token, libraryID string) {
	if !s.cfg.Prefetch || token == "" || libraryID == "" {
		return
	}
	s.prefetchMu.Lock()
	last := s.lastPrefetch[libraryID]
	if time.Since(last) < time.Duration(s.cfg.PrefetchHours)*time.Hour {
		s.prefetchMu.Unlock()
		return
	}
	s.lastPrefetch[libraryID] = time.Now()
	s.prefetchMu.Unlock()

	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("prefetch panic: %v", rec)
			}
		}()
		series, err := s.librarySeries(token, libraryID)
		if err != nil {
			log.Printf("prefetch: cannot list series in %s: %v", libraryID, err)
			return
		}
		done := 0
		for _, sr := range series {
			if done >= s.cfg.MaxPrefetch {
				break
			}
			if p := s.store.Get(sr.ID); Fresh(p, int64(s.cfg.CacheTTL.Seconds())) {
				continue
			}
			unlock := s.lockSeries(sr.ID)
			_, err := s.refreshSeries(token, sr.ID)
			unlock()
			if err != nil {
				log.Printf("prefetch %q failed: %v", sr.Name, err)
			}
			done++
			time.Sleep(300 * time.Millisecond)
		}
		log.Printf("prefetch finished for library %s (%d series)", libraryID, done)
	}()
}

func nowUnix() int64 { return time.Now().Unix() }

func logf(format string, args ...any) { log.Printf(format, args...) }
