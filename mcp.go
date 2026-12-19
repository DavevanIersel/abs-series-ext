package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// A small MCP (Model Context Protocol) server, Streamable HTTP transport, mounted
// at <extension base>/mcp. It exposes what this extension knows and Audiobookshelf
// does not: which volumes exist on Audible for the series in the library and are
// missing / not released yet. Auth is a bearer token (MCP_TOKEN); with no token
// configured the endpoint is disabled.

const mcpProtocolVersion = "2025-06-18"

var mcpSupportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

type mcpSessions struct {
	mu       sync.Mutex
	sessions map[string]time.Time
}

func newMCPSessions() *mcpSessions { return &mcpSessions{sessions: map[string]time.Time{}} }

func (m *mcpSessions) create() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	m.mu.Lock()
	defer m.mu.Unlock()
	// drop expired sessions now and then
	for k, t := range m.sessions {
		if time.Since(t) > 24*time.Hour {
			delete(m.sessions, k)
		}
	}
	m.sessions[id] = time.Now()
	return id
}

func (m *mcpSessions) valid(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.sessions[id]
	return ok && time.Since(t) <= 24*time.Hour
}

func (m *mcpSessions) drop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, id)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any) {
	if id == nil {
		id = json.RawMessage("null")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, msg string) {
	if id == nil {
		id = json.RawMessage("null")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   rpcErrorBody{Code: code, Message: msg},
	})
}

// handleMCP serves the Streamable HTTP MCP endpoint: POST for JSON-RPC,
// DELETE to end a session, GET answers 405 (no server-initiated stream).
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if s.cfg.MCPToken == "" {
		http.NotFound(w, r)
		return
	}
	if !mcpAuthorized(r, s.cfg.MCPToken) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="abs-series-ext"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodDelete:
		if id := r.Header.Get("Mcp-Session-Id"); id != "" {
			s.mcp.drop(id)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed: this server uses POST JSON-RPC, no SSE stream", http.StatusMethodNotAllowed)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "cannot read request", http.StatusBadRequest)
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPCError(w, http.StatusBadRequest, nil, -32700, "parse error")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeRPCError(w, http.StatusBadRequest, req.ID, -32600, "invalid request")
		return
	}

	// Notifications get no JSON-RPC response; 202 Accepted with an empty body.
	if len(req.ID) == 0 || string(req.ID) == "null" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	if req.Method == "initialize" {
		sid := s.mcp.create()
		w.Header().Set("Mcp-Session-Id", sid)
		writeRPC(w, req.ID, s.mcpInitializeResult(req.Params))
		return
	}

	// Everything else needs the session from initialize. A missing header is a
	// client error (400); an unknown/expired id is 404, which tells the client to
	// initialize again.
	sid := r.Header.Get("Mcp-Session-Id")
	if sid == "" {
		writeRPCError(w, http.StatusBadRequest, req.ID, -32600, "missing Mcp-Session-Id header (initialize first)")
		return
	}
	if !s.mcp.valid(sid) {
		writeRPCError(w, http.StatusNotFound, req.ID, -32001, "unknown or expired session, initialize again")
		return
	}

	switch req.Method {
	case "ping":
		writeRPC(w, req.ID, map[string]any{})
	case "tools/list":
		writeRPC(w, req.ID, map[string]any{"tools": mcpToolDefs()})
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			writeRPCError(w, http.StatusBadRequest, req.ID, -32602, "tools/call needs params.name")
			return
		}
		text, isError := s.mcpCallTool(params.Name, params.Arguments)
		res := map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		}
		if isError {
			res["isError"] = true
		}
		writeRPC(w, req.ID, res)
	case "resources/list":
		writeRPC(w, req.ID, map[string]any{"resources": []any{}})
	case "prompts/list":
		writeRPC(w, req.ID, map[string]any{"prompts": []any{}})
	default:
		writeRPCError(w, http.StatusBadRequest, req.ID, -32601, "method not found: "+req.Method)
	}
}

func mcpAuthorized(r *http.Request, token string) bool {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if len(h) <= len(p) || !strings.EqualFold(h[:len(p)], p) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(h[len(p):])), []byte(token)) == 1
}

