package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NolanHo/doc-bridge/internal/backend"
	"github.com/NolanHo/doc-bridge/internal/feishu"
	"github.com/NolanHo/doc-bridge/internal/siyuan"
)

func TestMCPProtocolAndSchemaBudget(t *testing.T) {
	reg := backend.NewRegistry()
	reg.Register("siyuan", func() backend.Backend { return siyuan.NewBackend("http://127.0.0.1:1", "") })
	reg.Register("feishu", func() backend.Backend { return feishu.NewBackend() }, "lark")

	srv := NewServer(reg)

	// Verify slim schema budget across BOTH SiYuan and Feishu combined!
	rawTools, err := json.Marshal(Tools())
	if err != nil {
		t.Fatalf("marshal tools: %v", err)
	}
	if len(Tools()) != 8 {
		t.Fatalf("expected 8 unified tools, got %d", len(Tools()))
	}
	if len(rawTools) > 8000 {
		t.Fatalf("MCP tool schema too bloated (%d bytes > 8000 bytes)", len(rawTools))
	}

	// Verify stdio initialize + tools/list + ping + notification handling
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping","params":{}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses (notification omitted), got %d:\n%s", len(lines), out.String())
	}

	var initResp rpcResponse
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatalf("unmarshal init: %v", err)
	}
	resMap, _ := initResp.Result.(map[string]any)
	info, _ := resMap["serverInfo"].(map[string]any)
	if info["name"] != ServerName {
		t.Fatalf("unexpected serverInfo: %+v", info)
	}
}
