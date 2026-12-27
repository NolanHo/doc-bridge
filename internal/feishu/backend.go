package feishu

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/NolanHo/doc-bridge/internal/backend"
	"github.com/NolanHo/doc-bridge/internal/cas"
)

var (
	// Parses DocxXML tags with block IDs: <h2 id="blk123">Heading</h2> or <p id="blk456">Text</p>
	xmlBlockRe   = regexp.MustCompile(`(?s)<([a-zA-Z0-9_-]+)\b[^>]*\bid="([^"]+)"[^>]*>(.*?)</([a-zA-Z0-9_-]+)>`)
	xmlTagStrip  = regexp.MustCompile(`<[^>]+>`)
	xmlTitleTag  = regexp.MustCompile(`(?s)<title[^>]*>(.*?)</title>`)
	mdHeadingRef = regexp.MustCompile(`(?m)^(#{1,6})\s+(.+?)\s*$`)
)

// Backend implements backend.Backend for Feishu / Lark Docs & Wiki.
// Mode A uses dual-layer CAS: Feishu `revision_id` + canonical Markdown SHA-256
// persisted in the local CAS ledger (`cas.Ledger`).
type Backend struct {
	Client *Client
	Ledger *cas.Ledger
}

func NewBackend() *Backend {
	return &Backend{
		Client: NewClient(),
		Ledger: cas.NewLedger(""),
	}
}

func NewBackendWithDeps(client *Client, ledger *cas.Ledger) *Backend {
	return &Backend{Client: client, Ledger: ledger}
}

func (b *Backend) Name() string { return "feishu" }

func (b *Backend) Status(ctx context.Context) (*backend.StatusResult, error) {
	st, err := b.Client.AuthStatus(ctx)
	if err != nil {
		return nil, err
	}
	idInfo := st.Identities[b.Client.Identity]
	return &backend.StatusResult{
		Backend: b.Name(),
		OK:      idInfo.Available,
		Version: st.Brand + "/" + st.TokenType,
		Detail: map[string]any{
			"identity":     b.Client.Identity,
			"user":         idInfo.UserName,
			"token_status": idInfo.TokenStatus,
			"ledger":       b.Ledger.Path(),
		},
	}, nil
}

func (b *Backend) ListContainers(ctx context.Context, includeClosed bool) ([]backend.Container, error) {
	spaces, err := b.Client.ListWikiSpaces(ctx)
	if err != nil {
		return nil, err
	}
	out := []backend.Container{
		{ID: "my_library", Name: "My Library (Personal Wiki Library)", Type: "wiki_personal"},
		{ID: "drive", Name: "My Space (Personal Drive Root)", Type: "drive_root"},
	}
	for _, sp := range spaces {
		out = append(out, backend.Container{
			ID:   sp.SpaceID,
			Name: sp.Name,
			Type: "wiki_space:" + sp.SpaceType,
		})
	}
	return out, nil
}

func (b *Backend) Search(ctx context.Context, req backend.SearchRequest) (*backend.SearchResult, error) {
	kind := req.Kind
	if kind == "" {
		kind = "docs"
	}
	if kind == "containers" || kind == "notebooks" || kind == "spaces" {
		ctrs, err := b.ListContainers(ctx, false)
		if err != nil {
			return nil, err
		}
		return &backend.SearchResult{Backend: b.Name(), Kind: "containers", Containers: ctrs}, nil
	}
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return nil, fmt.Errorf("query is required for kind=%s", kind)
	}
	docs, err := b.Client.SearchDocs(ctx, q, req.Limit)
	if err != nil {
		return nil, err
	}
	items := make([]backend.SearchItem, 0, len(docs))
	for _, d := range docs {
		id := firstNonEmpty(d.ObjToken, d.DocsID, d.Token)
		items = append(items, backend.SearchItem{
			ID:    id,
			Title: d.Title,
			Type:  firstNonEmpty(d.ObjType, d.DocsType),
			URL:   d.URL,
		})
	}
	return &backend.SearchResult{Backend: b.Name(), Kind: kind, Results: items}, nil
}