func (s *Server) mcpInitializeResult(params json.RawMessage) map[string]any {
	version := mcpProtocolVersion
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(params, &p) == nil && p.ProtocolVersion != "" {
		for _, v := range mcpSupportedVersions {
			if v == p.ProtocolVersion {
				version = v
				break
			}
		}
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      map[string]any{"name": "abs-series-ext", "version": extVersion},
		"instructions": "Read-only view of which Audible volumes exist for the series in this " +
			"Audiobookshelf library: missing volumes and announced releases. Start with " +
			"series_list, then series_gaps for one series, upcoming_volumes for what is " +
			"coming, or missing_volumes for everything that exists but is not in the library.",
	}
}

// ---------- tool definitions ----------

func mcpToolDefs() []map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	num := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	return []map[string]any{
		{
			"name":        "series_list",
			"description": "List the series in the Audiobookshelf library with the number of volumes owned, missing (exists on Audible, not in your library) and upcoming (announced, not released yet). Optional query filters on series name or author.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": str("case-insensitive substring matched against the series name and author"),
					"limit": num("maximum series to return (default 200)"),
				},
			},
		},
		{
			"name":        "series_gaps",
			"description": "For one series, list every volume: what you own, which volumes exist on Audible but are missing from your library, and which are announced/upcoming. Each missing volume has its release date, runtime, ASIN and Audible link.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"series": str("series name (or part of it) or the Audiobookshelf series id"),
				},
				"required": []string{"series"},
			},
		},
		{
			"name":        "upcoming_volumes",
			"description": "Announced Audible volumes that are not released yet, across all series in the library, soonest release first, with the number of days until release.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"days":  num("only include releases within this many days (default: all)"),
					"limit": num("maximum volumes to return (default 50)"),
				},
			},
		},
		{
			"name":        "missing_volumes",
			"description": "Already-released Audible volumes that are missing from the library, across all series. Optional query filters on series name, author or volume title.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": str("case-insensitive substring matched against series, author and title"),
					"limit": num("maximum volumes to return (default 100)"),
				},
			},
		},
		{
			"name":        "recent_notifications",
			"description": "New releases, announced volumes, release-date changes and release-day events the extension has pushed, newest first.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": num("maximum notifications to return (default 20)"),
				},
			},
		},
		{
			"name":        "refresh_series",
			"description": "Re-check one series against Audible right now (ignores the cache), then return its gaps, exactly like series_gaps.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"series": str("series name (or part of it) or the Audiobookshelf series id"),
				},
				"required": []string{"series"},
			},
		},
		{
			"name":        "extension_status",
			"description": "Health of the series-gap extension: version, how many series and volumes are indexed, and the background worker's last run.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

// ---------- tool implementations ----------

func (s *Server) mcpCallTool(name string, args map[string]any) (string, bool) {
	if args == nil {
		args = map[string]any{}
	}
	switch name {
	case "series_list":
		return s.toolSeriesList(strArg(args, "query"), intArg(args, "limit", 200)), false
	case "series_gaps":
		return s.toolSeriesGaps(strArg(args, "series"), false)
	case "refresh_series":
		return s.toolSeriesGaps(strArg(args, "series"), true)
	case "upcoming_volumes":
		return s.toolUpcoming(intArg(args, "days", 0), intArg(args, "limit", 50)), false
	case "missing_volumes":
		return s.toolMissing(strArg(args, "query"), intArg(args, "limit", 100)), false
	case "recent_notifications":
		return s.toolRecentNotifications(intArg(args, "limit", 20)), false
	case "extension_status":
		return s.toolStatus(), false
	}
	return fmt.Sprintf("unknown tool %q — call tools/list for the available names", name), true
}

func strArg(args map[string]any, k string) string {
	switch v := args[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}
	return ""
}

func intArg(args map[string]any, k string, def int) int {
	f, ok := args[k].(float64)
	if !ok || f <= 0 {
		return def
	}
	return int(f)
}

func (s *Server) toolSeriesList(query string, limit int) string {
	rows, err := s.store.DB().SeriesRows()
	if err != nil {
		return "cannot read series: " + err.Error()
	}
	q := strings.ToLower(query)
	matched := 0
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		if q != "" && !strings.Contains(strings.ToLower(r.Name), q) && !strings.Contains(strings.ToLower(r.Author), q) {
			continue
		}
		matched++
		if matched > limit {
			continue
		}
		p, _ := s.store.DB().GetPayload(r.ID)
		missing, upcoming := 0, 0
		if p != nil {
			missing, upcoming = len(p.Missing), len(p.Upcoming)
		}
		owned := 0
		if p != nil {
			owned = p.OwnedCount
		}
		line := fmt.Sprintf("- %s — %s · owned %d, missing %d, upcoming %d", r.Name, r.Author, owned, missing, upcoming)
		if r.Status != "" && r.Status != "ok" {
			line += " · status " + r.Status
		}
		if r.Invested {
			line += " · started"
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		if query != "" {
			return fmt.Sprintf("No series match %q (the library has %d series).", query, len(rows))
		}
		return "No series indexed yet. The background worker fills the index (ABS_API_TOKEN must be set)."
	}
	head := fmt.Sprintf("%d series", matched)
	if query != "" {
		head = fmt.Sprintf("%d of %d series matching %q", matched, len(rows), query)
	}
	if matched > limit {
		head += fmt.Sprintf(" (showing the first %d)", limit)
	}
	sort.Strings(lines)
	return head + ":\n" + strings.Join(lines, "\n")
}

// findSeries resolves an id, or a series name (exact first, then a unique substring).
func (s *Server) findSeries(query string) (*SeriesRow, string /*errorText*/) {
	rows, err := s.store.DB().SeriesRows()
	if err != nil {
		return nil, "cannot read series: " + err.Error()
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, "`series` is required: give a series name or its Audiobookshelf id"
	}
	for i := range rows {
		if rows[i].ID == q {
			return &rows[i], ""
		}
	}
	for i := range rows {
		if strings.ToLower(rows[i].Name) == q {
			return &rows[i], ""
		}
	}
	var hits []SeriesRow
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.Name), q) {
			hits = append(hits, r)
		}
	}
	if len(hits) == 1 {
		return &hits[0], ""
	}
	if len(hits) == 0 {
		return nil, fmt.Sprintf("no series in the index matches %q — call series_list to see the names", query)
	}
	names := make([]string, 0, len(hits))
	for _, h := range hits {
		names = append(names, fmt.Sprintf("%q (%s)", h.Name, h.ID))
	}
	return nil, fmt.Sprintf("%q matches %d series: %s — pass a longer name or the series id", query, len(hits), strings.Join(names, ", "))
}

