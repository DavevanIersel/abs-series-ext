package main

import (
	"encoding/base64"
	"encoding/json"
	"log"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// itemMerge turns a series-items page from Audiobookshelf into the same page with
// the missing/upcoming volumes inserted as synthetic library items. ABS then
// renders, sorts, pages and styles them itself - the extension never touches the
// grid. When there is nothing to insert the response is passed through untouched.

// seriesIDFromFilter decodes "series.<base64 series id>" into the id.
func seriesIDFromFilter(filter string) (string, bool) {
	const prefix = "series."
	if !strings.HasPrefix(filter, prefix) {
		return "", false
	}
	raw := strings.TrimPrefix(filter, prefix)
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.StdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(strings.TrimRight(raw, "=")); err == nil && len(b) > 0 {
			id := string(b)
			if looksLikeID(id) {
				return id, true
			}
		}
	}
	return "", false
}

func looksLikeID(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// mergeSeriesItems rewrites a series page. It returns nil when the response
// should be left exactly as ABS sent it.
//
// The owned list is fetched from ABS ourselves (one extra internal call, briefly
// cached) instead of trusting the page ABS returned: ABS paginates the *owned*
// list, so a page can contain owned volumes that do not line up with the merged
// offsets once gap volumes are inserted.
func (s *Server) mergeSeriesItems(libraryID, seriesID, token string, query url.Values, body []byte) []byte {
	p := s.store.Get(seriesID)
	if !s.payloadUsable(p) {
		p = s.refreshForMerge(token, seriesID)
	}
	if p == nil || (len(p.Missing) == 0 && len(p.Upcoming) == 0) {
		return nil
	}

	var page map[string]any
	if err := json.Unmarshal(body, &page); err != nil {
		return nil
	}

	limit := atoiDefault(query.Get("limit"), 0)
	pageNo := atoiDefault(query.Get("page"), 0)
	if limit <= 0 {
		limit = atoiDefault(anyString(page["limit"]), 0)
	}
	if limit <= 0 {
		return nil
	}
	offset := pageNo * limit

	items, err := s.ownedItems(token, libraryID, seriesID)
	if err != nil {
		return nil
	}

	// The merged list: every volume we know about, ordered by sequence.
	type slot struct {
		seq   float64
		owned map[string]any
		gap   *Book
	}
	var slots []slot
	seen := map[float64]bool{}
	for _, it := range items {
		seq, ok := itemSequence(it)
		if !ok {
			continue
		}
		if seen[seq] && itemHasAudio(it) {
			continue
		}
		// An ebook-only item shares its sequence with the missing audiobook, so
		// it must not block the gap card (it is inserted right after it).
		if itemHasAudio(it) {
			seen[seq] = true
		}
		slots = append(slots, slot{seq: seq, owned: it})
	}
	addGaps := func(list []Book) {
		for i := range list {
			b := &list[i]
			f, ok := sequenceFloat(b.Sequence)
			if !ok || seen[f] {
				continue
			}
			seen[f] = true
			slots = append(slots, slot{seq: f, gap: b})
		}
	}
	addGaps(p.Missing)
	addGaps(p.Upcoming)
	if len(slots) == 0 || len(slots) <= len(items) {
		return nil
	}
	sort.SliceStable(slots, func(i, j int) bool { return slots[i].seq < slots[j].seq })

	total := len(slots)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}

	out := make([]map[string]any, 0, end-start)
	for i := start; i < end; i++ {
		sl := slots[i]
		if sl.owned != nil {
			out = append(out, sl.owned)
			continue
		}
		out = append(out, syntheticItem(libraryID, seriesID, p, sl.gap))
	}

	page["results"] = out
	page["total"] = total
	page["page"] = pageNo
	page["limit"] = limit
	page["offset"] = offset
	merged, err := json.Marshal(page)
	if err != nil {
		return nil
	}
	return merged
}

// payloadUsable reports whether a stored payload can be merged as it is: a
// successful match that is younger than the cache TTL. Anything else (missing,
// unmatched, stale) is refreshed before the page is answered so a series page
// never silently loses its gaps.
func (s *Server) payloadUsable(p *Payload) bool {
	return p != nil && p.Status == "ok" && Fresh(p, int64(s.cfg.CacheTTL.Seconds()))
}

// refreshForMerge re-checks a series while its items page is being served. On
// any failure it falls back to whatever is stored (stale gaps beat no gaps).
func (s *Server) refreshForMerge(token, seriesID string) *Payload {
	unlock := s.lockSeries(seriesID)
	defer unlock()
	if cur := s.store.Get(seriesID); s.payloadUsable(cur) {
		return cur
	}
	if _, err := s.refreshSeries(token, seriesID); err != nil {
		log.Printf("merge: refresh of series %s failed: %v", seriesID, err)
	}
	return s.store.Get(seriesID)
}