// SyncMarkdown implements Mode A for Feishu: CAS-safe full Markdown sync guarded by
// BOTH Feishu's server-side `revision_id` and canonical exported Markdown SHA-256.
func (b *Backend) SyncMarkdown(ctx context.Context, req backend.SyncRequest) (*backend.SyncResult, error) {
	absPath, err := filepath.Abs(req.FilePath)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}
	fm, body := cas.SplitFrontmatter(string(rawBytes))
	localBody := strings.TrimLeft(body, "\n")
	if req.KeepFrontmatter {
		localBody = string(rawBytes)
	}
	localNorm := cas.NormalizeMarkdown(localBody)
	localSHA := cas.SHA256Text(localNorm)

	title := strings.TrimSpace(req.TargetPath)
	title = strings.TrimPrefix(title, "/")
	if title == "" {
		title = fm.Title
	}
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(absPath), filepath.Ext(absPath))
	}

	sourceKey := req.SourceKey
	if sourceKey == "" {
		sourceKey = absPath
	}

	// 1. Resolve target doc_id: explicit -> CAS ledger by source_key.
	resolvedID := req.DocID
	var existingEntry cas.LedgerEntry
	var hasEntry bool
	if resolvedID != "" {
		existingEntry, hasEntry, err = b.Ledger.GetByDocID(b.Name(), resolvedID)
		if err != nil {
			return nil, err
		}
	} else {
		existingEntry, hasEntry, err = b.Ledger.FindBySource(b.Name(), sourceKey)
		if err != nil {
			return nil, err
		}
		if hasEntry {
			resolvedID = existingEntry.DocID
		}
	}

	// 2. First-time creation.
	if resolvedID == "" {
		parentToken, parentPos := resolveFeishuParent(req.Container)
		if req.DryRun {
			return &backend.SyncResult{
				Backend:     b.Name(),
				Status:      "dry_run",
				ContainerID: firstNonEmpty(parentToken, parentPos),
				TargetPath:  title,
				SourceKey:   sourceKey,
				Version:     1,
				LocalSHA256: localSHA,
				Message:     "Would create new Feishu Docx and record CAS v1 in local ledger.",
			}, nil
		}
		created, err := b.Client.CreateDoc(ctx, title, localBody, parentToken, parentPos)
		if err != nil {
			return nil, err
		}
		fetched, err := b.Client.FetchDoc(ctx, created.DocumentID, FetchOptions{DocFormat: "markdown", Detail: "simple"})
		if err != nil {
			return nil, err
		}
		remoteBody := canonicalFeishuMD(fetched.Content, firstNonEmpty(fetched.Title, title))
		baseSHA := cas.SHA256Text(remoteBody)
		revID := fetched.RevisionID
		if revID == 0 {
			revID = created.RevisionID
		}
		entry := cas.LedgerEntry{
			Backend:      b.Name(),
			SourceKey:    sourceKey,
			ContainerID:  firstNonEmpty(parentToken, parentPos),
			TargetPath:   title,
			DocID:        created.DocumentID,
			URL:          firstNonEmpty(created.URL, fetched.URL),
			BaseSHA256:   baseSHA,
			LocalSHA256:  localSHA,
			BaseRevision: revID,
			Version:      1,
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
		if err := b.Ledger.Put(entry); err != nil {
			return nil, err
		}
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "created",
			DocID:              created.DocumentID,
			URL:                entry.URL,
			ContainerID:        entry.ContainerID,
			TargetPath:         title,
			SourceKey:          sourceKey,
			Version:            1,
			RevisionID:         revID,
			LocalSHA256:        localSHA,
			RemoteSHA256:       baseSHA,
			ExpectedBaseSHA256: baseSHA,
			Message:            "Created Feishu Docx and recorded CAS v1 baseline.",
		}, nil
	}

	// 3. Existing Feishu doc: ALWAYS fetch live revision + canonical MD before any write.
	fetched, err := b.Client.FetchDoc(ctx, resolvedID, FetchOptions{DocFormat: "markdown", Detail: "simple"})
	if err != nil {
		return nil, err
	}
	docTitle := firstNonEmpty(fetched.Title, existingEntry.TargetPath, title)
	remoteMD := canonicalFeishuMD(fetched.Content, docTitle)
	check := cas.Evaluate(
		existingEntry.BaseSHA256,
		existingEntry.BaseRevision,
		existingEntry.Version,
		remoteMD,
		fetched.RevisionID,
		localNorm,
		"feishu",
	)

	// Adopt an existing untracked Feishu doc without modifying it.
	if check.State == cas.StateUntracked && req.Adopt && !req.Force {
		if req.DryRun {
			return &backend.SyncResult{
				Backend:      b.Name(),
				Status:       "dry_run",
				DocID:        resolvedID,
				URL:          fetched.URL,
				TargetPath:   docTitle,
				SourceKey:    sourceKey,
				Version:      1,
				RevisionID:   fetched.RevisionID,
				LocalSHA256:  localSHA,
				RemoteSHA256: check.CurrentRemoteSHA,
				Diff:         check.Diff,
				Message:      "Would adopt existing Feishu Docx as CAS v1 baseline without modifying content.",
			}, nil
		}
		entry := cas.LedgerEntry{
			Backend:      b.Name(),
			SourceKey:    sourceKey,
			ContainerID:  req.Container,
			TargetPath:   docTitle,
			DocID:        resolvedID,
			URL:          fetched.URL,
			BaseSHA256:   check.CurrentRemoteSHA,
			LocalSHA256:  localSHA,
			BaseRevision: fetched.RevisionID,
			Version:      1,
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
		if err := b.Ledger.Put(entry); err != nil {
			return nil, err
		}
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "adopted",
			DocID:              resolvedID,
			URL:                fetched.URL,
			TargetPath:         docTitle,
			SourceKey:          sourceKey,
			Version:            1,
			RevisionID:         fetched.RevisionID,
			LocalSHA256:        localSHA,
			RemoteSHA256:       check.CurrentRemoteSHA,
			ExpectedBaseSHA256: check.CurrentRemoteSHA,
			Diff:               check.Diff,
			Message:            "Adopted existing Feishu Docx into CAS ledger (v1) without overwriting.",
		}, nil
	}

	if (check.State == cas.StateConflict || check.State == cas.StateUntracked) && !req.Force {
		status := "conflict"
		msg := fmt.Sprintf(
			"Remote Feishu doc drifted (revision %d -> %d or content hash mismatch). Refusing overwrite; switch to Mode B (doc_outline + doc_patch) to merge incrementally, or pass force=true.",
			existingEntry.BaseRevision, fetched.RevisionID,
		)
		if check.State == cas.StateUntracked {
			status = "untracked"
			msg = "Target Feishu doc exists without a CAS baseline in local ledger. Pass adopt=true to record baseline without overwriting, or force=true to overwrite."
		}
		var blocks []backend.BlockPreview
		if xmlDoc, xerr := b.Client.FetchDoc(ctx, resolvedID, FetchOptions{DocFormat: "xml", Detail: "with-ids"}); xerr == nil {
			blocks = parseXMLBlocks(xmlDoc.Content, 30)
		}
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             status,
			DocID:              resolvedID,
			URL:                firstNonEmpty(fetched.URL, existingEntry.URL),
			TargetPath:         docTitle,
			SourceKey:          sourceKey,
			Version:            existingEntry.Version,
			RevisionID:         fetched.RevisionID,
			LocalSHA256:        localSHA,
			RemoteSHA256:       check.CurrentRemoteSHA,
			ExpectedBaseSHA256: existingEntry.BaseSHA256,
			Diff:               check.Diff,
			Blocks:             blocks,
			Message:            msg,
		}, nil
	}

	if check.State == cas.StateMatch && existingEntry.LocalSHA256 == localSHA && !req.Force {
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "unchanged",
			DocID:              resolvedID,
			URL:                firstNonEmpty(fetched.URL, existingEntry.URL),
			TargetPath:         docTitle,
			SourceKey:          sourceKey,
			Version:            existingEntry.Version,
			RevisionID:         fetched.RevisionID,
			LocalSHA256:        localSHA,
			RemoteSHA256:       check.CurrentRemoteSHA,
			ExpectedBaseSHA256: existingEntry.BaseSHA256,
			Message:            "Both local Markdown and Feishu Docx are unchanged; skipped write.",
		}, nil
	}

	nextVer := existingEntry.Version + 1
	forced := req.Force && check.State != cas.StateMatch
	if req.DryRun {
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "dry_run",
			DocID:              resolvedID,
			URL:                firstNonEmpty(fetched.URL, existingEntry.URL),
			TargetPath:         docTitle,
			SourceKey:          sourceKey,
			Version:            nextVer,
			RevisionID:         fetched.RevisionID,
			LocalSHA256:        localSHA,
			RemoteSHA256:       check.CurrentRemoteSHA,
			ExpectedBaseSHA256: existingEntry.BaseSHA256,
			Diff:               check.Diff,
			Forced:             forced,
			Message:            fmt.Sprintf("Would overwrite Feishu Docx in-place (revision_id=%d -> CAS v%d).", fetched.RevisionID, nextVer),
		}, nil
	}

	// Pass fetched.RevisionID so Feishu itself rejects concurrent mid-flight edits.
	upd, err := b.Client.UpdateDoc(ctx, resolvedID, UpdateDocOptions{
		Command:    "overwrite",
		DocFormat:  "markdown",
		Content:    localBody,
		RevisionID: fetched.RevisionID,
	})
	if err != nil {
		return nil, err
	}

	after, err := b.Client.FetchDoc(ctx, resolvedID, FetchOptions{DocFormat: "markdown", Detail: "simple"})
	if err != nil {
		return nil, err
	}
	newRemoteMD := canonicalFeishuMD(after.Content, firstNonEmpty(after.Title, docTitle))
	newBaseSHA := cas.SHA256Text(newRemoteMD)
	newRev := after.RevisionID
	if newRev == 0 {
		newRev = upd.RevisionID
	}

	entry := cas.LedgerEntry{
		Backend:      b.Name(),
		SourceKey:    sourceKey,
		ContainerID:  firstNonEmpty(req.Container, existingEntry.ContainerID),
		TargetPath:   docTitle,
		DocID:        resolvedID,
		URL:          firstNonEmpty(after.URL, fetched.URL, existingEntry.URL),
		BaseSHA256:   newBaseSHA,
		LocalSHA256:  localSHA,
		BaseRevision: newRev,
		Version:      nextVer,
		UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	if err := b.Ledger.Put(entry); err != nil {
		return nil, err
	}

	return &backend.SyncResult{
		Backend:            b.Name(),
		Status:             "updated",
		DocID:              resolvedID,
		URL:                entry.URL,
		TargetPath:         docTitle,
		SourceKey:          sourceKey,
		Version:            nextVer,
		RevisionID:         newRev,
		LocalSHA256:        localSHA,
		RemoteSHA256:       newBaseSHA,
		ExpectedBaseSHA256: existingEntry.BaseSHA256,
		Forced:             forced,
		Message:            fmt.Sprintf("Updated Feishu Docx in-place (doc_id preserved, revision=%d, CAS v%d).", newRev, nextVer),
	}, nil
}

