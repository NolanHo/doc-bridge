// Package mcp implements an ultra-slim 8-tool Stdio MCP server (JSON-RPC 2.0)
// unified across SiYuan Note and Feishu/Lark Docs (~1.3K tokens total schema).
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/NolanHo/doc-bridge/internal/backend"
)

const (
	ServerName      = "doc-bridge"
	ServerVersion   = "0.3.0"
	ProtocolVersion = "2024-11-05"
)

type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func Tools() []ToolDef {
	backendProp := map[string]any{
		"type":        "string",
		"enum":        []string{"siyuan", "feishu"},
		"description": "Target backend: siyuan (default) or feishu.",
	}
	return []ToolDef{
		{
			Name:        "doc_search",
			Description: "List containers (SiYuan notebooks / Feishu wiki spaces) or search docs/blocks by keyword.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend":   backendProp,
					"kind":      map[string]any{"type": "string", "enum": []string{"containers", "docs", "blocks"}, "description": "containers: list notebooks/spaces; docs: search documents; blocks: search block content."},
					"query":     map[string]any{"type": "string", "description": "Search keyword (required for docs/blocks)."},
					"container": map[string]any{"type": "string", "description": "Optional notebook/space filter."},
					"limit":     map[string]any{"type": "integer", "description": "Max results (default 15, max 50)."},
				},
				"required": []string{"kind"},
			},
		},
		{
			Name:        "doc_outline",
			Description: "Mode B step 1: get heading tree, top-level block IDs + previews, revision_id, and CAS sync state.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend":    backendProp,
					"doc_id":     map[string]any{"type": "string", "description": "Remote document ID (or Feishu doc URL/token)."},
					"max_blocks": map[string]any{"type": "integer", "description": "Max child blocks to return (default 60)."},
				},
				"required": []string{"doc_id"},
			},
		},
		{
			Name:        "doc_read",
			Description: "Mode B step 2: read lossless Kramdown/XML (with block IDs) or canonical Markdown of a doc/block plus SHA-256. For a single Feishu block pass '<doc_id>#<block_id>'.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend": backendProp,
					"id":      map[string]any{"type": "string", "description": "Document ID, SiYuan block ID, or Feishu '<doc_id>#<block_id>'."},
					"mode":    map[string]any{"type": "string", "enum": []string{"raw", "kramdown", "xml", "markdown"}, "description": "raw/kramdown/xml (lossless for edits) or markdown."},
				},
				"required": []string{"id"},
			},
		},
		{
			Name:        "doc_patch",
			Description: "Mode B step 3: surgically update, insert_after, insert_before, append, prepend, delete, or str_replace blocks with block/revision CAS and optional rebase_cas.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend":               backendProp,
					"action":                map[string]any{"type": "string", "enum": []string{"update", "insert_after", "insert_before", "append", "prepend", "delete", "str_replace"}},
					"doc_id":                map[string]any{"type": "string", "description": "Document ID (required for feishu; optional helper for siyuan rebase_cas)."},
					"target_id":             map[string]any{"type": "string", "description": "Block ID (or parent/doc ID for append/prepend)."},
					"end_target_id":         map[string]any{"type": "string", "description": "Optional range end block ID (Feishu block_replace/block_delete)."},
					"pattern":               map[string]any{"type": "string", "description": "Text pattern for Feishu str_replace."},
					"markdown":              map[string]any{"type": "string", "description": "Replacement or inserted content (Markdown or DocxXML)."},
					"format":                map[string]any{"type": "string", "enum": []string{"markdown", "xml"}, "description": "Content format (default markdown; xml supported on feishu)."},
					"expected_block_sha256": map[string]any{"type": "string", "description": "Optional SHA-256 from doc_read; aborts on block drift."},
					"expected_revision_id":  map[string]any{"type": "integer", "description": "Optional Feishu revision_id for server-side CAS."},
					"rebase_cas":            map[string]any{"type": "boolean", "description": "Refresh document CAS baseline after patching."},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "doc_sync",
			Description: "Mode A: CAS-safe full in-place sync of a local Markdown file to SiYuan or Feishu (preserves doc_id, uploads local images on SiYuan, refuses overwrite on remote drift with unified diff + block IDs).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend":     backendProp,
					"file_path":   map[string]any{"type": "string", "description": "Absolute path to local Markdown file."},
					"container":   map[string]any{"type": "string", "description": "SiYuan notebook ID/name, or Feishu folder/wiki token / 'my_library'."},
					"target_path": map[string]any{"type": "string", "description": "SiYuan hPath (e.g. /Sync/Doc) or Feishu document title."},
					"doc_id":      map[string]any{"type": "string", "description": "Optional explicit target document ID."},
					"source_key":  map[string]any{"type": "string", "description": "Optional stable source key for CAS tracking."},
					"dry_run":     map[string]any{"type": "boolean", "description": "Preview CAS status without writing."},
					"force":       map[string]any{"type": "boolean", "description": "Bypass CAS conflict check (only with explicit approval)."},
					"adopt":       map[string]any{"type": "boolean", "description": "Record CAS baseline on an existing untracked doc without overwriting."},
				},
				"required": []string{"file_path"},
			},
		},
		{
			Name:        "doc_pull",
			Description: "Export a remote document to Markdown, or diff a local Markdown file against remote without modifying either side.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend":     backendProp,
					"doc_id":      map[string]any{"type": "string", "description": "Remote document ID."},
					"file_path":   map[string]any{"type": "string", "description": "Optional local Markdown file to diff against."},
					"container":   map[string]any{"type": "string", "description": "Optional container ID/name when diffing without doc_id."},
					"target_path": map[string]any{"type": "string", "description": "Optional target path/title when diffing without doc_id."},
				},
			},
		},
		{
			Name:        "doc_attrs",
			Description: "Get or set custom attributes (`custom-*` / `tags` on SiYuan; CAS ledger metadata on Feishu).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend": backendProp,
					"action":  map[string]any{"type": "string", "enum": []string{"get", "set"}},
					"id":      map[string]any{"type": "string", "description": "Block or document ID."},
					"attrs":   map[string]any{"type": "object", "description": "String key-value map for action=set."},
				},
				"required": []string{"action", "id"},
			},
		},
		{
			Name:        "doc_sql",
			Description: "Run a read-only SQL SELECT query (SiYuan SQLite index: blocks, attributes, refs).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"backend": backendProp,
					"stmt":    map[string]any{"type": "string", "description": "Read-only SQL SELECT statement."},
				},
				"required": []string{"stmt"},
			},
		},
	}
}