// ownedItems returns every library item in a series, cached for a few seconds so
// a page load with several requests does not refetch it.
func (s *Server) ownedItems(token, libraryID, seriesID string) ([]map[string]any, error) {
	key := libraryID + "|" + seriesID
	s.ownedMu.Lock()
	if e, ok := s.ownedCache[key]; ok && time.Since(e.at) < 60*time.Second {
		items := e.items
		s.ownedMu.Unlock()
		return items, nil
	}
	s.ownedMu.Unlock()

	raw, err := s.seriesItemsRaw(token, libraryID, seriesID)
	if err != nil {
		return nil, err
	}
	s.ownedMu.Lock()
	if s.ownedCache == nil {
		s.ownedCache = map[string]ownedSet{}
	}
	s.ownedCache[key] = ownedSet{at: time.Now(), items: raw}
	if len(s.ownedCache) > 200 {
		for k, v := range s.ownedCache {
			if time.Since(v.at) > 60*time.Second {
				delete(s.ownedCache, k)
			}
		}
	}
	s.ownedMu.Unlock()
	return raw, nil
}

type ownedSet struct {
	at    time.Time
	items []map[string]any
}

func itemSequence(it map[string]any) (float64, bool) {
	media, _ := it["media"].(map[string]any)
	meta, _ := media["metadata"].(map[string]any)
	series, _ := meta["series"].(map[string]any)
	if series == nil {
		return 0, false
	}
	seq, _ := series["sequence"].(string)
	return sequenceFloat(seq)
}

// itemHasAudio mirrors absItem.hasAudio for the raw JSON the merge rewrites.
func itemHasAudio(it map[string]any) bool {
	media, _ := it["media"].(map[string]any)
	if media == nil {
		return true // unknown: assume it blocks a gap, safest for the layout
	}
	if n, ok := media["numAudioFiles"].(float64); ok && n > 0 {
		return true
	}
	if n, ok := media["numTracks"].(float64); ok && n > 0 {
		return true
	}
	return false
}

func anyString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// syntheticItem builds a library-item-shaped object that ABS renders like any
// other book card. The id is prefixed so the UI, the cover route and the item
// page can all recognise it.
func syntheticItem(libraryID, seriesID string, p *Payload, b *Book) map[string]any {
	asin := b.ASIN
	id := gapIDPrefix + asin

	seriesName := p.SeriesName
	if p.AudibleSeries != "" {
		seriesName = p.AudibleSeries
	}
	seqLabel := b.Sequence
	subtitle := b.Subtitle
	var subtitleVal any
	if subtitle != "" {
		subtitleVal = subtitle
	}

	meta := map[string]any{
		"title":             b.Title,
		"titleIgnorePrefix": b.Title,
		"subtitle":          subtitleVal,
		"authorName":        p.Author,
		"authorNameLF":      p.Author,
		"seriesName":        seriesName + " #" + seqLabel,
		"genres":            []string{},
		"asin":              asin,
		"language":          "English",
		"explicit":          false,
		"abridged":          false,
		"publishedDate":     nil,
		"publishedYear":     nil,
		"publisher":         nil,
		"description":       "",
		"isbn":              nil,
		"series": map[string]any{
			"id":       seriesID,
			"name":     seriesName,
			"sequence": seqLabel,
		},
	}
	if b.ReleaseDate != "" {
		meta["publishedDate"] = b.ReleaseDate
		if len(b.ReleaseDate) >= 4 {
			meta["publishedYear"] = b.ReleaseDate[:4]
		}
	}
	if len(b.Narrators) > 0 {
		meta["narratorName"] = strings.Join(b.Narrators, ", ")
	}

	media := map[string]any{
		"id":       id,
		"metadata": meta,
		// Truthy so ABS asks for /api/items/<id>/cover, which this proxy answers
		// from the cached Audible image.
		"coverPath":     "/series-ext/audible/" + asin + ".jpg",
		"tags":          []string{},
		"numTracks":     0,
		"numAudioFiles": 0,
		"numChapters":   0,
		"duration":      float64(b.RuntimeMin) * 60,
		"size":          0,
		"ebookFormat":   nil,
	}

	now := nowUnix() * 1000
	return map[string]any{
		"id":               id,
		"ino":              "0",
		"oldLibraryItemId": nil,
		"libraryId":        libraryID,
		"folderId":         nil,
		"path":             "/series-ext/audible/" + asin,
		"relPath":          "audible/" + asin,
		"isFile":           false,
		"mtimeMs":          now,
		"ctimeMs":          now,
		"birthtimeMs":      0,
		"addedAt":          now,
		"updatedAt":        now,
		"isMissing":        false,
		"isInvalid":        false,
		"mediaType":        "book",
		"media":            media,
		"numFiles":         0,
		"size":             0,
		"absx": map[string]any{
			"gap":         true,
			"asin":        asin,
			"upcoming":    b.ReleaseDate != "" && b.ReleaseDate > todayISO(),
			"releaseDate": b.ReleaseDate,
			"cover":       b.Cover,
		},
	}
}

const gapIDPrefix = "absx-"

// audibleWWWHost is the storefront matching cfg.AudibleHost, used for links.
var audibleWWWHost = "www.audible.com"

func setAudibleStorefront(apiHost string) {
	if apiHost == "" {
		return
	}
	audibleWWWHost = strings.Replace(apiHost, "api.", "www.", 1)
}

func dbgNotify(format string, args ...any) {
	if debugEnabled {
		logf("[notify] "+format, args...)
	}
}

func notifyLog(format string, args ...any) { logf("[notify] "+format, args...) }

var debugEnabled = false

func todayISO() string {
	return time.Now().UTC().Format("2006-01-02")
}