func (s *Server) toolSeriesGaps(query string, refresh bool) (string, bool) {
	row, errText := s.findSeries(query)
	if row == nil {
		return errText, true
	}
	if refresh {
		if s.cfg.APIToken == "" {
			return "refresh_series needs ABS_API_TOKEN (the background worker's Audiobookshelf API key) configured on the extension", true
		}
		unlock := s.lockSeries(row.ID)
		_, err := s.refreshSeries(s.cfg.APIToken, row.ID)
		unlock()
		if err != nil {
			return "refresh failed: " + err.Error(), true
		}
	}
	p, err := s.store.DB().GetPayload(row.ID)
	if err != nil || p == nil {
		return fmt.Sprintf("%s (%s) has not been checked yet — try refresh_series", row.Name, row.ID), false
	}
	return formatSeriesGaps(row, p), false
}

func formatSeriesGaps(row *SeriesRow, p *Payload) string {
	var b strings.Builder
	audible := p.AudibleSeries
	if audible == "" {
		audible = row.Name
	}
	fmt.Fprintf(&b, "%s — %s\n", row.Name, row.Author)
	checked := "never"
	if p.FetchedAt > 0 {
		checked = time.Unix(p.FetchedAt, 0).UTC().Format("2006-01-02 15:04 UTC")
	}
	fmt.Fprintf(&b, "Audible series: %s · owned %d, missing %d, upcoming %d · checked %s",
		audible, p.OwnedCount, len(p.Missing), len(p.Upcoming), checked)
	if p.Status != "" && p.Status != "ok" {
		fmt.Fprintf(&b, " · status %s", p.Status)
	}
	b.WriteString("\n")

	if len(p.Missing) == 0 && len(p.Upcoming) == 0 {
		b.WriteString("\nNothing missing on Audible — you own every volume it lists.\n")
	}
	if len(p.Missing) > 0 {
		b.WriteString("\nMissing (exists on Audible, not in your library):\n")
		for _, v := range p.Missing {
			fmt.Fprintf(&b, "  - %s\n", volumeLine(v))
		}
	}
	if len(p.Upcoming) > 0 {
		b.WriteString("\nUpcoming (announced, not released yet):\n")
		for _, v := range p.Upcoming {
			fmt.Fprintf(&b, "  - %s\n", volumeLine(v))
		}
	}
	if len(p.Owned) > 0 {
		seqs := make([]string, 0, len(p.Owned))
		for _, o := range p.Owned {
			if o.Sequence != "" {
				seqs = append(seqs, "#"+o.Sequence)
			} else {
				seqs = append(seqs, o.Title)
			}
		}
		fmt.Fprintf(&b, "\nOwned volumes: %s\n", strings.Join(seqs, ", "))
	}
	return b.String()
}

