package main

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------- public payload ----------

type Book struct {
	Sequence    string   `json:"sequence"`
	Title       string   `json:"title"`
	Subtitle    string   `json:"subtitle,omitempty"`
	ReleaseDate string   `json:"releaseDate,omitempty"`
	ASIN        string   `json:"asin"`
	RuntimeMin  int      `json:"runtimeMin,omitempty"`
	Narrators   []string `json:"narrators,omitempty"`
	Cover       string   `json:"cover,omitempty"` // relative to the extension base: img/<asin>.jpg
	ImageURL    string   `json:"imageUrl,omitempty"`
	// EbookOnly marks a missing audiobook for a volume where only the ebook is owned.
	EbookOnly bool `json:"ebookOnly,omitempty"`
}

// OwnedBook lets the injected UI map a rendered card back to its volume number
// without trusting the card's badge label (it can disappear while hovering).
type OwnedBook struct {
	Sequence  string `json:"sequence"`
	Title     string `json:"title"`
	EbookOnly bool   `json:"ebookOnly,omitempty"`
}

type Payload struct {
	Version       int         `json:"v"`
	SeriesID      string      `json:"seriesId"`
	SeriesName    string      `json:"seriesName"`
	Author        string      `json:"author"`
	LibraryID     string      `json:"libraryId"`
	FetchedAt     int64       `json:"fetchedAt"`
	Status        string      `json:"status"` // ok | unmatched | error
	AudibleSeries string      `json:"audibleSeries,omitempty"`
	OwnedCount    int         `json:"ownedCount"`
	AudibleCount  int         `json:"audibleCount"`
	Owned         []OwnedBook `json:"owned"`
	Missing       []Book      `json:"missing"`
	Upcoming      []Book      `json:"upcoming"`
	Error         string      `json:"error,omitempty"`
}

// ---------- Audible types ----------

type audibleName struct {
	Name string `json:"name"`
}

type audibleSeries struct {
	ASIN     string `json:"asin"`
	Title    string `json:"title"`
	Sequence string `json:"sequence"`
}

type audibleProduct struct {
	ASIN             string            `json:"asin"`
	Title            string            `json:"title"`
	Subtitle         string            `json:"subtitle"`
	Language         string            `json:"language"`
	FormatType       string            `json:"format_type"`
	ReleaseDate      string            `json:"release_date"`
	RuntimeLengthMin int               `json:"runtime_length_min"`
	Authors          []audibleName     `json:"authors"`
	Narrators        []audibleName     `json:"narrators"`
	ProductImages    map[string]string `json:"product_images"`
	Series           []audibleSeries   `json:"series"`
}

type audibleResponse struct {
	TotalResults int              `json:"total_results"`
	Products     []audibleProduct `json:"products"`
}

// ---------- normalisation ----------

var nonAlnum = regexp.MustCompile(`[^a-z0-9 ]+`)
var parens = regexp.MustCompile(`\([^)]*\)`)
var brackets = regexp.MustCompile(`\[[^\]]*\]`)
var omnibusRe = regexp.MustCompile(`(?i)\b(omnibus|box ?set|boxed set|complete series|complete collection|the complete|books? \d+\s*[-–]\s*\d+|collection)\b`)
var nonEnglishRe = regexp.MustCompile(`(?i)(german edition|deutsche ausgabe|spanish edition|edición en español|french edition|édition française|italian edition|japanese edition|portuguese edition|russian edition|dutch edition)`)

func normSeries(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, "&", " and "))
	s = nonAlnum.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimPrefix(s, "the ")
	for _, suf := range []string{" series", " saga", " chronicles", " cycle", " trilogy"} {
		s = strings.TrimSuffix(s, suf)
	}
	return strings.TrimSpace(s)
}

