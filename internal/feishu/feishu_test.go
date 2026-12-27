package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NolanHo/doc-bridge/internal/backend"
	"github.com/NolanHo/doc-bridge/internal/cas"
)

type fakeLarkRunner struct {
	docID    string
	title    string
	revision int
	markdown string
	blocks   []struct{ id, tag, text string }
}

func (f *fakeLarkRunner) Run(_ context.Context, stdin string, args ...string) ([]byte, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("bad args: %v", args)
	}
	flagVal := func(name string) string {
		for i := 0; i < len(args)-1; i++ {
			if args[i] == name {
				return args[i+1]
			}
		}
		return ""
	}
	switch args[0] + " " + args[1] {
	case "auth status":
		return json.Marshal(map[string]any{
			"brand": "feishu", "tokenType": "DPoP", "identity": "user",
			"identities": map[string]any{"user": map[string]any{"available": true, "userName": "tester", "tokenStatus": "valid"}},
		})
	case "docs +create":
		f.docID = "doxcnMock001"
		f.title = flagVal("--title")
		f.revision = 1
		f.setMarkdown(stdin)
		return json.Marshal(map[string]any{
			"ok": true,
			"data": map[string]any{
				"document": map[string]any{"document_id": f.docID, "revision_id": f.revision, "url": "https://feishu.cn/docx/" + f.docID},
			},
		})
	case "docs +fetch":
		format := flagVal("--doc-format")
		if format == "xml" {
			var sb strings.Builder
			sb.WriteString("<title>" + f.title + "</title>")
			startID := flagVal("--start-block-id")
			for _, b := range f.blocks {
				if startID != "" && b.id != startID {
					continue
				}
				sb.WriteString(fmt.Sprintf(`<%s id="%s">%s</%s>`, b.tag, b.id, b.text, b.tag))
			}
			return json.Marshal(map[string]any{
				"ok": true,
				"data": map[string]any{
					"document": map[string]any{"document_id": f.docID, "revision_id": f.revision, "title": f.title, "content": sb.String()},
				},
			})
		}
		return json.Marshal(map[string]any{
			"ok": true,
			"data": map[string]any{
				"document": map[string]any{"document_id": f.docID, "revision_id": f.revision, "title": f.title, "content": "# " + f.title + "\n\n" + f.markdown},
			},
		})
	case "docs +update":
		cmd := flagVal("--command")
		f.revision++
		switch cmd {
		case "overwrite":
			f.setMarkdown(stdin)
		case "block_replace":
			bid := flagVal("--block-id")
			for i := range f.blocks {
				if f.blocks[i].id == bid {
					f.blocks[i].text = strings.TrimSpace(stdin)
				}
			}
			f.rebuildMD()
		case "str_replace":
			pat := flagVal("--pattern")
			for i := range f.blocks {
				f.blocks[i].text = strings.ReplaceAll(f.blocks[i].text, pat, stdin)
			}
			f.rebuildMD()
		case "append":
			f.blocks = append(f.blocks, struct{ id, tag, text string }{fmt.Sprintf("blk%d", len(f.blocks)+1), "p", strings.TrimSpace(stdin)})
			f.rebuildMD()
		}
		return json.Marshal(map[string]any{
			"ok": true,
			"data": map[string]any{
				"result":               "success",
				"updated_blocks_count": 1,
				"document":             map[string]any{"revision_id": f.revision},
			},
		})
	case "wiki +node-list":
		return json.Marshal(map[string]any{
			"ok": true,
			"data": map[string]any{
				"has_more": false,
				"nodes": []map[string]any{
					{"space_id": "sp1", "node_token": "nd1", "obj_token": f.docID, "obj_type": "docx", "title": f.title, "has_child": false},
				},
			},
		})
	case "drive files":
		return json.Marshal(map[string]any{
			"ok": true,
			"data": map[string]any{
				"has_more": false,
				"files": []map[string]any{
					{"token": "fld1", "name": "01 Notes", "type": "folder", "url": "https://feishu.cn/drive/folder/fld1"},
				},
			},
		})
	case "docs +media-download":
		outPath := flagVal("--output")
		tok := flagVal("--token")
		if strings.Contains(outPath, "protected-dir") {
			return nil, fmt.Errorf(`lark-cli docs +media-download failed: unsafe output path: "%s" is protected by the built-in denylist`, outPath)
		}
		saved := outPath + ".png"
		if err := os.WriteFile(saved, []byte("\x89PNG-"+tok), 0o644); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"ok":   true,
			"data": map[string]any{"file_path": saved},
		})
	}
	return nil, fmt.Errorf("unexpected lark-cli call: %v", args)
}

