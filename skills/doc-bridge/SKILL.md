---
name: doc-bridge
description: >-
  CAS-safe Markdown sync (Mode A) and surgical block-level patching (Mode B) for SiYuan Note
  and Feishu/Lark Docs via the single-binary Go doc-bridge MCP / CLI.
  Use when the user asks to sync local Markdown to SiYuan or Feishu, read/search/edit SiYuan
  or Feishu notes with CAS conflict protection, resolve a sync conflict, or export a remote doc to Markdown.
---

# doc-bridge (SiYuan + Feishu/Lark · Mode A Full CAS Sync + Mode B Surgical Patch)

Every tool accepts `"backend": "siyuan"` (default) or `"backend": "feishu"`.

Choose the mode by **who owns the document (SSOT)**:

| Mode | When to use | Primary Tool / CLI |
| :--- | :--- | :--- |
| **Mode A: Full CAS Sync** | Local Markdown is the SSOT (push local `.md` → SiYuan/Feishu) | `doc_sync` / `doc-bridge push` |
| **Reverse Pull** | Pull a SiYuan/Feishu doc (or URL) into local Markdown (with reverse CAS, asset download, `--track`) | `doc_pull` / `doc-bridge pull` |
| **Index / Browse** | Inspect file/doc name trees (Feishu `my_library` / `drive` / Wiki, SiYuan notebooks) | `doc_search(kind="index")` / `doc-bridge list` |
| **Mode B: Incremental Patch** | Remote platform is the primary editor, OR Mode A returned `conflict` / `untracked` | `doc_outline` → `doc_read` → `doc_patch` |

---

## Mode A: CAS-Safe Full Sync (Markdown → SiYuan / Feishu)

1. Run `doc_sync` (or `doc-bridge --backend <siyuan|feishu> push <file.md> --container <id|name> --target-path <path|title>`).
2. Check returned `status`:
   - `created` / `updated` / `unchanged`: Done. `doc_id` is preserved in-place (SiYuan also auto-uploads local images; Feishu guards writes with server-side `revision_id` + local CAS ledger SHA-256).
   - `conflict` (remote doc was edited after last sync): **NEVER pass `force=true` without explicit user approval.** Inspect the returned `diff` and `blocks`, then switch to **Mode B** to merge changes surgically without losing remote human edits.
   - `untracked` (target doc exists without a CAS baseline): **NEVER overwrite blindly.** Ask whether to `adopt=true` (record baseline without modifying content) or edit via **Mode B**.

---

## Mode B: Surgical Incremental Patch (Zero Blind Full-Doc Edits)

Follow this 4-step sequence:

1. **Locate**: Call `doc_outline(backend, doc_id)` to get headings, top-level block IDs, `revision_id`, and CAS state.
2. **Read**: Call `doc_read(backend, id, mode="raw")` on only the target block(s) (on Feishu, pass `id="<doc_id>#<block_id>"`). Record `sha256` and `revision_id`.
3. **Patch with CAS**: Call `doc_patch`:
   - Pass `expected_block_sha256` (and `expected_revision_id` on Feishu) so stale overwrites abort cleanly.
   - Supported actions: `update`, `insert_after`, `append`, `delete`, plus `insert_before`/`prepend` (SiYuan) and `str_replace` (Feishu).
   - When finishing a conflict merge on a Mode A–tracked doc, pass `rebase_cas=true` (and mirror merged text back to local `.md` if local is SSOT).
4. **Verify**: Confirm `status == "ok"` and re-read the modified block if non-trivial.

---

## Safety & Health Check

- Never delete existing user documents unless explicitly instructed.
- Verify backend connectivity anytime via `doc-bridge --backend siyuan status` or `doc-bridge --backend feishu status`.