func normTitle(s string) string {
	s = strings.ToLower(s)
	s = parens.ReplaceAllString(s, " ")
	s = brackets.ReplaceAllString(s, " ")
	s = nonAlnum.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

func normAuthor(s string) string {
	s = strings.ToLower(s)
	s = nonAlnum.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

// seriesTitleMatches accepts an exact normalised match, or a containment where
// the shorter name is at least 60% of the longer one (so "Divine Dungeon" ~
// "The Divine Dungeon" matches, but "Tower" does not swallow "The Dark Tower").
func seriesTitleMatches(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	var short, long string
	if len(a) < len(b) {
		short, long = a, b
	} else {
		short, long = b, a
	}
	if !strings.Contains(long, short) {
		return false
	}
	return float64(len(short)) >= 0.6*float64(len(long))
}

func splitAuthors(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '/' || r == ';' || r == '&'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if n := normAuthor(f); n != "" && n != "and" {
			out = append(out, n)
		}
	}
	return out
}

func authorMatches(productAuthors []string, absAuthor string) bool {
	want := splitAuthors(absAuthor)
	if len(want) == 0 {
		return false
	}
	for _, pn := range productAuthors {
		p := normAuthor(pn)
		if p == "" {
			continue
		}
		for _, w := range want {
			if p == w || strings.HasSuffix(p, " "+w) || strings.HasSuffix(w, " "+p) {
				return true
			}
		}
	}
	return false
}

// ---------- owned books (from ABS) ----------

type ownedInfo struct {
	sequences map[float64]bool
	ebookOnly map[float64]bool
	titles    []string
	narrators map[string]bool
	author    string
	count     int
	books     []OwnedBook
}

func sequenceFloat(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "-–,") {
		return 0, false
	}
	clean := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || r == '.' {
			return r
		}
		return -1
	}, s)
	if clean == "" || strings.Count(clean, ".") > 1 {
		return 0, false
	}
	f, err := strconv.ParseFloat(clean, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// ---------- matching ----------

type editionChoice struct {
	product   audibleProduct
	seq       string
	seqF      float64
	title     string
	date      time.Time
	dateOK    bool
	narrators []string
	score     int
}

func (m *matcher) chooseEdition(existing *editionChoice, cand editionChoice) *editionChoice {
	if existing == nil {
		return &cand
	}
	if cand.score != existing.score {
		if cand.score > existing.score {
			return &cand
		}
		return existing
	}
	// Prefer unabridged, then the earliest release (the original edition).
	eu := strings.EqualFold(existing.product.FormatType, "unabridged")
	cu := strings.EqualFold(cand.product.FormatType, "unabridged")
	if eu != cu {
		if cu {
			return &cand
		}
		return existing
	}
	if cand.dateOK && existing.dateOK && cand.date.Before(existing.date) {
		return &cand
	}
	return existing
}

type matcher struct {
	owned ownedInfo
}

func (m *matcher) overlap(narrators []string) int {
	n := 0
	for _, x := range narrators {
		if m.owned.narrators[normAuthor(x)] {
			n++
		}
	}
	return n
}

// buildPayload matches one ABS series against the Audible products returned for it.
func buildPayload(seriesID, seriesName, libraryID string, owned ownedInfo, products []audibleProduct, today time.Time) *Payload {
	p := &Payload{
		Version:    cacheVersion,
		SeriesID:   seriesID,
		SeriesName: seriesName,
		LibraryID:  libraryID,
		Author:     owned.author,
		OwnedCount: owned.count,
		Owned:      owned.books,
		Missing:    []Book{},
		Upcoming:   []Book{},
	}

	m := &matcher{owned: owned}

	// Group products by the series title Audible reports.
	groups := map[string][]audibleProduct{}
	for _, prod := range products {
		seen := map[string]bool{}
		for _, s := range prod.Series {
			if s.Title == "" || seen[s.Title] {
				continue
			}
			seen[s.Title] = true
			groups[s.Title] = append(groups[s.Title], prod)
		}
	}

	absNorm := normSeries(seriesName)
	type candidate struct {
		title      string
		exact      bool
		authorHits int
		count      int
	}
	var candidates []candidate
	for title, prods := range groups {
		if !seriesTitleMatches(absNorm, normSeries(title)) {
			continue
		}
		en, hits := 0, 0
		for _, prod := range prods {
			if !isEnglish(prod) {
				continue
			}
			en++
			var names []string
			for _, a := range prod.Authors {
				names = append(names, a.Name)
			}
			if authorMatches(names, owned.author) {
				hits++
			}
		}
		candidates = append(candidates, candidate{
			title:      title,
			exact:      normSeries(title) == absNorm,
			authorHits: hits,
			count:      en,
		})
	}

	if len(candidates) == 0 {
		p.Status = "unmatched"
		p.FetchedAt = time.Now().Unix()
		return p
	}

	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if (a.authorHits > 0) != (b.authorHits > 0) {
			return a.authorHits > 0
		}
		if a.exact != b.exact {
			return a.exact
		}
		if a.authorHits != b.authorHits {
			return a.authorHits > b.authorHits
		}
		return a.count > b.count
	})

	// A confident match needs the author, unless there is exactly one exact
	// title match (covers series Audible files under a differently spelled author).
	chosen := candidates[0]
	if chosen.authorHits == 0 {
		ambiguous := 0
		for _, c := range candidates {
			if c.exact {
				ambiguous++
			}
		}
		if !chosen.exact || ambiguous > 1 {
			p.Status = "unmatched"
			p.FetchedAt = time.Now().Unix()
			return p
		}
	}

	p.Status = "ok"
	p.AudibleSeries = chosen.title
	p.FetchedAt = time.Now().Unix()

	bySeq := map[float64]*editionChoice{}
	for _, prod := range groups[chosen.title] {
		if !isEnglish(prod) || isNoise(prod) {
			continue
		}
		var seq string
		for _, s := range prod.Series {
			if s.Title == chosen.title {
				seq = s.Sequence
				break
			}
		}
		seqF, ok := sequenceFloat(seq)
		if !ok {
			continue
		}
		cand := editionChoice{
			product:   prod,
			seq:       strings.TrimSpace(seq),
			seqF:      seqF,
			title:     prod.Title,
			narrators: narratorNames(prod),
			score:     m.overlap(narratorNames(prod)),
		}
		if d, err := time.Parse("2006-01-02", prod.ReleaseDate); err == nil {
			cand.date, cand.dateOK = d, true
		}
		bySeq[seqF] = m.chooseEdition(bySeq[seqF], cand)
	}

	seqs := make([]float64, 0, len(bySeq))
	for f := range bySeq {
		seqs = append(seqs, f)
	}
	sort.Float64s(seqs)

	ownedTitles := map[string]bool{}
	for _, t := range owned.titles {
		ownedTitles[normTitle(t)] = true
	}

	p.AudibleCount = len(seqs)
	for _, f := range seqs {
		c := bySeq[f]
		if owned.sequences[f] {
			continue
		}
		ebookOnly := owned.ebookOnly[f]
		if !ebookOnly && titleIsOwned(ownedTitles, c.title) {
			continue
		}
		b := Book{
			Sequence:   c.seq,
			Title:      c.title,
			Subtitle:   c.product.Subtitle,
			ASIN:       c.product.ASIN,
			RuntimeMin: c.product.RuntimeLengthMin,
			Narrators:  c.narrators,
			ImageURL:   coverURL(c.product),
			EbookOnly:  ebookOnly,
		}
		if b.ASIN != "" {
			b.Cover = "img/" + b.ASIN + ".jpg"
		}
		if c.dateOK {
			b.ReleaseDate = c.date.Format("2006-01-02")
			if c.date.After(today) {
				p.Upcoming = append(p.Upcoming, b)
			} else {
				p.Missing = append(p.Missing, b)
			}
		} else {
			p.Missing = append(p.Missing, b)
		}
	}
	return p
}