func (b *Backend) DiffMarkdown(ctx context.Context, req backend.DiffRequest) (*backend.DiffResult, error) {
	absPath, err := filepath.Abs(req.FilePath)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}
	_, body := cas.SplitFrontmatter(string(rawBytes))
	localBody := strings.TrimLeft(body, "\n")
	if req.KeepFrontmatter {
		localBody = string(rawBytes)
	}
	localNorm := cas.NormalizeMarkdown(localBody)
	localSHA := cas.SHA256Text(localNorm)

	sourceKey := req.SourceKey
	if sourceKey == "" {
		sourceKey = absPath
	}

	resolvedID := req.DocID
	var entry cas.LedgerEntry
	var hasEntry bool
	if resolvedID != "" {
		entry, hasEntry, _ = b.Ledger.GetByDocID(b.Name(), resolvedID)
	} else {
		entry, hasEntry, _ = b.Ledger.FindBySource(b.Name(), sourceKey)
		if hasEntry {
			resolvedID = entry.DocID
		}
	}
	if resolvedID == "" {
		return &backend.DiffResult{Backend: b.Name(), Exists: false, TargetPath: req.TargetPath, LocalSHA256: localSHA}, nil
	}

	fetched, err := b.Client.FetchDoc(ctx, resolvedID, FetchOptions{DocFormat: "markdown", Detail: "simple"})
	if err != nil {
		return nil, err
	}
	remoteMD := canonicalFeishuMD(fetched.Content, firstNonEmpty(fetched.Title, entry.TargetPath))
	check := cas.Evaluate(entry.BaseSHA256, entry.BaseRevision, entry.Version, remoteMD, fetched.RevisionID, localNorm, "feishu")
	return &backend.DiffResult{
		Backend:            b.Name(),
		Exists:             true,
		DocID:              resolvedID,
		URL:                firstNonEmpty(fetched.URL, entry.URL),
		TargetPath:         firstNonEmpty(fetched.Title, entry.TargetPath),
		CASState:           string(check.State),
		Version:            entry.Version,
		RevisionID:         fetched.RevisionID,
		ExpectedRevisionID: entry.BaseRevision,
		LocalSHA256:        localSHA,
		RemoteSHA256:       check.CurrentRemoteSHA,
		ExpectedBaseSHA256: entry.BaseSHA256,
		Diff:               check.Diff,
	}, nil
}

