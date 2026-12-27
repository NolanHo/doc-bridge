package siyuan

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/NolanHo/doc-bridge/internal/backend"
	"github.com/NolanHo/doc-bridge/internal/cas"
)

type fakeKernel struct {
	mu      sync.Mutex
	seq     int
	docs    map[string]*fakeDoc
	blocks  map[string]*fakeBlock
	attrs   map[string]map[string]string
	uploads []string
}

type fakeDoc struct {
	ID       string
	Notebook string
	HPath    string
	Title    string
	Children []string
}

type fakeBlock struct {
	ID       string
	RootID   string
	Kramdown string
}

func newFakeKernel() *fakeKernel {
	return &fakeKernel{
		docs:   map[string]*fakeDoc{},
		blocks: map[string]*fakeBlock{},
		attrs:  map[string]map[string]string{},
	}
}

func (f *fakeKernel) nextID(tag string) string {
	f.seq++
	return fmt.Sprintf("202612270000%02d-%s", f.seq, tag)
}

func (f *fakeKernel) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		writeOK := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "", "data": data})
		}

		if r.URL.Path == "/api/file/getFile" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = w.Write([]byte("\x89PNGdownloaded-bytes"))
			return
		}

		if r.URL.Path == "/api/asset/upload" {
			_ = r.ParseMultipartForm(10 << 20)
			files := r.MultipartForm.File["file[]"]
			name := "asset.bin"
			if len(files) > 0 {
				name = files[0].Filename
			}
			f.uploads = append(f.uploads, name)
			writeOK(map[string]any{"succMap": map[string]string{name: "assets/up-" + name}})
			return
		}

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		str := func(k string) string {
			v, _ := body[k].(string)
			return v
		}

		switch r.URL.Path {
		case "/api/system/version":
			writeOK("3.8.11")
		case "/api/notebook/lsNotebooks":
			writeOK(map[string]any{"notebooks": []Notebook{{ID: "nb-1", Name: "Inbox"}}})
		case "/api/query/sql":
			stmt := str("stmt")
			var rows []map[string]any
			if strings.Contains(stmt, cas.AttrSource) {
				for id, am := range f.attrs {
					if src := am[cas.AttrSource]; src != "" && strings.Contains(stmt, "'"+src+"'") {
						rows = append(rows, map[string]any{"id": id})
					}
				}
			}
			writeOK(rows)
		case "/api/filetree/getIDsByHPath":
			var ids []string
			for _, d := range f.docs {
				if d.Notebook == str("notebook") && d.HPath == str("path") {
					ids = append(ids, d.ID)
				}
			}
			writeOK(ids)
		case "/api/filetree/getHPathByID":
			writeOK(f.docs[str("id")].HPath)
		case "/api/filetree/createDocWithMd":
			id := f.nextID("doc")
			hp := str("path")
			parts := strings.Split(strings.TrimRight(hp, "/"), "/")
			f.docs[id] = &fakeDoc{ID: id, Notebook: str("notebook"), HPath: hp, Title: parts[len(parts)-1]}
			f.attrs[id] = map[string]string{}
			f.appendParas(id, str("markdown"))
			writeOK(id)
		case "/api/export/exportMdContent":
			d := f.docs[str("id")]
			var segs []string
			for _, cid := range d.Children {
				segs = append(segs, f.blocks[cid].Kramdown)
			}
			// Include volatile YAML frontmatter to ensure StripExportedTitle handles it cleanly.
			content := fmt.Sprintf("---\ntitle: %s\nlastmod: 2026-12-27T19:00:00+08:00\n---\n\n# %s\n\n%s\n", d.Title, d.Title, strings.Join(segs, "\n\n"))
			writeOK(map[string]any{"hPath": d.HPath, "content": content})
		case "/api/block/getChildBlocks":
			d := f.docs[str("id")]
			var out []ChildBlock
			for _, cid := range d.Children {
				out = append(out, ChildBlock{ID: cid, Type: "p", Content: f.blocks[cid].Kramdown})
			}
			writeOK(out)
		case "/api/outline/getDocOutline":
			writeOK([]OutlineNode{})
		case "/api/block/getBlockKramdown":
			blk := f.blocks[str("id")]
			writeOK(BlockKramdown{ID: blk.ID, Kramdown: blk.Kramdown})
		case "/api/block/getBlockInfo":
			blk := f.blocks[str("id")]
			writeOK(BlockInfo{RootID: blk.RootID})
		case "/api/block/appendBlock":
			ids := f.appendParas(str("parentID"), str("data"))
			writeOK(makeTx(ids))
		case "/api/block/updateBlock":
			id := str("id")
			f.blocks[id].Kramdown = str("data")
			writeOK(makeTx([]string{id}))
		case "/api/block/insertBlock":
			prev := str("previousID")
			rootID := f.blocks[prev].RootID
			bid := f.nextID("blk")
			f.blocks[bid] = &fakeBlock{ID: bid, RootID: rootID, Kramdown: str("data")}
			f.attrs[bid] = map[string]string{}
			d := f.docs[rootID]
			for i, cid := range d.Children {
				if cid == prev {
					d.Children = append(d.Children[:i+1], append([]string{bid}, d.Children[i+1:]...)...)
					break
				}
			}
			writeOK(makeTx([]string{bid}))
		case "/api/block/deleteBlock":
			id := str("id")
			rootID := f.blocks[id].RootID
			d := f.docs[rootID]
			for i, cid := range d.Children {
				if cid == id {
					d.Children = append(d.Children[:i], d.Children[i+1:]...)
					break
				}
			}
			delete(f.blocks, id)
			writeOK(nil)
		case "/api/attr/getBlockAttrs":
			m := map[string]string{}
			for k, v := range f.attrs[str("id")] {
				m[k] = v
			}
			writeOK(m)
		case "/api/attr/setBlockAttrs":
			id := str("id")
			if f.attrs[id] == nil {
				f.attrs[id] = map[string]string{}
			}
			am, _ := body["attrs"].(map[string]any)
			for k, v := range am {
				f.attrs[id][k] = fmt.Sprintf("%v", v)
			}
			writeOK(nil)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": -1, "msg": "unknown endpoint " + r.URL.Path})
		}
	})
}

