package cas

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFrontmatterAndStripExportedTitle(t *testing.T) {
	raw := "---\ntitle: Demo Doc\ntags: [ai, notes]\n---\n\nHello world\n"
	fm, body := SplitFrontmatter(raw)
	if fm.Title != "Demo Doc" {
		t.Fatalf("expected title Demo Doc, got %q", fm.Title)
	}
	if len(fm.Tags) != 2 || fm.Tags[0] != "ai" || fm.Tags[1] != "notes" {
		t.Fatalf("unexpected tags: %#v", fm.Tags)
	}
	if strings.TrimSpace(body) != "Hello world" {
		t.Fatalf("unexpected body: %q", body)
	}

	exported := "---\ntitle: Demo Doc\nlastmod: 2026-12-27T19:00:00+08:00\ntags:\n  - 'ai'\n---\n\n# Demo Doc\n\nBody text\n"
	got := strings.TrimSpace(StripExportedTitle(exported, "Demo Doc"))
	if got != "Body text" {
		t.Fatalf("expected 'Body text', got %q", got)
	}
}

func TestEvaluateCASAndRevision(t *testing.T) {
	r0 := Evaluate("", 0, 0, "Hello\n", 1, "Hello\n", "feishu")
	if r0.State != StateUntracked {
		t.Fatalf("expected untracked, got %s", r0.State)
	}

	sha := SHA256Text("Hello\n")
	r1 := Evaluate(sha, 3, 1, "Hello\r\n", 3, "Hello\n", "feishu")
	if r1.State != StateMatch {
		t.Fatalf("expected match, got %s", r1.State)
	}

	// Same SHA but revision drifted -> must detect conflict!
	rRev := Evaluate(sha, 3, 1, "Hello\n", 4, "Local v2\n", "feishu")
	if rRev.State != StateConflict {
		t.Fatalf("expected conflict on revision drift, got %s", rRev.State)
	}

	// Content drifted -> conflict with unified diff
	r2 := Evaluate(sha, 3, 1, "Remote human edit\n", 4, "Local v2\n", "feishu")
	if r2.State != StateConflict {
		t.Fatalf("expected conflict, got %s", r2.State)
	}
	if !strings.Contains(r2.Diff, "-Remote human edit") || !strings.Contains(r2.Diff, "+Local v2") {
		t.Fatalf("expected unified diff markers, got:\n%s", r2.Diff)
	}
}

func TestLedgerPersistence(t *testing.T) {
	dir := t.TempDir()
	ledger := NewLedger(filepath.Join(dir, "state.json"))

	entry := LedgerEntry{
		Backend:      "feishu",
		SourceKey:    "docs:design.md",
		DocID:        "doxcn123",
		BaseSHA256:   "abc123",
		LocalSHA256:  "def456",
		BaseRevision: 2,
		Version:      1,
	}
	if err := ledger.Put(entry); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	got, ok, err := ledger.FindBySource("feishu", "docs:design.md")
	if err != nil || !ok || got.DocID != "doxcn123" || got.BaseRevision != 2 {
		t.Fatalf("FindBySource mismatch: got=%+v ok=%v err=%v", got, ok, err)
	}

	if err := ledger.Delete("feishu", "doxcn123"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	_, ok, _ = ledger.GetByDocID("feishu", "doxcn123")
	if ok {
		t.Fatal("expected deleted entry to be gone")
	}
}