type Server struct {
	Registry *backend.Registry
}

func NewServer(reg *backend.Registry) *Server {
	return &Server{Registry: reg}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) ServeStdio(ctx context.Context) error {
	return s.Serve(ctx, os.Stdin, os.Stdout)
}

func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	// Support large payloads up to 16 MiB per JSON-RPC message.
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				ID:      nil,
				Error:   &rpcError{Code: -32700, Message: "Parse error: " + err.Error()},
			})
			continue
		}
		resp := s.Handle(ctx, req)
		if resp != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func (s *Server) Handle(ctx context.Context, req rpcRequest) *rpcResponse {
	if strings.HasPrefix(req.Method, "notifications/") {
		return nil
	}
	ok := func(result any) *rpcResponse {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
	}
	fail := func(code int, msg string) *rpcResponse {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: code, Message: msg}}
	}

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		ver := params.ProtocolVersion
		if ver == "" {
			ver = ProtocolVersion
		}
		return ok(map[string]any{
			"protocolVersion": ver,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": ServerName, "version": ServerVersion},
		})
	case "ping":
		return ok(map[string]any{})
	case "tools/list":
		return ok(map[string]any{"tools": Tools()})
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return fail(-32602, "Invalid params: "+err.Error())
		}
		data, err := s.callTool(ctx, params.Name, params.Arguments)
		if err != nil {
			errJSON, _ := json.Marshal(map[string]string{"error": err.Error()})
			return ok(map[string]any{
				"content": []map[string]string{{"type": "text", "text": string(errJSON)}},
				"isError": true,
			})
		}
		pretty, _ := json.MarshalIndent(data, "", "  ")
		return ok(map[string]any{
			"content": []map[string]string{{"type": "text", "text": string(pretty)}},
			"isError": false,
		})
	default:
		if req.ID == nil {
			return nil
		}
		return fail(-32601, "Method not found: "+req.Method)
	}
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	bName := getStr(args, "backend")
	b, err := s.Registry.Get(bName)
	if err != nil {
		return nil, err
	}

	switch name {
	case "doc_search":
		return b.Search(ctx, backend.SearchRequest{
			Kind:      getStr(args, "kind"),
			Query:     getStr(args, "query"),
			Container: getStr(args, "container"),
			Limit:     getInt(args, "limit"),
		})
	case "doc_outline":
		return b.Outline(ctx, getStr(args, "doc_id"), getInt(args, "max_blocks"))
	case "doc_read":
		return b.Read(ctx, getStr(args, "id"), getStr(args, "mode"))
	case "doc_patch":
		return b.Patch(ctx, backend.PatchRequest{
			Action:              getStr(args, "action"),
			DocID:               getStr(args, "doc_id"),
			TargetID:            getStr(args, "target_id"),
			EndTargetID:         getStr(args, "end_target_id"),
			Pattern:             getStr(args, "pattern"),
			Markdown:            getStr(args, "markdown"),
			Format:              getStr(args, "format"),
			ExpectedBlockSHA256: getStr(args, "expected_block_sha256"),
			ExpectedRevisionID:  getInt(args, "expected_revision_id"),
			RebaseCAS:           getBool(args, "rebase_cas"),
		})
	case "doc_sync":
		return b.SyncMarkdown(ctx, backend.SyncRequest{
			FilePath:   getStr(args, "file_path"),
			Container:  getStr(args, "container"),
			TargetPath: getStr(args, "target_path"),
			DocID:      getStr(args, "doc_id"),
			SourceKey:  getStr(args, "source_key"),
			DryRun:     getBool(args, "dry_run"),
			Force:      getBool(args, "force"),
			Adopt:      getBool(args, "adopt"),
			SyncTags:   true,
		})
	case "doc_pull":
		if fp := getStr(args, "file_path"); fp != "" {
			return b.DiffMarkdown(ctx, backend.DiffRequest{
				FilePath:   fp,
				Container:  getStr(args, "container"),
				TargetPath: getStr(args, "target_path"),
				DocID:      getStr(args, "doc_id"),
			})
		}
		docID := getStr(args, "doc_id")
		if docID == "" {
			return nil, fmt.Errorf("doc_id is required when file_path is not provided")
		}
		return b.Read(ctx, docID, "markdown")
	case "doc_attrs":
		attrs := map[string]string{}
		if m, ok := args["attrs"].(map[string]any); ok {
			for k, v := range m {
				attrs[k] = fmt.Sprintf("%v", v)
			}
		}
		return b.Attrs(ctx, backend.AttrsRequest{
			Action: getStr(args, "action"),
			ID:     getStr(args, "id"),
			Attrs:  attrs,
		})
	case "doc_sql":
		rows, err := b.SQL(ctx, getStr(args, "stmt"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"backend": b.Name(), "rows": rows}, nil
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func getStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func getInt(m map[string]any, key string) int {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

func getBool(m map[string]any, key string) bool {
	v, ok := m[key].(bool)
	return ok && v
}