func (f *fakeKernel) appendParas(docID, data string) []string {
	var ids []string
	for _, p := range strings.Split(data, "\n\n") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		bid := f.nextID("blk")
		f.blocks[bid] = &fakeBlock{ID: bid, RootID: docID, Kramdown: p}
		f.attrs[bid] = map[string]string{}
		f.docs[docID].Children = append(f.docs[docID].Children, bid)
		ids = append(ids, bid)
	}
	return ids
}

func makeTx(ids []string) []map[string]any {
	ops := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		ops = append(ops, map[string]string{"id": id})
	}
	return []map[string]any{{"doOperations": ops}}
}

func TestSiYuanOfflineCASAndPatch(t *testing.T) {
	fk := newFakeKernel()
	srv := httptest.NewServer(fk.handler())
	defer srv.Close()

	b := NewBackend(srv.URL, "")
	ctx := context.Background()
	dir := t.TempDir()

	img := filepath.Join(dir, "pic.png")
	_ = os.WriteFile(img, []byte("\x89PNGfake"), 0o600)
	md := filepath.Join(dir, "note.md")
	_ = os.WriteFile(md, []byte("---\ntags: [alpha, beta]\n---\n\nParagraph one.\n\n![pic](pic.png)\n"), 0o600)

	// 1. Create + upload asset
	r1, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "Inbox", TargetPath: "/Test/Note", SyncTags: true})
	if err != nil || r1.Status != "created" || r1.Version != 1 || len(fk.uploads) != 1 {
		t.Fatalf("r1 unexpected: %+v err=%v uploads=%v", r1, err, fk.uploads)
	}

	// 2. Unchanged no-op
	r2, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "Inbox", TargetPath: "/Test/Note"})
	if err != nil || r2.Status != "unchanged" || len(fk.uploads) != 1 {
		t.Fatalf("r2 unexpected: %+v err=%v", r2, err)
	}

	// 3. Clean local edit -> in-place update preserving doc_id, deduping asset
	_ = os.WriteFile(md, []byte("---\ntags: [alpha, beta]\n---\n\nParagraph one v2.\n\n![pic](pic.png)\n"), 0o600)
	r3, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "Inbox", TargetPath: "/Test/Note"})
	if err != nil || r3.Status != "updated" || r3.DocID != r1.DocID || r3.Version != 2 || len(fk.uploads) != 1 {
		t.Fatalf("r3 unexpected: %+v err=%v", r3, err)
	}

	// 4. Remote human edit -> CAS conflict blocks overwrite
	firstBlk := fk.docs[r1.DocID].Children[0]
	fk.blocks[firstBlk].Kramdown = "Human edited inside SiYuan!"
	_ = os.WriteFile(md, []byte("Local v3 must not clobber.\n"), 0o600)
	r4, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "Inbox", TargetPath: "/Test/Note"})
	if err != nil || r4.Status != "conflict" || !strings.Contains(r4.Diff, "Human edited inside SiYuan!") {
		t.Fatalf("r4 expected conflict with diff, got %+v err=%v", r4, err)
	}

	// 5. Mode B block-level CAS mismatch rejected, then valid CAS succeeds + rebases
	stale, err := b.Patch(ctx, backend.PatchRequest{Action: "update", TargetID: firstBlk, Markdown: "bad", ExpectedBlockSHA256: "deadbeef"})
	if err != nil || stale.Status != "conflict" {
		t.Fatalf("expected stale block CAS conflict, got %+v err=%v", stale, err)
	}
	rd, err := b.Read(ctx, firstBlk, "kramdown")
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	ok, err := b.Patch(ctx, backend.PatchRequest{
		Action: "update", TargetID: firstBlk, Markdown: "Merged text.", ExpectedBlockSHA256: rd.SHA256, RebaseCAS: true, DocID: r1.DocID,
	})
	if err != nil || ok.Status != "ok" || ok.CASRebased == nil || ok.CASRebased.Version != 3 {
		t.Fatalf("expected ok patch + rebase v3, got %+v err=%v", ok, err)
	}

	// 6. Mode A resumes cleanly after rebase
	_ = os.WriteFile(md, []byte("Converged v4.\n"), 0o600)
	r6, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: md, Container: "Inbox", TargetPath: "/Test/Note"})
	if err != nil || r6.Status != "updated" || r6.Version != 4 {
		t.Fatalf("r6 unexpected: %+v err=%v", r6, err)
	}

	// 7. Reverse Pull with --download-assets + --track + Reverse CAS protection
	pulledPath := filepath.Join(dir, "pulled.md")
	fk.blocks[fk.docs[r1.DocID].Children[0]].Kramdown = "Remote v5 text.\n\n![img](assets/up-pic.png)"
	pr1, err := b.PullMarkdown(ctx, backend.PullRequest{
		DocID: r1.DocID, OutPath: pulledPath, DownloadAssets: true, Track: true, WithFrontmatter: true,
	})
	if err != nil || pr1.Status != "pulled" || !pr1.Tracked || len(pr1.DownloadedAssets) != 1 {
		t.Fatalf("reverse pull failed: %+v err=%v", pr1, err)
	}
	pulledBytes, _ := os.ReadFile(pulledPath)
	if !strings.Contains(string(pulledBytes), "source_backend: siyuan") || !strings.Contains(string(pulledBytes), "assets/up-pic.png") {
		t.Fatalf("unexpected pulled content:\n%s", string(pulledBytes))
	}
	// Simulate local edit to pulled.md -> Reverse Pull MUST block with conflict!
	_ = os.WriteFile(pulledPath, []byte("Local unsynced edit on pulled file.\n"), 0o600)
	pr2, err := b.PullMarkdown(ctx, backend.PullRequest{DocID: r1.DocID, OutPath: pulledPath})
	if err != nil || pr2.Status != "conflict" || !strings.Contains(pr2.Diff, "-Local unsynced edit") {
		t.Fatalf("expected reverse CAS conflict, got %+v err=%v", pr2, err)
	}
	// Because we ran with Track=true, pushing pulled.md back to SiYuan works cleanly!
	rBack, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: pulledPath, Container: "Inbox", DocID: r1.DocID})
	if err != nil || rBack.Status != "updated" {
		t.Fatalf("push back after tracked pull failed: %+v err=%v", rBack, err)
	}
}