func (f *fakeLarkRunner) setMarkdown(md string) {
	f.blocks = nil
	idx := 0
	for _, para := range strings.Split(strings.TrimSpace(md), "\n\n") {
		p := strings.TrimSpace(para)
		if p == "" {
			continue
		}
		idx++
		tag := "p"
		if strings.HasPrefix(p, "## ") {
			tag = "h2"
			p = strings.TrimPrefix(p, "## ")
		}
		f.blocks = append(f.blocks, struct{ id, tag, text string }{fmt.Sprintf("blk%d", idx), tag, p})
	}
	f.rebuildMD()
}

func (f *fakeLarkRunner) rebuildMD() {
	var parts []string
	for _, b := range f.blocks {
		if b.tag == "h2" {
			parts = append(parts, "## "+b.text)
		} else {
			parts = append(parts, b.text)
		}
	}
	f.markdown = strings.Join(parts, "\n\n") + "\n"
}

func TestFeishuOfflineCASAndPatch(t *testing.T) {
	runner := &fakeLarkRunner{}
	dir := t.TempDir()
	ledger := cas.NewLedger(filepath.Join(dir, "state.json"))
	b := NewBackendWithDeps(&Client{Runner: runner, Identity: "user"}, ledger)
	ctx := context.Background()

	md := filepath.Join(dir, "spec.md")
	_ = os.WriteFile(md, []byte("---\ntitle: Feishu CAS Demo\n---\n\n## Goal\n\nInitial text.\n"), 0o600)

	// 1. Create -> CAS v1
	r1, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "my_library"})
	if err != nil || r1.Status != "created" || r1.Version != 1 || r1.RevisionID != 1 {
		t.Fatalf("r1 unexpected: %+v err=%v", r1, err)
	}

	// 2. Unchanged fast-path
	r2, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "my_library"})
	if err != nil || r2.Status != "unchanged" {
		t.Fatalf("r2 unexpected: %+v err=%v", r2, err)
	}

	// 3. Clean local edit -> CAS match -> overwrite preserving doc_id
	_ = os.WriteFile(md, []byte("## Goal\n\nUpdated text v2.\n"), 0o600)
	r3, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "my_library"})
	if err != nil || r3.Status != "updated" || r3.DocID != r1.DocID || r3.Version != 2 || r3.RevisionID != 2 {
		t.Fatalf("r3 unexpected: %+v err=%v", r3, err)
	}

	// 4. Simulate human edit directly in Feishu web UI -> revision bumps & content changes -> CAS MUST block!
	runner.revision = 3
	runner.blocks[1].text = "Human edited directly in Feishu!"
	runner.rebuildMD()
	_ = os.WriteFile(md, []byte("## Goal\n\nLocal v3 overwrite attempt.\n"), 0o600)
	r4, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "my_library"})
	if err != nil || r4.Status != "conflict" || !strings.Contains(r4.Diff, "Human edited directly in Feishu!") {
		t.Fatalf("r4 expected CAS conflict, got %+v err=%v", r4, err)
	}

	// 5. Mode B outline + block-level CAS mismatch rejected + valid patch + rebase_cas
	out, err := b.Outline(ctx, r1.DocID, 20)
	if err != nil || len(out.Headings) != 1 || len(out.Children) != 2 {
		t.Fatalf("outline unexpected: %+v err=%v", out, err)
	}
	stale, err := b.Patch(ctx, backend.PatchRequest{
		Action: "update", DocID: r1.DocID, TargetID: "blk2", Markdown: "bad", ExpectedBlockSHA256: "wrong",
	})
	if err != nil || stale.Status != "conflict" {
		t.Fatalf("expected block CAS conflict, got %+v err=%v", stale, err)
	}
	blkRead, err := b.Read(ctx, r1.DocID+"#blk2", "xml")
	if err != nil {
		t.Fatalf("read block failed: %v", err)
	}
	ok, err := b.Patch(ctx, backend.PatchRequest{
		Action: "update", DocID: r1.DocID, TargetID: "blk2", Markdown: "Merged Feishu + Local v3.",
		ExpectedBlockSHA256: blkRead.SHA256, ExpectedRevisionID: runner.revision, RebaseCAS: true,
	})
	if err != nil || ok.Status != "ok" || ok.CASRebased == nil || ok.CASRebased.Version != 3 {
		t.Fatalf("expected ok patch + rebase v3, got %+v err=%v", ok, err)
	}

	// 6. Mode A resumes cleanly after rebase
	_ = os.WriteFile(md, []byte("## Goal\n\nFinal converged v4.\n"), 0o600)
	r6, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "my_library"})
	if err != nil || r6.Status != "updated" || r6.Version != 4 {
		t.Fatalf("r6 unexpected: %+v err=%v", r6, err)
	}

	// 7. Index listing (my_library & drive) + Reverse Pull with Reverse CAS
	idxWiki, err := b.ListDocs(ctx, backend.ListRequest{Container: "my_library", Depth: 1})
	if err != nil || idxWiki.Total != 1 || idxWiki.Items[0].Name != "Feishu CAS Demo" {
		t.Fatalf("my_library list unexpected: %+v err=%v", idxWiki, err)
	}
	idxDrive, err := b.ListDocs(ctx, backend.ListRequest{Container: "drive", Depth: 1})
	if err != nil || idxDrive.Total != 1 || idxDrive.Items[0].Type != "folder" {
		t.Fatalf("drive list unexpected: %+v err=%v", idxDrive, err)
	}

	pulled := filepath.Join(dir, "feishu-pulled.md")
	pr1, err := b.PullMarkdown(ctx, backend.PullRequest{
		DocID: r1.DocID, OutPath: pulled, Track: true, WithFrontmatter: true,
	})
	if err != nil || pr1.Status != "pulled" || !pr1.Tracked {
		t.Fatalf("feishu reverse pull failed: %+v err=%v", pr1, err)
	}
	_ = os.WriteFile(pulled, []byte("## Goal\n\nLocal edit on pulled Feishu doc.\n"), 0o600)
	pr2, err := b.PullMarkdown(ctx, backend.PullRequest{DocID: r1.DocID, OutPath: pulled})
	if err != nil || pr2.Status != "conflict" {
		t.Fatalf("expected feishu reverse CAS conflict, got %+v err=%v", pr2, err)
	}
	rBack, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: pulled, DocID: r1.DocID})
	if err != nil || rBack.Status != "updated" {
		t.Fatalf("feishu push back after tracked pull failed: %+v err=%v", rBack, err)
	}
}