func volumeLine(v Book) string {
	parts := []string{}
	if v.Sequence != "" {
		parts = append(parts, "#"+v.Sequence)
	}
	title := v.Title
	if title == "" {
		title = "(untitled)"
	}
	parts = append(parts, title)
	line := strings.Join(parts, " ")
	extra := []string{}
	if v.ReleaseDate != "" {
		extra = append(extra, "released "+humanDate(v.ReleaseDate))
	}
	if v.RuntimeMin > 0 {
		extra = append(extra, runtimeText(v.RuntimeMin))
	}
	if len(v.Narrators) > 0 {
		extra = append(extra, "narrated by "+strings.Join(v.Narrators, ", "))
	}
	if v.EbookOnly {
		extra = append(extra, "ebook owned, audiobook missing")
	}
	if v.ASIN != "" {
		extra = append(extra, "ASIN "+v.ASIN)
		extra = append(extra, audibleClick(v.ASIN))
	}
	if len(extra) > 0 {
		line += " — " + strings.Join(extra, " · ")
	}
	return line
}

func (s *Server) toolUpcoming(days, limit int) string {
	payloads, err := s.store.DB().AllPayloads()
	if err != nil {
		return "cannot read the index: " + err.Error()
	}
	type row struct {
		series string
		book   Book
	}
	today := todayISO()
	var rows []row
	for _, p := range payloads {
		for _, v := range p.Upcoming {
			rows = append(rows, row{series: p.SeriesName, book: v})
		}
		// a Missing volume whose release date is in the future is announced too
		for _, v := range p.Missing {
			if v.ReleaseDate != "" && v.ReleaseDate > today {
				rows = append(rows, row{series: p.SeriesName, book: v})
			}
		}
	}
	if len(rows) == 0 {
		return "No announced volumes across the indexed series."
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].book.ReleaseDate < rows[j].book.ReleaseDate })
	if days > 0 {
		until := time.Now().AddDate(0, 0, days).Format("2006-01-02")
		kept := rows[:0]
		for _, r := range rows {
			if r.book.ReleaseDate != "" && r.book.ReleaseDate <= until {
				kept = append(kept, r)
			}
		}
		rows = kept
		if len(rows) == 0 {
			return fmt.Sprintf("No volume is announced for release within %d days.", days)
		}
	}
	var b strings.Builder
	n := len(rows)
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	fmt.Fprintf(&b, "%d announced volume(s), soonest first:\n", n)
	for _, r := range rows {
		in := ""
		if r.book.ReleaseDate != "" {
			if d := daysUntil(r.book.ReleaseDate); d > 0 {
				in = fmt.Sprintf(" (in %d days)", d)
			}
		}
		fmt.Fprintf(&b, "  - %s — %s%s\n", r.series, volumeLine(r.book), in)
	}
	return b.String()
}