func TestSiYuanLocalAssetsDirAndNestedBrackets(t *testing.T) {
	fk := newFakeKernel()
	srv := httptest.NewServer(fk.handler())
	defer srv.Close()

	b := NewBackend(srv.URL, "")
	ctx := context.Background()
	dir := t.TempDir()

	assetsDir := filepath.Join(dir, "assets")
	_ = os.MkdirAll(assetsDir, 0o755)
	_ = os.WriteFile(filepath.Join(assetsDir, "from-feishu.png"), []byte("\x89PNGlocal-asset"), 0o600)

	md := filepath.Join(dir, "doc.md")
	content := "![图 1：input[0] -> output[1]](assets/from-feishu.png)\n\n" +
		"![already remote](assets/remote-only-2026.png)\n"
	_ = os.WriteFile(md, []byte(content), 0o600)

	r, err := b.SyncMarkdown(ctx, backend.SyncRequest{
		FilePath: md, Container: "Inbox", TargetPath: "/Test/AssetsFix",
	})
	if err != nil || r.Status != "created" {
		t.Fatalf("sync failed: %+v err=%v", r, err)
	}
	if len(fk.uploads) != 1 || fk.uploads[0] != "from-feishu.png" {
		t.Fatalf("expected local assets/from-feishu.png to upload once, got uploads=%v", fk.uploads)
	}
	_, remoteMD, err := b.readCanonicalRemoteMD(ctx, r.DocID)
	if err != nil {
		t.Fatalf("read remote md: %v", err)
	}
	if !strings.Contains(remoteMD, "![图 1：input[0] -> output[1]](assets/up-from-feishu.png)") {
		t.Fatalf("expected rewritten nested-bracket image, got: %s", remoteMD)
	}
	if !strings.Contains(remoteMD, "![already remote](assets/remote-only-2026.png)") {
		t.Fatalf("expected remote-only asset link preserved, got: %s", remoteMD)
	}
}

