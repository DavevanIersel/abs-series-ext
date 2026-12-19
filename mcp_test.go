package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mcpTestServer() *Server {
	return &Server{cfg: Config{MCPToken: "secret-token"}, mcp: newMCPSessions()}
}

func mcpPost(t *testing.T, s *Server, token, session string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/series-ext/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	rec := httptest.NewRecorder()
	s.handleMCP(rec, req)
	return rec
}

func rpcBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, rec.Body.String())
	}
	return out
}

func TestMCPDisabledWithoutToken(t *testing.T) {
	s := &Server{cfg: Config{}, mcp: newMCPSessions()}
	rec := mcpPost(t, s, "", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("without MCP_TOKEN the endpoint must be off, got %d", rec.Code)
	}
}

func TestMCPRequiresBearer(t *testing.T) {
	s := mcpTestServer()
	rec := mcpPost(t, s, "wrong", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: %d, want 401", rec.Code)
	}
}

func TestMCPInitializeAndSession(t *testing.T) {
	s := mcpTestServer()
	rec := mcpPost(t, s, "secret-token", "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "0"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize: %d %s", rec.Code, rec.Body.String())
	}
	sid := rec.Header().Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("initialize must return Mcp-Session-Id")
	}
	res := rpcBody(t, rec)["result"].(map[string]any)
	if res["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v", res["protocolVersion"])
	}
	if info := res["serverInfo"].(map[string]any); info["name"] != "abs-series-ext" {
		t.Errorf("serverInfo = %v", info)
	}

	// a notification is accepted with 202 and no body
	notif := mcpPost(t, s, "secret-token", sid, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if notif.Code != http.StatusAccepted {
		t.Errorf("notifications/initialized: %d, want 202", notif.Code)
	}

	// tools/list works with the session, and fails cleanly without one
	list := mcpPost(t, s, "secret-token", sid, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list: %d %s", list.Code, list.Body.String())
	}
	tools := rpcBody(t, list)["result"].(map[string]any)["tools"].([]any)
	if len(tools) != len(mcpToolDefs()) || len(tools) < 5 {
		t.Errorf("tools = %d", len(tools))
	}
	for _, tl := range tools {
		m := tl.(map[string]any)
		if m["name"] == "" || m["description"] == "" || m["inputSchema"] == nil {
			t.Errorf("tool without a definition: %v", m)
		}
	}

	if rec := mcpPost(t, s, "secret-token", "", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"}); rec.Code != http.StatusBadRequest {
		t.Errorf("missing session: %d, want 400", rec.Code)
	}
	if rec := mcpPost(t, s, "secret-token", "nope", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"}); rec.Code != http.StatusNotFound {
		t.Errorf("unknown session: %d, want 404", rec.Code)
	}
}

func TestMCPProtocolVersionNegotiation(t *testing.T) {
	s := mcpTestServer()
	res := rpcBody(t, mcpPost(t, s, "secret-token", "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2024-11-05"},
	}))["result"].(map[string]any)
	if res["protocolVersion"] != "2024-11-05" {
		t.Errorf("supported version should be echoed, got %v", res["protocolVersion"])
	}
	res = rpcBody(t, mcpPost(t, s, "secret-token", "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "1999-01-01"},
	}))["result"].(map[string]any)
	if res["protocolVersion"] != mcpProtocolVersion {
		t.Errorf("unknown version should fall back to ours, got %v", res["protocolVersion"])
	}
}

func TestMCPToolsCallUnknownTool(t *testing.T) {
	s := mcpTestServer()
	rec := mcpPost(t, s, "secret-token", "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18"},
	})
	sid := rec.Header().Get("Mcp-Session-Id")
	call := mcpPost(t, s, "secret-token", sid, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "does_not_exist", "arguments": map[string]any{}},
	})
	res := rpcBody(t, call)["result"].(map[string]any)
	if res["isError"] != true {
		t.Errorf("unknown tool should be a tool error, got %v", res)
	}
	if !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "does_not_exist") {
		t.Errorf("error text should name the tool: %v", res)
	}
}

func TestMCPTransport(t *testing.T) {
	s := mcpTestServer()
	for _, m := range []string{http.MethodGet} {
		req := httptest.NewRequest(m, "/series-ext/mcp", nil)
		req.Header.Set("Authorization", "Bearer secret-token")
		rec := httptest.NewRecorder()
		s.handleMCP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, want 405", m, rec.Code)
		}
	}
	init := mcpPost(t, s, "secret-token", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	sid := init.Header().Get("Mcp-Session-Id")

	del := httptest.NewRequest(http.MethodDelete, "/series-ext/mcp", nil)
	del.Header.Set("Authorization", "Bearer secret-token")
	del.Header.Set("Mcp-Session-Id", sid)
	rec := httptest.NewRecorder()
	s.handleMCP(rec, del)
	if rec.Code != http.StatusNoContent {
		t.Errorf("DELETE: %d, want 204", rec.Code)
	}
	if s.mcp.valid(sid) {
		t.Error("DELETE must end the session")
	}
}