func (b *Backend) Outline(ctx context.Context, docID string, maxBlocks int) (*backend.OutlineResult, error) {
	if maxBlocks <= 0 {
		maxBlocks = 60
	}
	xmlDoc, err := b.Client.FetchDoc(ctx, docID, FetchOptions{DocFormat: "xml", Detail: "with-ids"})
	if err != nil {
		return nil, err
	}
	blocks := parseXMLBlocks(xmlDoc.Content, maxBlocks)
	headings := extractXMLHeadings(xmlDoc.Content)
	title := firstNonEmpty(xmlDoc.Title, extractXMLTitle(xmlDoc.Content))

	entry, _, _ := b.Ledger.GetByDocID(b.Name(), docID)
	return &backend.OutlineResult{
		Backend:    b.Name(),
		DocID:      firstNonEmpty(xmlDoc.DocumentID, docID),
		Title:      title,
		URL:        firstNonEmpty(xmlDoc.URL, entry.URL),
		RevisionID: xmlDoc.RevisionID,
		Headings:   headings,
		ChildCount: len(blocks),
		Children:   blocks,
		CAS: backend.CASMeta{
			Source:      entry.SourceKey,
			Version:     entry.Version,
			RevisionID:  entry.BaseRevision,
			BaseSHA256:  entry.BaseSHA256,
			LocalSHA256: entry.LocalSHA256,
			UpdatedAt:   entry.UpdatedAt,
		},
	}, nil
}

