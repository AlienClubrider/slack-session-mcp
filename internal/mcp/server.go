package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
)

// ToolRunner is what the server needs from the Slack side: the tool list and
// a way to run one tool.
type ToolRunner interface {
	Tools() []ToolDefinition
	Execute(ctx context.Context, name ToolName, args map[string]any) (*ToolResult, error)
}

// Server is a minimal MCP server over newline-delimited JSON-RPC 2.0 (the
// stdio transport). It supports initialize, ping, tools/list and tools/call.
type Server struct {
	Name         string
	Version      string
	Instructions string // sent to the client on initialize, if set
	Runner       ToolRunner
}

const latestProtocol = "2025-06-18"

var supportedProtocols = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Serve reads requests from in and writes responses to out until in closes.
// Tool calls run concurrently; writes are serialized.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	var writeMu sync.Mutex
	enc := json.NewEncoder(out)
	write := func(r response) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = enc.Encode(r)
	}

	var wg sync.WaitGroup
	defer wg.Wait()

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			write(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if len(req.ID) == 0 {
			continue // a notification (initialized, cancelled): nothing to answer
		}
		if req.Method == "tools/call" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				write(s.handle(ctx, req))
			}()
			continue
		}
		write(s.handle(ctx, req))
	}
	return sc.Err()
}

func (s *Server) handle(ctx context.Context, req request) response {
	resp := response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := latestProtocol
		if supportedProtocols[p.ProtocolVersion] {
			version = p.ProtocolVersion
		}
		result := map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
		}
		if s.Instructions != "" {
			result["instructions"] = s.Instructions
		}
		resp.Result = result
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": s.toolList()}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			resp.Error = &rpcError{Code: -32602, Message: "invalid params: name is required"}
			return resp
		}
		if !s.hasTool(p.Name) {
			resp.Error = &rpcError{Code: -32602, Message: "unknown tool: " + p.Name}
			return resp
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		res, err := s.Runner.Execute(ctx, ToolName(p.Name), p.Arguments)
		if err != nil {
			res = &ToolResult{Data: err.Error(), IsError: true}
		}
		if res == nil {
			res = &ToolResult{}
		}
		resp.Result = map[string]any{
			"content": []map[string]any{{"type": "text", "text": res.Data}},
			"isError": res.IsError,
		}
	default:
		resp.Error = &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
	return resp
}

func (s *Server) hasTool(name string) bool {
	for _, t := range s.Runner.Tools() {
		if string(t.Name) == name {
			return true
		}
	}
	return false
}

func (s *Server) toolList() []map[string]any {
	defs := s.Runner.Tools()
	out := make([]map[string]any, 0, len(defs))
	for _, t := range defs {
		out = append(out, map[string]any{
			"name":        string(t.Name),
			"description": t.Description,
			"inputSchema": InputSchema(t),
		})
	}
	return out
}

// InputSchema builds a JSON Schema object for a tool. Switchboard describes
// parameters by name only, so the type comes from the name: a few known
// booleans and integers, everything else a string.
func InputSchema(t ToolDefinition) map[string]any {
	names := make([]string, 0, len(t.Parameters))
	for n := range t.Parameters {
		names = append(names, n)
	}
	sort.Strings(names)
	props := make(map[string]any, len(names))
	for _, n := range names {
		props[n] = map[string]any{"type": paramType(n), "description": t.Parameters[n]}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(t.Required) > 0 {
		schema["required"] = t.Required
	}
	return schema
}

func paramType(name string) string {
	switch name {
	case "limit", "count", "page", "status_expiration":
		return "integer"
	case "exclude_archived", "include_disabled", "include_users", "is_private":
		return "boolean"
	}
	return "string"
}
