package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// handleGapPath serves the pieces of Audiobookshelf's API a synthetic gap item
// needs: its cover image, its item JSON, and the item page itself (which we send
// on to Audible, because there is no such book in the library).
// It returns false when the path is not ours to answer.
func (s *Server) handleGapPath(w http.ResponseWriter, r *http.Request, id string) bool {
	asin := strings.TrimPrefix(id, gapIDPrefix)
	if !asinRe.MatchString(asin) {
		return false
	}
	path := r.URL.Path

	switch {
	case strings.HasSuffix(path, "/cover"):
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return false
		}
		s.handleCover(w, r, asin)
		return true

	case strings.Contains(path, "/api/items/") && strings.HasPrefix(strings.ToLower(r.Header.Get("Accept")), "application/json"),
		strings.Contains(path, "/api/items/") && r.URL.Query().Get("json") == "1":
		s.writeGapItem(w, r, id, asin)
		return true

	case !strings.Contains(path, "/api/"):
		// A browser navigation to /item/absx-<asin>: hand it to the store page.
		target := "https://" + strings.TrimPrefix(s.audibleWWW(), "api.") + "/pd/" + url.PathEscape(asin) + "?ipRedirectOverride=true"
		http.Redirect(w, r, target, http.StatusFound)
		return true
	}
	return false
}

func (s *Server) writeGapItem(w http.ResponseWriter, r *http.Request, id, asin string) {
	var payload *Payload
	for _, seriesID := range s.gapIndex() {
		p := s.store.Get(seriesID)
		if p == nil {
			continue
		}
		for _, list := range [][]Book{p.Missing, p.Upcoming} {
			for _, b := range list {
				if b.ASIN == asin {
					payload = p
					break
				}
			}
			if payload != nil {
				break
			}
		}
		if payload != nil {
			break
		}
	}
	if payload == nil {
		http.NotFound(w, r)
		return
	}
	var book *Book
	for i := range payload.Missing {
		if payload.Missing[i].ASIN == asin {
			book = &payload.Missing[i]
		}
	}
	if book == nil {
		for i := range payload.Upcoming {
			if payload.Upcoming[i].ASIN == asin {
				book = &payload.Upcoming[i]
			}
		}
	}
	if book == nil {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, syntheticItem(payload.LibraryID, payload.SeriesID, payload, book))
}

// gapIndex lists the series we know about (used to resolve a gap id back to its
// series). Cheap enough for the rare direct item request.
func (s *Server) gapIndex() []string {
	ids, err := s.store.DB().KnownSeries()
	if err != nil {
		return nil
	}
	return ids
}

func (s *Server) audibleWWW() string {
	if s.cfg.AudibleHost == "" {
		return "www.audible.com"
	}
	return strings.Replace(s.cfg.AudibleHost, "api.", "www.", 1)
}

var _ = json.Marshal
