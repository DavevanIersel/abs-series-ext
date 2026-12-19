package main

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"
)

const scriptTag = `<script src="series-ext/app.js" defer></script>`

func (s *Server) newProxy() http.Handler {
	p := httputil.NewSingleHostReverseProxy(s.cfg.Upstream)
	p.FlushInterval = -1 // stream responses (audio, events) immediately
	p.Transport = &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: time.Second,
		ForceAttemptHTTP2:     false,
	}

	orig := p.Director
	p.Director = func(r *http.Request) {
		orig(r)
		r.Header.Set("X-Forwarded-Host", r.Host)
		// Ask for an uncompressed document so we can inject the script tag, and
		// for uncompressed API JSON so the series page can be merged.
		if strings.Contains(r.Header.Get("Accept"), "text/html") || strings.Contains(r.URL.Path, "/api/") {
			r.Header.Set("Accept-Encoding", "identity")
		}
	}

	p.ModifyResponse = s.modifyResponse

	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("proxy error %s %s: %v", r.Method, r.URL.Path, err)
		if r.Header.Get("Accept") != "" && strings.Contains(r.Header.Get("Accept"), "text/html") {
			http.Error(w, "Audiobookshelf is unreachable", http.StatusBadGateway)
			return
		}
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}
	return p
}

// tryMergeItems rewrites a series-items response when it has gaps to add.
func (s *Server) tryMergeItems(resp *http.Response) (bool, error) {
	if resp.Request == nil || resp.Request.Method != http.MethodGet {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Request.URL.Path, "/api/libraries/") {
		return false, nil
	}
	q := resp.Request.URL.Query()
	seriesID, ok := seriesIDFromFilter(q.Get("filter"))
	if !ok {
		return false, nil
	}
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		return false, nil
	}
	if resp.Header.Get("Content-Encoding") != "" {
		return false, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return false, nil
	}
	resp.Body.Close()

	// Restore the body for the pass-through case.
	restore := func(b []byte) {
		resp.Body = io.NopCloser(bytes.NewReader(b))
		resp.ContentLength = int64(len(b))
		resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
		resp.Header.Del("ETag")
		resp.Header.Del("Last-Modified")
	}

	libraryID := ""
	if parts := strings.Split(strings.Trim(resp.Request.URL.Path, "/"), "/"); len(parts) >= 3 {
		libraryID = parts[len(parts)-2]
	}

	merged := s.mergeSeriesItems(libraryID, seriesID, bearerToken(resp.Request), resp.Request.URL.Query(), body)
	if merged == nil {
		restore(body)
		return false, nil
	}
	restore(merged)
	// Never let a browser or intermediary hand out an old merged page.
	resp.Header.Set("Cache-Control", "no-store")
	resp.Header.Set("X-Series-Ext", "merged")
	return true, nil
}

func (s *Server) modifyResponse(resp *http.Response) error {
	if !s.cfg.Inject || resp.Request.Method == http.MethodHead {
		return nil
	}

	// Series pages ask ABS for their items; hand them a page with the gap
	// volumes merged in so ABS renders them natively.
	if merged, err := s.tryMergeItems(resp); merged {
		return err
	}

	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return nil
	}
	if resp.Header.Get("Content-Encoding") != "" {
		// Defensive: we asked for identity, but never break a page we cannot inspect.
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil
	}
	resp.Body.Close()

	if bytes.Contains(body, []byte("series-ext/app.js")) {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}

	var out []byte
	if i := bytes.LastIndex(bytes.ToLower(body), []byte("</body>")); i >= 0 {
		out = make([]byte, 0, len(body)+len(scriptTag))
		out = append(out, body[:i]...)
		out = append(out, scriptTag...)
		out = append(out, body[i:]...)
	} else {
		out = append(body, scriptTag...)
	}

	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	resp.Header.Del("ETag")
	resp.Header.Del("Last-Modified")
	resp.Header.Del("Content-MD5")
	// A stale-if-error / validator header would now be wrong.
	resp.Header.Del("Accept-Ranges")
	return nil
}
