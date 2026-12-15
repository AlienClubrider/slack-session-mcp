// Package mcp holds the tool types the Slack tools are written against and a
// small Model Context Protocol server that speaks JSON-RPC over stdio.
package mcp

import "encoding/json"

// ToolName is the name an MCP client calls a tool by.
type ToolName string

// ToolDefinition describes one tool. Parameters maps a parameter name to its
// description (Switchboard's shape); the server turns it into a JSON Schema.
type ToolDefinition struct {
	Name        ToolName
	Description string
	Parameters  map[string]string
	Required    []string
}

// ToolResult is the text a tool returns, and whether it is an error.
type ToolResult struct {
	Data    string
	IsError bool
}

// JSONResult marshals v to JSON and returns it as a ToolResult.
func JSONResult(v any) (*ToolResult, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return &ToolResult{Data: err.Error(), IsError: true}, nil
	}
	return &ToolResult{Data: string(data)}, nil
}

// ErrResult turns an error into an error ToolResult the model can read.
func ErrResult(err error) (*ToolResult, error) {
	if err == nil {
		return nil, nil
	}
	return &ToolResult{Data: err.Error(), IsError: true}, nil
}