func titleIsOwned(ownedTitles map[string]bool, title string) bool {
	t := normTitle(title)
	if t == "" {
		return false
	}
	// Exact only: a loose containment here would let "The Primal Hunter 12"
	// mark the Audible volume "The Primal Hunter" as owned.
	return ownedTitles[t]
}

func isEnglish(p audibleProduct) bool {
	lang := strings.ToLower(strings.TrimSpace(p.Language))
	if lang != "" && lang != "english" {
		return false
	}
	return !nonEnglishRe.MatchString(p.Title + " " + p.Subtitle)
}

func isNoise(p audibleProduct) bool {
	text := p.Title + " " + p.Subtitle
	if omnibusRe.MatchString(text) {
		return true
	}
	return false
}

func narratorNames(p audibleProduct) []string {
	out := make([]string, 0, len(p.Narrators))
	for _, n := range p.Narrators {
		if strings.TrimSpace(n.Name) != "" {
			out = append(out, n.Name)
		}
	}
	return out
}

func coverURL(p audibleProduct) string {
	if p.ProductImages == nil {
		return ""
	}
	for _, k := range []string{"500", "1000", "1024", "_SL500_"} {
		if v := p.ProductImages[k]; strings.HasPrefix(v, "https://") {
			return v
		}
	}
	for _, v := range p.ProductImages {
		if strings.HasPrefix(v, "https://") {
			return v
		}
	}
	return ""
}
