# doc-bridge

**Single-binary, zero-dependency Go CLI + ultra-slim 8-tool MCP server + Agent Skill for CAS-safe Markdown sync and surgical block editing across [SiYuan Note](https://github.com/siyuan-note/siyuan) and Feishu/Lark Docs.**

Built with 100% Go standard library (`CGO_ENABLED=0`, zero external dependencies in `go.mod`).

---

## Supported Backends

| Backend | Transport | Mode A (Full CAS Sync) | Mode B (Surgical Block Patch) | CAS Backing |
| :--- | :--- | :--- | :--- | :--- |
| **`siyuan`** | Native HTTP Kernel API (`/api/*`) | In-place update (preserves `doc_id`) + HTTP multipart asset upload & SHA-256 dedup | `outline` → `read(kramdown)` → `patch` (`update`/`insert`/`append`/`delete`) + block-level CAS | SiYuan native `custom-sync-*` doc attrs |
| **`feishu`** (`lark`) | `lark-cli` (DPoP user OAuth) | In-place update (preserves `document_id`) guarded by `revision_id` + canonical SHA-256 | `outline` → `read(xml/markdown)` → `patch` (`block_replace`/`block_insert_after`/`str_replace`/`append`/`delete`) + block & revision CAS | Server-side `revision_id` + atomic local CAS ledger (`~/.config/doc-bridge/state.json`) |

---

## Why `doc-bridge`?

1. **Zero dependencies, instant startup**: One static Go binary (~5ms startup) replaces heavy multi-runtime plugins.
2. **90%+ smaller MCP context**: Instead of loading SiYuan's 31 built-in tools (~15K+ tokens) plus dozens of Feishu tools, `doc-bridge mcp` exposes **8 unified multi-backend tools (~1.3K tokens total)** covering both SiYuan and Feishu.
3. **CAS (Compare-And-Swap) prevents clobbering human edits**:
   - **Mode A (`push` / `doc_sync`)** checks the live remote canonical content SHA-256 (and `revision_id` on Feishu) against the last synced baseline before writing.
   - If the remote doc was edited in SiYuan or Feishu, Mode A **refuses to overwrite (exit code `2`)** and returns a **unified diff + block IDs** so you or your agent can switch cleanly to **Mode B (`doc_patch`)** and merge incrementally without losing edits or breaking backlinks.

```mermaid
flowchart TD
    A["Local Markdown"] --> B{"Remote doc exists?"}
    B -- No --> C["Create doc (+ upload assets on SiYuan)"]
    C --> D["Read back canonical MD & stamp CAS v1"]
    B -- Yes --> E["Compare live remote SHA-256 (+ revision_id) vs CAS baseline"]
    E -- "Untracked" --> F["Refuse overwrite (untracked)<br/>Use --adopt or Mode B"]
    E -- "Drifted" --> G["Refuse overwrite (conflict + unified diff + block IDs)<br/>Switch to Mode B doc_patch + rebase_cas"]
    E -- "Match & local unchanged" --> H["No-op (unchanged)"]
    E -- "Match & local changed" --> I["In-place update preserving doc_id<br/>Restamp CAS v+1"]
```

---

## Architecture

```text
cmd/doc-bridge/main.go          Single static binary entrypoint (CLI + `mcp`)
internal/
├── cas/
│   ├── cas.go                  Canonicalization, SHA-256, frontmatter, LCS unified diff, CAS evaluator
│   └── ledger.go               Atomic JSON state ledger (for Feishu revision_id + SHA-256 CAS)
├── backend/
│   ├── backend.go              Unified Mode A + Mode B Backend interface
│   └── registry.go             Backend factory registry (`siyuan`, `feishu`/`lark`)
├── siyuan/                     Zero-dep HTTP Kernel client + CAS sync + block patch
├── feishu/                     lark-cli runner + dual-CAS sync + XML/Markdown block patch
├── cli/                        Unified CLI (`doc-bridge [--backend siyuan|feishu] ...`)
└── mcp/                        Ultra-slim 8-tool Stdio MCP server (JSON-RPC 2.0)
skills/doc-bridge/SKILL.md      Drop-in Agent Skill (AGY / Claude Code / Codex / Cursor)
```

---

## Quick Start

### Build & Install

```bash
git clone https://github.com/NolanHo/doc-bridge.git
cd doc-bridge
make install   # installs static binary to ~/.local/bin/doc-bridge
```

### CLI Examples

```bash
# 1. SiYuan Note
export SIYUAN_API_URL="http://127.0.0.1:6806"   # or SSH tunnel e.g. http://127.0.0.1:16806
doc-bridge status
doc-bridge containers
doc-bridge list --container "Inbox" --depth 2
doc-bridge push ./notes/design.md --container "Inbox" --target-path "/Sync/Design"
doc-bridge pull <doc_id> --out ./notes/pulled.md --download-assets --track --with-frontmatter
doc-bridge outline <doc_id>
doc-bridge patch update <block_id> --expected-sha <sha256> --markdown "Updated text." --rebase-cas

# 2. Feishu / Lark Docs (requires authenticated `lark-cli`)
doc-bridge --backend feishu status
doc-bridge --backend feishu containers
doc-bridge --backend feishu list --container my_library --depth 2   # personal Wiki library index
doc-bridge --backend feishu list --container drive --depth 2        # personal Drive folder/file index
doc-bridge --backend feishu push ./notes/design.md --container my_library --target-path "Design Doc"
doc-bridge --backend feishu pull "https://xxx.feishu.cn/docx/<id>" --out ./notes/feishu.md --download-assets --track --with-frontmatter
doc-bridge --backend feishu outline <doc_id>
doc-bridge --backend feishu patch str_replace --doc-id <doc_id> --pattern "old" --markdown "new" --rebase-cas
```

### Slim 8-Tool MCP Server (`doc-bridge mcp`)

Add to your MCP config (Antigravity `~/.gemini/config/mcp_config.json`, Claude Desktop, Codex, Cursor, etc.):

```json
{
  "mcpServers": {
    "doc-bridge": {
      "command": "doc-bridge",
      "args": ["mcp"],
      "env": {
        "SIYUAN_API_URL": "http://127.0.0.1:6806",
        "SIYUAN_API_TOKEN": ""
      }
    }
  }
}
```

Tools exposed (each takes `backend: "siyuan" | "feishu"`):
`doc_search`, `doc_outline`, `doc_read`, `doc_patch`, `doc_sync`, `doc_pull`, `doc_attrs`, `doc_sql`.

### Agent Skill

Symlink or copy `skills/doc-bridge/` into your agent's skills directory (e.g. `~/.agents/skills/doc-bridge`).

---

## Testing

```bash
# Offline unit tests (CAS, SiYuan httptest mock, Feishu mock runner, MCP JSON-RPC)
go test -v ./...

# Live SiYuan E2E (creates isolated temp doc + asset and cleans up in defer)
SIYUAN_API_URL=http://127.0.0.1:6806 SIYUAN_TEST_NOTEBOOK="Inbox" \
  go test -v -count=1 -run TestLiveSiYuanE2E ./internal/siyuan

# Live Feishu E2E (creates isolated temp doc in my_library and deletes it in defer)
FEISHU_LIVE_E2E=1 go test -v -count=1 -run TestLiveFeishuE2E ./internal/feishu
```

## License

MIT
