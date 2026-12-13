package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type absSeriesMeta struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	LibraryID string `json:"libraryId"`
}

type absItem struct {
	ID    string `json:"id"`
	Media struct {
		Metadata struct {
			Title        string `json:"title"`
			AuthorName   string `json:"authorName"`
			NarratorName string `json:"narratorName"`
			Series       *struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				Sequence string `json:"sequence"`
			} `json:"series"`
		} `json:"metadata"`
		EbookFormat   string `json:"ebookFormat"`
		NumAudioFiles int    `json:"numAudioFiles"`
		NumTracks     int    `json:"numTracks"`
	} `json:"media"`
}

// hasAudio reports whether the item actually contains an audiobook. An item that
// only carries an ebook still shows up in the series, but the audio is missing.
func (a absItem) hasAudio() bool {
	return a.Media.NumAudioFiles > 0 || a.Media.NumTracks > 0
}

type absItemsPage struct {
	Results []absItem `json:"results"`
	Total   int       `json:"total"`
	Page    int       `json:"page"`
	Limit   int       `json:"limit"`
}

// absGet performs an authenticated GET against the ABS API.
func (s *Server) absGet(token, path string, out any) error {
	u := s.cfg.Upstream.String() + path
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("abs %s returned %d", path, resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

func (s *Server) seriesMeta(token, seriesID string) (*absSeriesMeta, error) {
	var meta absSeriesMeta
	if err := s.absGet(token, "/api/series/"+url.PathEscape(seriesID), &meta); err != nil {
		return nil, err
	}
	if meta.ID == "" {
		return nil, fmt.Errorf("series %s not found", seriesID)
	}
	return &meta, nil
}

// seriesItems returns every library item in a series (paginated).
func (s *Server) seriesItems(token, libraryID, seriesID string) ([]absItem, error) {
	filter := "series." + base64.RawStdEncoding.EncodeToString([]byte(seriesID))
	var all []absItem
	for page := 0; page < 20; page++ {
		q := url.Values{}
		q.Set("limit", "100")
		q.Set("page", strconv.Itoa(page))
		q.Set("minified", "1")
		q.Set("filter", filter)
		var out absItemsPage
		if err := s.absGet(token, "/api/libraries/"+url.PathEscape(libraryID)+"/items?"+q.Encode(), &out); err != nil {
			return nil, err
		}
		all = append(all, out.Results...)
		if len(out.Results) == 0 || len(all) >= out.Total {
			break
		}
	}
	return all, nil
}

// librarySeriesIDs lists the series in a library (used by the prefetcher).
func (s *Server) librarySeries(token, libraryID string) ([]absSeriesMeta, error) {
	q := url.Values{}
	q.Set("limit", "500")
	q.Set("page", "0")
	var out struct {
		Results []absSeriesMeta `json:"results"`
		Total   int             `json:"total"`
	}
	if err := s.absGet(token, "/api/libraries/"+url.PathEscape(libraryID)+"/series?"+q.Encode(), &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

// libraries lists book libraries (used by the nightly job).
func (s *Server) libraries(token string) ([]struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
}, error) {
	var out struct {
		Libraries []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			MediaType string `json:"mediaType"`
		} `json:"libraries"`
	}
	if err := s.absGet(token, "/api/libraries", &out); err != nil {
		return nil, err
	}
	return out.Libraries, nil
}

// seriesItemsRaw returns the series' owned items as generic JSON objects, so the
// merge can hand them back untouched.
func (s *Server) seriesItemsRaw(token, libraryID, seriesID string) ([]map[string]any, error) {
	filter := "series." + base64.RawStdEncoding.EncodeToString([]byte(seriesID))
	var all []map[string]any
	for page := 0; page < 20; page++ {
		q := url.Values{}
		q.Set("limit", "100")
		q.Set("page", strconv.Itoa(page))
		q.Set("minified", "1")
		q.Set("filter", filter)
		var out struct {
			Results []map[string]any `json:"results"`
			Total   int              `json:"total"`
		}
		if err := s.absGet(token, "/api/libraries/"+url.PathEscape(libraryID)+"/items?"+q.Encode(), &out); err != nil {
			return nil, err
		}
		all = append(all, out.Results...)
		if len(out.Results) == 0 || len(all) >= out.Total {
			break
		}
	}
	return all, nil
}

func ownedFromItems(items []absItem, seriesID string) ownedInfo {
	info := ownedInfo{
		sequences: map[float64]bool{},
		ebookOnly: map[float64]bool{},
		narrators: map[string]bool{},
	}
	authorVotes := map[string]int{}
	for _, it := range items {
		md := it.Media.Metadata
		if md.AuthorName != "" {
			authorVotes[md.AuthorName]++
		}
		if md.NarratorName != "" {
			for _, n := range splitAuthors(md.NarratorName) {
				if n != "" {
					info.narrators[n] = true
				}
			}
		}
		if md.Title != "" {
			info.titles = append(info.titles, md.Title)
		}
		if md.Series != nil && md.Series.Sequence != "" {
			if f, ok := sequenceFloat(md.Series.Sequence); ok {
				if it.hasAudio() {
					info.sequences[f] = true
				} else {
					// Only the ebook is here: the volume still needs an audiobook.
					info.ebookOnly[f] = true
				}
				info.books = append(info.books, OwnedBook{Sequence: md.Series.Sequence, Title: md.Title, EbookOnly: !it.hasAudio()})
			}
		}
	}
	info.count = len(items)
	best := 0
	for name, n := range authorVotes {
		if n > best {
			best = n
			info.author = name
		}
	}
	return info
}

// ---------- listening progress ----------

// progressMap returns libraryItemId -> fraction listened for the watched user,
// cached for ten minutes. Without NOTIFY_USER the token's own user is used.
func (s *Server) progressMap(token string) map[string]float64 {
	key := s.cfg.NotifyUser
	s.progressMu.Lock()
	e := s.progressCache
	s.progressMu.Unlock()
	if e.m != nil && time.Since(e.at) < 10*time.Minute && e.key == key {
		return e.m
	}

	var out = map[string]float64{}
	type progressEntry struct {
		LibraryItemID string  `json:"libraryItemId"`
		Progress      float64 `json:"progress"`
		IsFinished    bool    `json:"isFinished"`
	}

	if s.cfg.NotifyUser == "" {
		var me struct {
			MediaProgress []progressEntry `json:"mediaProgress"`
		}
		if err := s.absGet(token, "/api/me", &me); err == nil {
			for _, p := range me.MediaProgress {
				v := p.Progress
				if p.IsFinished && v < 1 {
					v = 1
				}
				if p.LibraryItemID != "" {
					out[p.LibraryItemID] = v
				}
			}
		}
	} else {
		var users struct {
			Users []struct {
				ID            string          `json:"id"`
				Username      string          `json:"username"`
				MediaProgress []progressEntry `json:"mediaProgress"`
			} `json:"users"`
		}
		if err := s.absGet(token, "/api/users", &users); err == nil {
			for _, u := range users.Users {
				if u.ID != s.cfg.NotifyUser && !strings.EqualFold(u.Username, s.cfg.NotifyUser) {
					continue
				}
				for _, p := range u.MediaProgress {
					v := p.Progress
					if p.IsFinished && v < 1 {
						v = 1
					}
					if p.LibraryItemID != "" {
						out[p.LibraryItemID] = v
					}
				}
				break
			}
		}
	}

	s.progressMu.Lock()
	s.progressCache = progressCacheEntry{at: time.Now(), key: key, m: out}
	s.progressMu.Unlock()
	return out
}

// updateInvestment stores whether the watched user has started any volume of this
// series far enough to care about new releases.
func (s *Server) updateInvestment(token, seriesID string, items []absItem) {
	prog := s.progressMap(token)
	best := 0.0
	for _, it := range items {
		if v, ok := prog[it.ID]; ok && v > best {
			best = v
		}
	}
	s.store.DB().SetInvestment(seriesID, best >= s.cfg.NotifyMinProg, best)
}
