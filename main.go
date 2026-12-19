// abs-series-ext is a drop-in sidecar for Audiobookshelf: it reverse-proxies the
// ABS web UI and injects a "Missing & Upcoming" block on series pages, fed by the
// Audible catalogue. It never touches the ABS image, its database or its files.
package main

import (
	"embed"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/app.js
var webFS embed.FS

type Config struct {
	Addr             string
	Upstream         *url.URL
	DataDir          string
	AudibleHost      string
	CacheTTL         time.Duration
	Inject           bool
	Prefetch         bool
	PrefetchHours    int
	APIToken         string
	Worker           bool
	RefreshInterval  time.Duration
	MaxRefreshPerRun int
	Notify           bool
	NtfyURL          string
	NtfyTopic        string
	NtfyToken        string
	NotifyUser       string
	NotifyMinProg    float64
	NotifyMaxPerDay  int
	QuietHours       string
	AbsPublicURL     string
	NotifyIconURL    string
	AudibleLinkMode  string
	MCPToken         string
	RefreshHour      int
	MaxPrefetch      int
	RequestTimeout   time.Duration
	LogRequests      bool
	ExcludedPatterns []string
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envBool(k string, def bool) bool {
	v, ok := os.LookupEnv(k)
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return b
}

func envInt(k string, def int) int {
	v, ok := os.LookupEnv(k)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func envFloat(k string, def float64) float64 {
	v, ok := os.LookupEnv(k)
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return def
	}
	return f
}

func loadConfig() Config {
	upstream := env("ABS_UPSTREAM", "http://audiobookshelf:80")
	u, err := url.Parse(upstream)
	if err != nil || u.Scheme == "" || u.Host == "" {
		log.Fatalf("invalid ABS_UPSTREAM %q", upstream)
	}

	host := env("AUDIBLE_API_HOST", "")
	if host == "" {
		switch strings.ToLower(env("AUDIBLE_REGION", "com")) {
		case "de":
			host = "api.audible.de"
		case "uk", "co.uk":
			host = "api.audible.co.uk"
		case "ca":
			host = "api.audible.ca"
		case "au":
			host = "api.audible.com.au"
		case "in":
			host = "api.audible.in"
		case "es":
			host = "api.audible.es"
		case "fr":
			host = "api.audible.fr"
		case "it":
			host = "api.audible.it"
		default:
			host = "api.audible.com"
		}
	}

	return Config{
		Addr:             env("LISTEN_ADDR", ":80"),
		Upstream:         u,
		DataDir:          env("DATA_DIR", "/data"),
		AudibleHost:      host,
		CacheTTL:         time.Duration(envInt("CACHE_TTL_HOURS", 24)) * time.Hour,
		Inject:           envBool("INJECT", true),
		Prefetch:         envBool("PREFETCH", true),
		PrefetchHours:    envInt("PREFETCH_MIN_INTERVAL_HOURS", 6),
		APIToken:         env("ABS_API_TOKEN", ""),
		Worker:           envBool("WORKER", true),
		RefreshInterval:  time.Duration(envInt("REFRESH_INTERVAL_HOURS", 12)) * time.Hour,
		MaxRefreshPerRun: envInt("MAX_REFRESH_PER_RUN", 40),
		Notify:           envBool("NOTIFY", true),
		NtfyURL:          env("NTFY_URL", ""),
		NtfyTopic:        env("NTFY_TOPIC", ""),
		NtfyToken:        env("NTFY_TOKEN", ""),
		NotifyUser:       env("NOTIFY_USER", ""),
		NotifyMinProg:    envFloat("NOTIFY_MIN_PROGRESS", 0.10),
		NotifyMaxPerDay:  envInt("NOTIFY_MAX_PER_DAY", 5),
		QuietHours:       env("NOTIFY_QUIET_HOURS", "23:00-07:00"),
		AbsPublicURL:     strings.TrimRight(env("ABS_PUBLIC_URL", ""), "/"),
		NotifyIconURL:    env("NOTIFY_ICON_URL", ""),
		AudibleLinkMode:  strings.ToLower(env("NOTIFY_AUDIBLE_LINK", "direct")),
		MCPToken:         env("MCP_TOKEN", ""),
		RefreshHour:      envInt("REFRESH_HOUR", 3),
		MaxPrefetch:      envInt("MAX_PREFETCH_PER_RUN", 60),
		RequestTimeout:   time.Duration(envInt("REQUEST_TIMEOUT_SECONDS", 20)) * time.Second,
		LogRequests:      envBool("LOG_REQUESTS", false),
	}
}

// Server owns the proxy, the cache and the Audible client.
type Server struct {
	cfg     Config
	client  *http.Client
	audible *Audible
	store   *Store
	tokens  *tokenCache
	proxy   http.Handler
	appJS   []byte

	seriesMu      sync.Map // seriesID -> *sync.Mutex
	notifyMu      sync.Mutex
	prefetchMu    sync.Mutex
	lastPrefetch  map[string]time.Time
	ownedMu       sync.Mutex
	ownedCache    map[string]ownedSet
	progressMu    sync.Mutex
	progressCache progressCacheEntry
	mcp           *mcpSessions
	worker        workerState
}

type progressCacheEntry struct {
	at  time.Time
	key string
	m   map[string]float64
}

func (s *Server) lockSeries(id string) func() {
	v, _ := s.seriesMu.LoadOrStore(id, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

func main() {
	cfg := loadConfig()
	appJS, err := webFS.ReadFile("web/app.js")
	if err != nil {
		log.Fatalf("embedded app.js missing: %v", err)
	}

	store, err := NewStore(cfg.DataDir)
	if err != nil {
		log.Fatalf("cannot use data dir %q: %v", cfg.DataDir, err)
	}
	setAudibleStorefront(cfg.AudibleHost)
	debugEnabled = os.Getenv("NOTIFY_DEBUG") == "1"

	s := &Server{
		cfg:          cfg,
		client:       &http.Client{Timeout: cfg.RequestTimeout},
		audible:      NewAudible(cfg.AudibleHost, cfg.RequestTimeout),
		store:        store,
		tokens:       newTokenCache(),
		appJS:        appJS,
		lastPrefetch: map[string]time.Time{},
		mcp:          newMCPSessions(),
	}
	s.proxy = s.newProxy()

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           s,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	if cfg.APIToken != "" && cfg.Worker {
		s.startWorker()
	}

	log.Printf("abs-series-ext listening on %s -> %s (audible=%s, inject=%v, ttl=%s, worker=%v, mcp=%v)",
		cfg.Addr, cfg.Upstream, cfg.AudibleHost, cfg.Inject, cfg.CacheTTL, cfg.Worker && cfg.APIToken != "", cfg.MCPToken != "")
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}

// ServeHTTP routes our own namespace to the extension handlers and everything
// else to Audiobookshelf unchanged.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if tail, ok := s.extTail(r.URL.Path); ok {
		s.handleExt(w, r, tail)
		return
	}
	// A dedicated MCP hostname points straight at this container, so "/mcp" works
	// without the /series-ext/ prefix too.
	if r.URL.Path == "/mcp" {
		s.handleMCP(w, r)
		return
	}
	if id, ok := gapIDFromPath(r.URL.Path); ok {
		if s.handleGapPath(w, r, id) {
			return
		}
	}
	s.proxy.ServeHTTP(w, r)
}

// gapIDFromPath finds an "absx-<asin>" id anywhere in the path, e.g.
// /audiobookshelf/api/items/absx-B07424XXN2/cover or /audiobookshelf/item/absx-B07424XXN2.
func gapIDFromPath(p string) (string, bool) {
	i := strings.Index(p, gapIDPrefix)
	if i < 0 {
		return "", false
	}
	rest := p[i+len(gapIDPrefix):]
	end := len(rest)
	for j, c := range rest {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			end = j
			break
		}
	}
	if end == 0 {
		return "", false
	}
	return gapIDPrefix + rest[:end], true
}

// extTail matches "/series-ext/<tail>" anywhere in the path so it works with or
// without a ROUTER_BASE_PATH prefix (e.g. /audiobookshelf/series-ext/app.js).
func (s *Server) extTail(p string) (string, bool) {
	const marker = "/series-ext/"
	i := strings.Index(p, marker)
	if i < 0 {
		return "", false
	}
	return p[i+len(marker):], true
}
