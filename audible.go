package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Audible talks to the (unofficial but stable) Audible catalogue API.
// Requests are serialised and spaced out to stay polite.
type Audible struct {
	host   string
	client *http.Client
	mu     sync.Mutex
	last   time.Time
}

func NewAudible(host string, timeout time.Duration) *Audible {
	return &Audible{
		host:   host,
		client: &http.Client{Timeout: timeout},
	}
}

const audibleResponseGroups = "contributors,series,media,product_attrs"

func (a *Audible) throttle() {
	const minGap = 700 * time.Millisecond
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.last.IsZero() {
		if d := time.Until(a.last.Add(minGap)); d > 0 {
			time.Sleep(d)
		}
	}
	a.last = time.Now()
}

func (a *Audible) search(params url.Values) ([]audibleProduct, error) {
	a.throttle()

	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	q.Set("num_results", "50")
	q.Set("response_groups", audibleResponseGroups)

	endpoint := "https://" + a.host + "/1.0/catalog/products?" + q.Encode()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "abs-series-ext/1.0 (+self-hosted)")
	req.Header.Set("Accept", "application/json")

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := a.client.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(attempt+1) * 900 * time.Millisecond)
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("audible status %d", resp.StatusCode)
			time.Sleep(time.Duration(attempt+1) * 1500 * time.Millisecond)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("audible status %d", resp.StatusCode)
		}
		var out audibleResponse
		if err := json.Unmarshal(body, &out); err != nil {
			lastErr = err
			continue
		}
		return out.Products, nil
	}
	return nil, lastErr
}

// Lookup runs a cascade of queries (title+author, title, keywords) and returns
// the deduplicated union of the products.
func (a *Audible) Lookup(seriesName, author string) ([]audibleProduct, error) {
	type attempt struct {
		label  string
		params url.Values
	}
	seriesName = strings.TrimSpace(seriesName)
	author = strings.TrimSpace(author)

	attempts := []attempt{
		{"title+author", url.Values{"title": {seriesName}, "author": {author}}},
		{"title", url.Values{"title": {seriesName}}},
		{"keywords", url.Values{"keywords": {seriesName + " " + author}}},
	}

	seen := map[string]bool{}
	var all []audibleProduct
	covered := false

	// title+author and title are always both asked: a single query can come back
	// with a partial product list (relevance hides the newest volume), and a gap
	// must never be dropped because of that. The keywords query only runs when
	// neither of the first two found the series at all.
	for _, at := range attempts {
		if at.label == "title+author" && author == "" {
			continue
		}
		if at.label == "keywords" && covered {
			break
		}
		products, err := a.search(at.params)
		if err != nil {
			log.Printf("audible lookup (%s) for %q failed: %v", at.label, seriesName, err)
			continue
		}
		for _, p := range products {
			if p.ASIN == "" || seen[p.ASIN] {
				continue
			}
			seen[p.ASIN] = true
			all = append(all, p)
		}
		if seriesCovered(products, seriesName) {
			covered = true
		}
	}
	return all, nil
}

// seriesCovered reports whether the result set contains at least one product
// whose Audible series title plausibly corresponds to the ABS series name.
func seriesCovered(products []audibleProduct, seriesName string) bool {
	want := normSeries(seriesName)
	for _, p := range products {
		for _, s := range p.Series {
			if seriesTitleMatches(want, normSeries(s.Title)) {
				return true
			}
		}
	}
	return false
}