func (b *Backend) Read(ctx context.Context, targetID, mode string) (*backend.ReadResult, error) {
	// Support "docID#blockID" shorthand for reading a single Feishu block range!
	docID, blockID, hasBlock := strings.Cut(targetID, "#")
	docFormat := "xml"
	detail := "with-ids"
	if mode == "markdown" {
		docFormat = "markdown"
		detail = "simple"
	}
	opts := FetchOptions{DocFormat: docFormat, Detail: detail}
	if hasBlock && blockID != "" {
		opts.Scope = "range"
		opts.StartBlockID = blockID
		opts.EndBlockID = blockID
	}
	fetched, err := b.Client.FetchDoc(ctx, docID, opts)
	if err != nil {
		return nil, err
	}
	content := fetched.Content
	if docFormat == "markdown" && !hasBlock {
		content = canonicalFeishuMD(content, fetched.Title)
	}
	return &backend.ReadResult{
		Backend:    b.Name(),
		ID:         targetID,
		Mode:       docFormat,
		Title:      fetched.Title,
		URL:        fetched.URL,
		RevisionID: fetched.RevisionID,
		SHA256:     cas.SHA256Text(content),
		Content:    content,
	}, nil
}

func (b *Backend) Patch(ctx context.Context, req backend.PatchRequest) (*backend.PatchResult, error) {
	docID := req.DocID
	targetID := req.TargetID
	if docID == "" && strings.Contains(targetID, "#") {
		docID, targetID, _ = strings.Cut(targetID, "#")
	}
	if docID == "" {
		if req.Action == "append" || req.Action == "str_replace" {
			docID = targetID
		} else {
			return nil, fmt.Errorf("feishu patch requires doc_id (or target_id formatted as '<doc_id>#<block_id>')")
		}
	}

	// Optional block-level or revision-level CAS pre-check.
	if req.ExpectedBlockSHA256 != "" && targetID != "" && (req.Action == "update" || req.Action == "delete") {
		cur, err := b.Read(ctx, docID+"#"+targetID, "xml")
		if err != nil {
			return nil, err
		}
		if cur.SHA256 != req.ExpectedBlockSHA256 {
			return &backend.PatchResult{
				Backend:             b.Name(),
				Status:              "conflict",
				Action:              req.Action,
				DocID:               docID,
				TargetID:            targetID,
				ExpectedBlockSHA256: req.ExpectedBlockSHA256,
				ActualBlockSHA256:   cur.SHA256,
				CurrentContent:      cur.Content,
				Message:             "Feishu block-level CAS mismatch: block changed since last read.",
			}, nil
		}
	}

	format := req.Format
	if format == "" {
		format = "markdown"
	}

	opts := UpdateDocOptions{
		DocFormat:  format,
		Content:    req.Markdown,
		RevisionID: req.ExpectedRevisionID,
	}

	switch req.Action {
	case "update":
		opts.Command = "block_replace"
		if req.EndTargetID != "" {
			opts.StartBlockID = targetID
			opts.EndBlockID = req.EndTargetID
		} else {
			opts.BlockID = targetID
		}
	case "insert_after":
		opts.Command = "block_insert_after"
		opts.BlockID = targetID
	case "append":
		opts.Command = "append"
	case "delete":
		opts.Command = "block_delete"
		if req.EndTargetID != "" {
			opts.StartBlockID = targetID
			opts.EndBlockID = req.EndTargetID
		} else {
			opts.BlockID = targetID
		}
	case "str_replace":
		if req.Pattern == "" {
			return nil, fmt.Errorf("feishu str_replace requires pattern")
		}
		opts.Command = "str_replace"
		opts.Pattern = req.Pattern
	default:
		return nil, fmt.Errorf("unsupported feishu patch action %q (supported: update, insert_after, append, delete, str_replace)", req.Action)
	}

	upd, err := b.Client.UpdateDoc(ctx, docID, opts)
	if err != nil {
		return nil, err
	}

	res := &backend.PatchResult{
		Backend:       b.Name(),
		Status:        "ok",
		Action:        req.Action,
		DocID:         docID,
		TargetID:      targetID,
		CreatedIDs:    upd.NewBlockIDs,
		NewRevisionID: upd.RevisionID,
		Warnings:      upd.Warnings,
	}

	if req.RebaseCAS {
		rebased, rerr := b.rebaseDocCAS(ctx, docID, upd.RevisionID)
		if rerr != nil {
			return nil, rerr
		}
		res.CASRebased = rebased
	}
	return res, nil
}