func TestFeishuPullMediaURLsWhiteboardAndDenylistFallback(t *testing.T) {
	runner := &fakeLarkRunner{
		docID:    "doxcnMedia01",
		title:    "Media Demo",
		revision: 1,
		markdown: "![alt with [nested] brackets](https://feishu.cn/file/ImgTok01)\n\n" +
			"![dup](https://example.feishu.cn/file/ImgTok01)\n\n" +
			"<whiteboard token=\"WbTok01\"></whiteboard>\n",
	}
	dir := t.TempDir()
	protectedDir := filepath.Join(dir, "protected-dir")
	ledger := cas.NewLedger(filepath.Join(dir, "state.json"))
	b := NewBackendWithDeps(&Client{Runner: runner, Identity: "user"}, ledger)
	ctx := context.Background()

	outMD := filepath.Join(protectedDir, "note.md")
	res, err := b.PullMarkdown(ctx, backend.PullRequest{
		DocID:          runner.docID,
		OutPath:        outMD,
		DownloadAssets: true,
	})
	if err != nil {
		t.Fatalf("pull with media failed: %v", err)
	}
	if len(res.DownloadedAssets) != 2 {
		t.Fatalf("expected 2 deduplicated assets (1 img + 1 wb), got %d: %+v", len(res.DownloadedAssets), res.DownloadedAssets)
	}
	raw, err := os.ReadFile(outMD)
	if err != nil {
		t.Fatalf("read pulled md: %v", err)
	}
	text := string(raw)
	if strings.Contains(text, "</whiteboard>") {
		t.Fatalf("stray </whiteboard> closing tag remained: %s", text)
	}
	if strings.Contains(text, "feishu.cn/file/") {
		t.Fatalf("unrewritten feishu file URL remained: %s", text)
	}
	if !strings.Contains(text, "![alt with [nested] brackets](assets/ImgTok01.png)") {
		t.Fatalf("expected rewritten markdown image preserving nested brackets, got: %s", text)
	}
	if !strings.Contains(text, "![whiteboard](assets/WbTok01.png)") {
		t.Fatalf("expected rewritten whiteboard image, got: %s", text)
	}
	if _, err := os.Stat(filepath.Join(protectedDir, "assets", "ImgTok01.png")); err != nil {
		t.Fatalf("expected denylist fallback to copy ImgTok01.png into protectedDir/assets: %v", err)
	}
}