func (s *Server) toolMissing(query string, limit int) string {
	payloads, err := s.store.DB().AllPayloads()
	if err != nil {
		return "cannot read the index: " + err.Error()
	}
	q := strings.ToLower(query)
	type row struct {
		series, author string
		book           Book
	}
	var rows []row
	for _, p := range payloads {
		for _, v := range p.Missing {
			if q != "" && !strings.Contains(strings.ToLower(p.SeriesName), q) &&
				!strings.Contains(strings.ToLower(p.Author), q) &&
				!strings.Contains(strings.ToLower(v.Title), q) {
				continue
			}
			rows = append(rows, row{series: p.SeriesName, author: p.Author, book: v})
		}
	}
	if len(rows) == 0 {
		if query != "" {
			return fmt.Sprintf("No missing volume matches %q.", query)
		}
		return "Nothing missing — the index has no gaps."
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := strings.ToLower(rows[i].series), strings.ToLower(rows[j].series)
		if a != b {
			return a < b
		}
		return floatOf(rows[i].book.Sequence) < floatOf(rows[j].book.Sequence)
	})
	n := len(rows)
	if limit > 0 && n > limit {
		rows = rows[:limit]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d missing volume(s)", n)
	if query != "" {
		fmt.Fprintf(&b, " matching %q", query)
	}
	if n > len(rows) {
		fmt.Fprintf(&b, " (showing the first %d)", len(rows))
	}
	b.WriteString(":\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "  - %s — %s\n", r.series, volumeLine(r.book))
	}
	return b.String()
}

func floatOf(seq string) float64 {
	f, _ := sequenceFloat(seq)
	return f
}

func (s *Server) toolRecentNotifications(limit int) string {
	rows := s.store.DB().RecentNotifications(limit)
	if len(rows) == 0 {
		return "No notifications have been sent yet."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d recent notification(s), newest first:\n", len(rows))
	for _, n := range rows {
		when := ""
		if n.SentAt > 0 {
			when = time.Unix(n.SentAt, 0).UTC().Format("2006-01-02 15:04 UTC")
		}
		line := fmt.Sprintf("  - %s — %s: %s", when, n.SeriesName, n.Title)
		if n.Kind != "" {
			line += " [" + n.Kind + "]"
		}
		if n.ReleaseDate != "" {
			line += " release " + n.ReleaseDate
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func (s *Server) toolStatus() string {
	series, volumes := s.store.DB().Stats()
	w := s.worker.snapshot()
	var b strings.Builder
	b.WriteString("abs-series-ext " + extVersion + "\n")
	fmt.Fprintf(&b, "index: %d series, %d volumes\n", series, volumes)
	fmt.Fprintf(&b, "cache TTL: %dh · worker every %dh · max %d series per cycle\n",
		int(s.cfg.CacheTTL.Hours()), int(s.cfg.RefreshInterval.Hours()), s.cfg.MaxRefreshPerRun)
	fmt.Fprintf(&b, "worker: running=%v lastStart=%v lastEnd=%v lastChecked=%v\n",
		w["running"], unixOrNever(w["lastStart"]), unixOrNever(w["lastEnd"]), w["lastChecked"])
	if e, _ := w["lastError"].(string); e != "" {
		fmt.Fprintf(&b, "worker last error: %s\n", e)
	}
	fmt.Fprintf(&b, "notifications: %v, audible marketplace: %s\n", s.cfg.Notify, s.cfg.AudibleHost)
	return b.String()
}

func unixOrNever(v any) string {
	switch n := v.(type) {
	case int64:
		if n == 0 {
			return "never"
		}
		return time.Unix(n, 0).UTC().Format("2006-01-02 15:04 UTC")
	case int:
		if n == 0 {
			return "never"
		}
		return time.Unix(int64(n), 0).UTC().Format("2006-01-02 15:04 UTC")
	}
	return "never"
}