func (b *Backend) Attrs(ctx context.Context, req backend.AttrsRequest) (*backend.AttrsResult, error) {
	entry, ok, err := b.Ledger.GetByDocID(b.Name(), req.ID)
	if err != nil {
		return nil, err
	}
	if req.Action == "get" {
		attrs := map[string]string{}
		if ok {
			attrs[cas.AttrSource] = entry.SourceKey
			attrs[cas.AttrBaseSHA] = entry.BaseSHA256
			attrs[cas.AttrLocalSHA] = entry.LocalSHA256
			attrs[cas.AttrVersion] = fmt.Sprint(entry.Version)
			attrs[cas.AttrUpdatedAt] = entry.UpdatedAt
			attrs["feishu-revision-id"] = fmt.Sprint(entry.BaseRevision)
			for k, v := range entry.ExtraMetadata {
				attrs[k] = v
			}
		}
		return &backend.AttrsResult{Backend: b.Name(), ID: req.ID, Attrs: attrs}, nil
	}
	if req.Action == "set" {
		if !ok {
			entry = cas.LedgerEntry{Backend: b.Name(), DocID: req.ID, ExtraMetadata: map[string]string{}}
		}
		if entry.ExtraMetadata == nil {
			entry.ExtraMetadata = map[string]string{}
		}
		for k, v := range req.Attrs {
			entry.ExtraMetadata[k] = v
		}
		if err := b.Ledger.Put(entry); err != nil {
			return nil, err
		}
		return &backend.AttrsResult{Backend: b.Name(), ID: req.ID, Updated: req.Attrs}, nil
	}
	return nil, fmt.Errorf("unsupported attrs action %q", req.Action)
}