func TestLiveFeishuE2E(t *testing.T) {
	if os.Getenv("FEISHU_LIVE_E2E") != "1" {
		t.Skip("set FEISHU_LIVE_E2E=1 to run live Feishu Docx E2E test")
	}
	ctx := context.Background()
	dir := t.TempDir()
	ledger := cas.NewLedger(filepath.Join(dir, "feishu-e2e-state.json"))
	b := NewBackendWithDeps(NewClient(), ledger)

	tag := cas.SHA256Text(t.Name() + fmt.Sprint(os.Getpid()))[:8]
	title := "__doc_bridge_go_e2e_" + tag
	var createdDocID string

	defer func() {
		if createdDocID != "" {
			if err := b.Client.DeleteDoc(ctx, createdDocID); err != nil {
				t.Logf("cleanup delete %s warning: %v", createdDocID, err)
			}
		}
	}()

	mdPath := filepath.Join(dir, "feishu-demo.md")
	_ = os.WriteFile(mdPath, []byte("## Section One\n\nInitial Feishu paragraph.\n"), 0o600)

	// 1. Mode A: Create in my_library -> CAS v1
	r1, err := b.SyncMarkdown(ctx, backend.SyncRequest{
		FilePath: mdPath, Container: "my_library", TargetPath: title, SourceKey: "e2e:feishu/" + tag,
	})
	if err != nil || r1.Status != "created" || r1.DocID == "" || r1.Version != 1 {
		t.Fatalf("step 1 Feishu create failed: %+v err=%v", r1, err)
	}
	createdDocID = r1.DocID

	// 2. Mode A: Unchanged fast-path
	r2, err := b.SyncMarkdown(ctx, backend.SyncRequest{
		FilePath: mdPath, Container: "my_library", TargetPath: title, SourceKey: "e2e:feishu/" + tag,
	})
	if err != nil || r2.Status != "unchanged" {
		t.Fatalf("step 2 Feishu unchanged failed: %+v err=%v", r2, err)
	}

	// 3. Mode A: Clean local edit -> CAS match -> in-place update v2
	_ = os.WriteFile(mdPath, []byte("## Section One\n\nUpdated Feishu paragraph v2.\n"), 0o600)
	r3, err := b.SyncMarkdown(ctx, backend.SyncRequest{
		FilePath: mdPath, Container: "my_library", TargetPath: title, SourceKey: "e2e:feishu/" + tag,
	})
	if err != nil || r3.Status != "updated" || r3.DocID != createdDocID || r3.Version != 2 {
		t.Fatalf("step 3 Feishu update failed: %+v err=%v", r3, err)
	}

	// 4. Simulate human edit directly in Feishu -> Mode A MUST block with CAS conflict!
	if _, err := b.Client.UpdateDoc(ctx, createdDocID, UpdateDocOptions{
		Command: "str_replace", DocFormat: "markdown",
		Pattern: "Updated Feishu paragraph v2.", Content: "Human edited directly in Feishu!",
	}); err != nil {
		t.Fatalf("simulate Feishu human edit failed: %v", err)
	}
	_ = os.WriteFile(mdPath, []byte("## Section One\n\nLocal v3 must be blocked by CAS.\n"), 0o600)
	r4, err := b.SyncMarkdown(ctx, backend.SyncRequest{
		FilePath: mdPath, Container: "my_library", TargetPath: title, SourceKey: "e2e:feishu/" + tag,
	})
	if err != nil || r4.Status != "conflict" || !strings.Contains(r4.Diff, "Human edited directly in Feishu!") {
		t.Fatalf("step 4 expected Feishu CAS conflict, got %+v err=%v", r4, err)
	}

	// 5. Mode B: Outline + surgical str_replace & append + rebase_cas -> v3/v4
	out, err := b.Outline(ctx, createdDocID, 30)
	if err != nil || out.RevisionID <= 0 {
		t.Fatalf("step 5 Feishu outline failed: %+v err=%v", out, err)
	}
	p1, err := b.Patch(ctx, backend.PatchRequest{
		Action: "str_replace", DocID: createdDocID,
		Pattern: "Human edited directly in Feishu!", Markdown: "Merged Feishu: Human + Local v3.",
		RebaseCAS: true,
	})
	if err != nil || p1.Status != "ok" || p1.CASRebased == nil || p1.CASRebased.Version != 3 {
		t.Fatalf("step 5 Feishu str_replace failed: %+v err=%v", p1, err)
	}
	p2, err := b.Patch(ctx, backend.PatchRequest{
		Action: "append", DocID: createdDocID,
		Markdown: "Appended via Go doc-bridge Mode B.",
		RebaseCAS: true,
	})
	if err != nil || p2.Status != "ok" || p2.CASRebased == nil || p2.CASRebased.Version != 4 {
		t.Fatalf("step 5 Feishu append failed: %+v err=%v", p2, err)
	}

	// 6. Live Index listing (my_library + drive) & Reverse Pull with --track + Reverse CAS conflict
	libIdx, err := b.ListDocs(ctx, backend.ListRequest{Container: "my_library", Depth: 1, Limit: 10})
	if err != nil || libIdx.Total == 0 {
		t.Fatalf("step 6 Feishu my_library index failed: %+v err=%v", libIdx, err)
	}
	drvIdx, err := b.ListDocs(ctx, backend.ListRequest{Container: "drive", Depth: 1, Limit: 10})
	if err != nil || drvIdx.Total == 0 {
		t.Fatalf("step 6 Feishu drive index failed: %+v err=%v", drvIdx, err)
	}

	pulled := filepath.Join(dir, "live-feishu-pulled.md")
	pr, err := b.PullMarkdown(ctx, backend.PullRequest{
		DocID: createdDocID, OutPath: pulled, Track: true, WithFrontmatter: true,
	})
	if err != nil || pr.Status != "pulled" || !pr.Tracked {
		t.Fatalf("step 6 live Feishu reverse pull failed: %+v err=%v", pr, err)
	}
	_ = os.WriteFile(pulled, []byte("## Section One\n\nUnsynced local edit.\n"), 0o600)
	prConflict, err := b.PullMarkdown(ctx, backend.PullRequest{DocID: createdDocID, OutPath: pulled})
	if err != nil || prConflict.Status != "conflict" {
		t.Fatalf("step 6 expected live Feishu reverse CAS conflict, got %+v err=%v", prConflict, err)
	}
}