func TestLiveSiYuanE2E(t *testing.T) {
	apiURL := os.Getenv("SIYUAN_API_URL")
	nb := os.Getenv("SIYUAN_TEST_NOTEBOOK")
	if apiURL == "" || nb == "" {
		t.Skip("set SIYUAN_API_URL and SIYUAN_TEST_NOTEBOOK to run live SiYuan E2E")
	}
	ctx := context.Background()
	b := NewBackend(apiURL, os.Getenv("SIYUAN_API_TOKEN"))

	tag := cas.SHA256Text(t.Name() + fmt.Sprint(os.Getpid()))[:10]
	hpath := "/__doc_bridge_go_e2e__/run-" + tag
	srcKey := "e2e:go-siyuan/" + tag + ".md"
	var createdID string
	var uploadedAssets []string

	defer func() {
		if createdID != "" {
			_ = b.Client.RemoveDocByID(ctx, createdID)
			if nbID, err := b.Client.ResolveNotebookID(ctx, nb); err == nil {
				if pids, err := b.Client.GetIDsByHPath(ctx, nbID, "/__doc_bridge_go_e2e__"); err == nil {
					for _, pid := range pids {
						ch, _ := b.Client.GetChildBlocks(ctx, pid)
						nonEmpty := false
						for _, c := range ch {
							if strings.TrimSpace(c.Content) != "" {
								nonEmpty = true
							}
						}
						if !nonEmpty {
							_ = b.Client.RemoveDocByID(ctx, pid)
						}
					}
				}
			}
		}
		for _, rel := range uploadedAssets {
			_ = b.Client.RemoveFile(ctx, "/data/"+strings.TrimLeft(rel, "/"))
		}
	}()

	dir := t.TempDir()
	tinyPNG, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PchI7wAAAABJRU5ErkJggg==")
	imgPath := filepath.Join(dir, "tiny-"+tag+".png")
	_ = os.WriteFile(imgPath, tinyPNG, 0o600)
	mdPath := filepath.Join(dir, "demo.md")
	_ = os.WriteFile(mdPath, []byte(fmt.Sprintf("---\ntitle: GoE2E %s\ntags: [e2e-go]\n---\n\n## Section One\n\nInitial paragraph.\n\n![tiny](%s)\n", tag, filepath.Base(imgPath))), 0o600)

	// 1. Create
	r1, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: mdPath, Container: nb, TargetPath: hpath, SourceKey: srcKey, SyncTags: true})
	if err != nil || r1.Status != "created" || r1.Version != 1 || len(r1.UploadedAssets) != 1 {
		t.Fatalf("step 1 create failed: %+v err=%v", r1, err)
	}
	createdID = r1.DocID
	uploadedAssets = append(uploadedAssets, r1.UploadedAssets[0].Remote)

	// 2. Unchanged
	r2, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: mdPath, Container: nb, TargetPath: hpath, SourceKey: srcKey, DocID: createdID})
	if err != nil || r2.Status != "unchanged" {
		t.Fatalf("step 2 unchanged failed: %+v err=%v", r2, err)
	}

	// 3. In-place update v2
	_ = os.WriteFile(mdPath, []byte(fmt.Sprintf("## Section One\n\nUpdated paragraph v2.\n\n![tiny](%s)\n", filepath.Base(imgPath))), 0o600)
	r3, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: mdPath, Container: nb, TargetPath: hpath, SourceKey: srcKey, DocID: createdID})
	if err != nil || r3.Status != "updated" || r3.DocID != createdID || r3.Version != 2 || len(r3.UploadedAssets) != 0 {
		t.Fatalf("step 3 update failed: %+v err=%v", r3, err)
	}

	// 4. Simulate human edit -> CAS conflict
	out, err := b.Outline(ctx, createdID, 30)
	if err != nil {
		t.Fatalf("outline failed: %v", err)
	}
	var paraID string
	for _, ch := range out.Children {
		if strings.Contains(ch.Preview, "Updated paragraph v2") {
			paraID = ch.ID
			break
		}
	}
	if paraID == "" {
		t.Fatalf("could not find paragraph block in %+v", out.Children)
	}
	if _, err := b.Client.UpdateBlock(ctx, paraID, "Human edited in SiYuan live!", "markdown"); err != nil {
		t.Fatalf("human edit failed: %v", err)
	}
	_ = os.WriteFile(mdPath, []byte("## Section One\n\nLocal v3 must conflict.\n"), 0o600)
	r4, err := b.SyncMarkdown(ctx, backend.SyncRequest{FilePath: mdPath, Container: nb, TargetPath: hpath, SourceKey: srcKey, DocID: createdID})
	if err != nil || r4.Status != "conflict" || !strings.Contains(r4.Diff, "Human edited in SiYuan live!") {
		t.Fatalf("step 4 expected CAS conflict, got %+v err=%v", r4, err)
	}

	// 5. Mode B block CAS + insert_after + rebase
	rd, err := b.Read(ctx, paraID, "kramdown")
	if err != nil {
		t.Fatalf("read block failed: %v", err)
	}
	stale, err := b.Patch(ctx, backend.PatchRequest{Action: "update", TargetID: paraID, Markdown: "nope", ExpectedBlockSHA256: "000000"})
	if err != nil || stale.Status != "conflict" {
		t.Fatalf("expected stale block conflict, got %+v err=%v", stale, err)
	}
	okPatch, err := b.Patch(ctx, backend.PatchRequest{
		Action: "update", TargetID: paraID, Markdown: "Merged live: Human + Local v3.", ExpectedBlockSHA256: rd.SHA256, RebaseCAS: true, DocID: createdID,
	})
	if err != nil || okPatch.Status != "ok" || okPatch.CASRebased == nil || okPatch.CASRebased.Version != 3 {
		t.Fatalf("step 5 update patch failed: %+v err=%v", okPatch, err)
	}
	insPatch, err := b.Patch(ctx, backend.PatchRequest{
		Action: "insert_after", TargetID: paraID, Markdown: "Inserted via Go Mode B.", RebaseCAS: true, DocID: createdID,
	})
	if err != nil || insPatch.Status != "ok" || insPatch.CASRebased == nil || insPatch.CASRebased.Version != 4 {
		t.Fatalf("step 5 insert_after failed: %+v err=%v", insPatch, err)
	}

	// 6. Reverse Pull live E2E: pull -> download real PNG asset -> reverse CAS conflict on local edit
	pulledPath := filepath.Join(dir, "live-pulled.md")
	pRes, err := b.PullMarkdown(ctx, backend.PullRequest{
		DocID: createdID, OutPath: pulledPath, DownloadAssets: true, Track: true, WithFrontmatter: true,
	})
	if err != nil || pRes.Status != "pulled" || !pRes.Tracked {
		t.Fatalf("step 6 live reverse pull failed: %+v err=%v", pRes, err)
	}
	_ = os.WriteFile(pulledPath, []byte("Local unsynced edit.\n"), 0o600)
	pConflict, err := b.PullMarkdown(ctx, backend.PullRequest{DocID: createdID, OutPath: pulledPath})
	if err != nil || pConflict.Status != "conflict" {
		t.Fatalf("step 6 expected reverse CAS conflict, got %+v err=%v", pConflict, err)
	}
}