func (b *Backend) SQL(_ context.Context, _ string) ([]map[string]any, error) {
	return nil, fmt.Errorf("SQL queries are only supported on the siyuan backend; use doc_search for feishu")
}

// -- helpers ----------------------------------------------------------------

func (b *Backend) rebaseDocCAS(ctx context.Context, docID string, hintRev int) (*backend.CASRebaseInfo, error) {
	entry, ok, err := b.Ledger.GetByDocID(b.Name(), docID)
	if err != nil {
		return nil, err
	}
	after, err := b.Client.FetchDoc(ctx, docID, FetchOptions{DocFormat: "markdown", Detail: "simple"})
	if err != nil {
		return nil, err
	}
	title := firstNonEmpty(after.Title, entry.TargetPath)
	newSHA := cas.SHA256Text(canonicalFeishuMD(after.Content, title))
	rev := after.RevisionID
	if rev == 0 {
		rev = hintRev
	}
	nextVer := entry.Version + 1
	if !ok {
		entry = cas.LedgerEntry{Backend: b.Name(), DocID: docID, TargetPath: title}
	}
	entry.BaseSHA256 = newSHA
	entry.BaseRevision = rev
	entry.Version = nextVer
	entry.URL = firstNonEmpty(after.URL, entry.URL)
	entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := b.Ledger.Put(entry); err != nil {
		return nil, err
	}
	return &backend.CASRebaseInfo{DocID: docID, Version: nextVer, RevisionID: rev, BaseSHA256: newSHA}, nil
}

func resolveFeishuParent(container string) (parentToken, parentPosition string) {
	c := strings.TrimSpace(container)
	if c == "" || c == "my_library" {
		return "", "my_library"
	}
	return c, ""
}

func canonicalFeishuMD(raw, title string) string {
	return cas.NormalizeMarkdown(cas.StripExportedTitle(raw, title))
}

func extractXMLTitle(xml string) string {
	m := xmlTitleTag.FindStringSubmatch(xml)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(xmlTagStrip.ReplaceAllString(m[1], ""))
}

func parseXMLBlocks(xml string, maxBlocks int) []backend.BlockPreview {
	matches := xmlBlockRe.FindAllStringSubmatch(xml, -1)
	var out []backend.BlockPreview
	for _, m := range matches {
		tag, id, inner := m[1], m[2], m[3]
		if tag == "title" {
			continue
		}
		text := strings.TrimSpace(strings.Join(strings.Fields(xmlTagStrip.ReplaceAllString(inner, "")), " "))
		r := []rune(text)
		if len(r) > 120 {
			text = string(r[:120])
		}
		out = append(out, backend.BlockPreview{ID: id, Type: tag, Preview: text})
		if maxBlocks > 0 && len(out) >= maxBlocks {
			break
		}
	}
	return out
}

func extractXMLHeadings(xml string) []backend.HeadingItem {
	matches := xmlBlockRe.FindAllStringSubmatch(xml, -1)
	var out []backend.HeadingItem
	for _, m := range matches {
		tag, id, inner := m[1], m[2], m[3]
		if len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6' {
			text := strings.TrimSpace(strings.Join(strings.Fields(xmlTagStrip.ReplaceAllString(inner, "")), " "))
			out = append(out, backend.HeadingItem{
				ID:      id,
				Name:    text,
				Subtype: tag,
				Depth:   int(tag[1] - '0'),
			})
		}
	}
	return out
}
