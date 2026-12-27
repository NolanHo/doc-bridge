package siyuan

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NolanHo/doc-bridge/internal/backend"
	"github.com/NolanHo/doc-bridge/internal/cas"
)

// replaceMarkdownImages scans Markdown image syntax `![alt](target "optional title")`
// while safely balancing nested `[...]` brackets inside alt text (e.g. OCR captions).
func replaceMarkdownImages(md string, fn func(alt, target, titlePart, full string) string) string {
	var sb strings.Builder
	sb.Grow(len(md))
	n := len(md)
	i := 0
	for i < n {
		if md[i] != '!' || i+1 >= n || md[i+1] != '[' {
			sb.WriteByte(md[i])
			i++
			continue
		}
		// Find matching closing `]` on the same line, supporting nested `[...]`.
		depth := 1
		j := i + 2
		for j < n && md[j] != '\n' && depth > 0 {
			if md[j] == '\\' && j+1 < n {
				j += 2
				continue
			}
			if md[j] == '[' {
				depth++
			} else if md[j] == ']' {
				depth--
				if depth == 0 {
					break
				}
			}
			j++
		}
		if depth != 0 || j+1 >= n || md[j+1] != '(' {
			sb.WriteByte(md[i])
			i++
			continue
		}
		alt := md[i+2 : j]
		// Parse `(target)` or `(target "title")` on the same line.
		k := j + 2
		for k < n && md[k] != '\n' && md[k] != ')' && md[k] != ' ' && md[k] != '\t' {
			k++
		}
		target := md[j+2 : k]
		if target == "" || k >= n {
			sb.WriteByte(md[i])
			i++
			continue
		}
		titleStart := k
		endParen := -1
		if md[k] == ')' {
			endParen = k
		} else if md[k] == ' ' || md[k] == '\t' {
			p := k
			for p < n && (md[p] == ' ' || md[p] == '\t') {
				p++
			}
			if p < n && md[p] == '"' {
				p++
				for p < n && md[p] != '\n' && md[p] != '"' {
					if md[p] == '\\' && p+1 < n {
						p += 2
						continue
					}
					p++
				}
				if p < n && md[p] == '"' && p+1 < n && md[p+1] == ')' {
					endParen = p + 1
				}
			}
		}
		if endParen < 0 {
			sb.WriteByte(md[i])
			i++
			continue
		}
		titlePart := md[titleStart:endParen]
		full := md[i : endParen+1]
		sb.WriteString(fn(alt, target, titlePart, full))
		i = endParen + 1
	}
	return sb.String()
}

// Backend implements backend.Backend for SiYuan Note.
type Backend struct {
	Client *Client
}

func NewBackend(baseURL, token string) *Backend {
	return &Backend{Client: NewClient(baseURL, token)}
}

func NewBackendWithClient(c *Client) *Backend {
	return &Backend{Client: c}
}

func (b *Backend) Name() string { return "siyuan" }

func (b *Backend) Status(ctx context.Context) (*backend.StatusResult, error) {
	ver, err := b.Client.Version(ctx)
	if err != nil {
		return nil, err
	}
	return &backend.StatusResult{
		Backend: b.Name(),
		OK:      true,
		Version: ver,
		Detail:  map[string]any{"url": b.Client.BaseURL},
	}, nil
}

func (b *Backend) ListContainers(ctx context.Context, includeClosed bool) ([]backend.Container, error) {
	nbs, err := b.Client.ListNotebooks(ctx, includeClosed)
	if err != nil {
		return nil, err
	}
	out := make([]backend.Container, 0, len(nbs))
	for _, nb := range nbs {
		out = append(out, backend.Container{
			ID:     nb.ID,
			Name:   nb.Name,
			Type:   "notebook",
			Closed: nb.Closed,
		})
	}
	return out, nil
}

func (b *Backend) Search(ctx context.Context, req backend.SearchRequest) (*backend.SearchResult, error) {
	kind := req.Kind
	if kind == "" {
		kind = "docs"
	}
	if kind == "containers" || kind == "notebooks" {
		nbs, err := b.ListContainers(ctx, false)
		if err != nil {
			return nil, err
		}
		return &backend.SearchResult{Backend: b.Name(), Kind: "containers", Containers: nbs}, nil
	}

	q := strings.TrimSpace(req.Query)
	if q == "" {
		return nil, fmt.Errorf("query is required for kind=%s", kind)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 15
	}
	if limit > 50 {
		limit = 50
	}

	nbClause := ""
	if req.Container != "" {
		nbID, err := b.Client.ResolveNotebookID(ctx, req.Container)
		if err != nil {
			return nil, err
		}
		nbClause = fmt.Sprintf(" AND box = '%s'", escSQL(nbID))
	}
	qEsc := escSQL(q)

	var stmt string
	if kind == "docs" {
		stmt = fmt.Sprintf(
			"SELECT id, box, hpath, content, updated FROM blocks WHERE type = 'd'%s AND (hpath LIKE '%%%s%%' OR content LIKE '%%%s%%') ORDER BY updated DESC LIMIT %d",
			nbClause, qEsc, qEsc, limit,
		)
	} else {
		stmt = fmt.Sprintf(
			"SELECT id, root_id, box, hpath, type, substr(content, 1, 180) AS preview, updated FROM blocks WHERE type != 'd'%s AND content LIKE '%%%s%%' ORDER BY updated DESC LIMIT %d",
			nbClause, qEsc, limit,
		)
	}

	rows, err := b.Client.SQL(ctx, stmt)
	if err != nil {
		return nil, err
	}
	items := make([]backend.SearchItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, backend.SearchItem{
			ID:        asStr(r["id"]),
			RootID:    asStr(r["root_id"]),
			Container: asStr(r["box"]),
			Path:      asStr(r["hpath"]),
			Title:     asStr(r["content"]),
			Type:      asStr(r["type"]),
			Preview:   asStr(r["preview"]),
			Updated:   asStr(r["updated"]),
		})
	}
	return &backend.SearchResult{Backend: b.Name(), Kind: kind, Results: items}, nil
}

// SyncMarkdown implements Mode A: CAS-safe full in-place Markdown -> SiYuan sync.
func (b *Backend) SyncMarkdown(ctx context.Context, req backend.SyncRequest) (*backend.SyncResult, error) {
	absPath, err := filepath.Abs(req.FilePath)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}
	if req.Container == "" {
		return nil, fmt.Errorf("container (notebook ID or name) is required for siyuan sync")
	}

	notebookID, err := b.Client.ResolveNotebookID(ctx, req.Container)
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

	hpath := req.TargetPath
	if hpath == "" {
		base := strings.TrimSuffix(filepath.Base(absPath), filepath.Ext(absPath))
		hpath = "/" + base
	}
	if !strings.HasPrefix(hpath, "/") {
		hpath = "/" + hpath
	}

	sourceKey := req.SourceKey
	if sourceKey == "" {
		sourceKey = absPath
	}

	var tags []string
	if req.SyncTags && len(fm.Tags) > 0 {
		tags = fm.Tags
	}

	// 1. Resolve target doc ID: explicit -> custom-sync-source -> exact hpath.
	resolvedID := req.DocID
	if resolvedID == "" {
		resolvedID, _ = b.findDocBySource(ctx, sourceKey, notebookID)
	}
	if resolvedID == "" {
		ids, err := b.Client.GetIDsByHPath(ctx, notebookID, hpath)
		if err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			resolvedID = ids[0]
		}
	}

	// 2. First-time creation.
	if resolvedID == "" {
		rewritten, assetsMap, uploaded, err := b.rewriteAndUploadAssets(ctx, localBody, filepath.Dir(absPath), nil, req.DryRun)
		if err != nil {
			return nil, err
		}
		if req.DryRun {
			return &backend.SyncResult{
				Backend:        b.Name(),
				Status:         "dry_run",
				ContainerID:    notebookID,
				TargetPath:     hpath,
				SourceKey:      sourceKey,
				Version:        1,
				LocalSHA256:    localSHA,
				UploadedAssets: uploaded,
				Message:        "Would create new SiYuan document and initialize CAS v1.",
			}, nil
		}
		newID, err := b.Client.CreateDocWithMD(ctx, notebookID, hpath, rewritten)
		if err != nil {
			return nil, err
		}
		realHPath, baseSHA, err := b.stampCASAttrs(ctx, newID, sourceKey, localSHA, 1, assetsMap, tags)
		if err != nil {
			return nil, err
		}
		if realHPath == "" {
			realHPath = hpath
		}
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "created",
			DocID:              newID,
			ContainerID:        notebookID,
			TargetPath:         realHPath,
			SourceKey:          sourceKey,
			Version:            1,
			LocalSHA256:        localSHA,
			RemoteSHA256:       baseSHA,
			ExpectedBaseSHA256: baseSHA,
			UploadedAssets:     uploaded,
			Message:            "Created SiYuan document and initialized CAS baseline (v1).",
		}, nil
	}

	// 3. Existing document: ALWAYS evaluate CAS before any write.
	attrs, err := b.Client.GetBlockAttrs(ctx, resolvedID)
	if err != nil {
		return nil, err
	}
	realHPath, remoteMD, err := b.readCanonicalRemoteMD(ctx, resolvedID)
	if err != nil {
		return nil, err
	}
	if realHPath == "" {
		realHPath = hpath
	}
	check := cas.EvaluateAttrs(attrs, remoteMD, localNorm, "siyuan")

	existingAssets := map[string]string{}
	if rawMap := attrs[cas.AttrAssetsMap]; rawMap != "" {
		_ = json.Unmarshal([]byte(rawMap), &existingAssets)
	}

	if check.State == cas.StateUntracked && req.Adopt && !req.Force {
		if req.DryRun {
			return &backend.SyncResult{
				Backend:      b.Name(),
				Status:       "dry_run",
				DocID:        resolvedID,
				ContainerID:  notebookID,
				TargetPath:   realHPath,
				SourceKey:    sourceKey,
				Version:      1,
				LocalSHA256:  localSHA,
				RemoteSHA256: check.CurrentRemoteSHA,
				Diff:         check.Diff,
				Message:      "Would adopt existing SiYuan document as CAS v1 baseline without overwriting body.",
			}, nil
		}
		_, baseSHA, err := b.stampCASAttrs(ctx, resolvedID, sourceKey, localSHA, 1, existingAssets, tags)
		if err != nil {
			return nil, err
		}
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "adopted",
			DocID:              resolvedID,
			ContainerID:        notebookID,
			TargetPath:         realHPath,
			SourceKey:          sourceKey,
			Version:            1,
			LocalSHA256:        localSHA,
			RemoteSHA256:       baseSHA,
			ExpectedBaseSHA256: baseSHA,
			Diff:               check.Diff,
			Message:            "Adopted existing SiYuan document into CAS tracking (v1) without modifying content.",
		}, nil
	}

	if (check.State == cas.StateConflict || check.State == cas.StateUntracked) && !req.Force {
		status := "conflict"
		msg := "Remote SiYuan document was modified since last sync (CAS mismatch). Use Mode B (doc_outline + doc_patch) to merge incrementally, or pass force=true to overwrite."
		if check.State == cas.StateUntracked {
			status = "untracked"
			msg = "Target SiYuan document exists without a CAS baseline (untracked). Pass adopt=true to record baseline without overwriting, or force=true to overwrite."
		}
		blocks, _ := b.childBlockPreviews(ctx, resolvedID, 30)
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             status,
			DocID:              resolvedID,
			ContainerID:        notebookID,
			TargetPath:         realHPath,
			SourceKey:          sourceKey,
			Version:            check.RemoteVersion,
			LocalSHA256:        localSHA,
			RemoteSHA256:       check.CurrentRemoteSHA,
			ExpectedBaseSHA256: check.ExpectedBaseSHA,
			Diff:               check.Diff,
			Blocks:             blocks,
			Message:            msg,
		}, nil
	}

	prevLocal := strings.TrimSpace(attrs[cas.AttrLocalSHA])
	if check.State == cas.StateMatch && prevLocal == localSHA && !req.Force {
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "unchanged",
			DocID:              resolvedID,
			ContainerID:        notebookID,
			TargetPath:         realHPath,
			SourceKey:          sourceKey,
			Version:            check.RemoteVersion,
			LocalSHA256:        localSHA,
			RemoteSHA256:       check.CurrentRemoteSHA,
			ExpectedBaseSHA256: check.ExpectedBaseSHA,
			Message:            "Both local Markdown and remote SiYuan document are unchanged; skipped write.",
		}, nil
	}

	rewritten, assetsMap, uploaded, err := b.rewriteAndUploadAssets(ctx, localBody, filepath.Dir(absPath), existingAssets, req.DryRun)
	if err != nil {
		return nil, err
	}
	nextVer := check.RemoteVersion + 1
	forced := req.Force && check.State != cas.StateMatch

	if req.DryRun {
		return &backend.SyncResult{
			Backend:            b.Name(),
			Status:             "dry_run",
			DocID:              resolvedID,
			ContainerID:        notebookID,
			TargetPath:         realHPath,
			SourceKey:          sourceKey,
			Version:            nextVer,
			LocalSHA256:        localSHA,
			RemoteSHA256:       check.CurrentRemoteSHA,
			ExpectedBaseSHA256: check.ExpectedBaseSHA,
			UploadedAssets:     uploaded,
			Diff:               check.Diff,
			Forced:             forced,
			Message:            fmt.Sprintf("Would update SiYuan doc in-place to CAS v%d.", nextVer),
		}, nil
	}

	if err := b.replaceDocBodyInPlace(ctx, resolvedID, rewritten); err != nil {
		return nil, err
	}
	realHPath, newBaseSHA, err := b.stampCASAttrs(ctx, resolvedID, sourceKey, localSHA, nextVer, assetsMap, tags)
	if err != nil {
		return nil, err
	}
	if realHPath == "" {
		realHPath = hpath
	}
	return &backend.SyncResult{
		Backend:            b.Name(),
		Status:             "updated",
		DocID:              resolvedID,
		ContainerID:        notebookID,
		TargetPath:         realHPath,
		SourceKey:          sourceKey,
		Version:            nextVer,
		LocalSHA256:        localSHA,
		RemoteSHA256:       newBaseSHA,
		ExpectedBaseSHA256: check.ExpectedBaseSHA,
		UploadedAssets:     uploaded,
		Forced:             forced,
		Message:            fmt.Sprintf("Updated SiYuan document in-place (doc_id preserved, CAS v%d).", nextVer),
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

	notebookID := ""
	if req.Container != "" {
		notebookID, err = b.Client.ResolveNotebookID(ctx, req.Container)
		if err != nil {
			return nil, err
		}
	}
	hpath := req.TargetPath
	if hpath == "" {
		hpath = "/" + strings.TrimSuffix(filepath.Base(absPath), filepath.Ext(absPath))
	}
	if !strings.HasPrefix(hpath, "/") {
		hpath = "/" + hpath
	}
	sourceKey := req.SourceKey
	if sourceKey == "" {
		sourceKey = absPath
	}

	resolvedID := req.DocID
	if resolvedID == "" {
		resolvedID, _ = b.findDocBySource(ctx, sourceKey, notebookID)
	}
	if resolvedID == "" && notebookID != "" {
		ids, err := b.Client.GetIDsByHPath(ctx, notebookID, hpath)
		if err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			resolvedID = ids[0]
		}
	}
	if resolvedID == "" {
		return &backend.DiffResult{
			Backend:     b.Name(),
			Exists:      false,
			TargetPath:  hpath,
			LocalSHA256: localSHA,
		}, nil
	}

	attrs, err := b.Client.GetBlockAttrs(ctx, resolvedID)
	if err != nil {
		return nil, err
	}
	realHPath, remoteMD, err := b.readCanonicalRemoteMD(ctx, resolvedID)
	if err != nil {
		return nil, err
	}
	check := cas.EvaluateAttrs(attrs, remoteMD, localNorm, "siyuan")
	return &backend.DiffResult{
		Backend:            b.Name(),
		Exists:             true,
		DocID:              resolvedID,
		TargetPath:         realHPath,
		CASState:           string(check.State),
		Version:            check.RemoteVersion,
		LocalSHA256:        localSHA,
		RemoteSHA256:       check.CurrentRemoteSHA,
		ExpectedBaseSHA256: check.ExpectedBaseSHA,
		Diff:               check.Diff,
	}, nil
}

func (b *Backend) Outline(ctx context.Context, docID string, maxBlocks int) (*backend.OutlineResult, error) {
	if maxBlocks <= 0 {
		maxBlocks = 60
	}
	outline, err := b.Client.GetDocOutline(ctx, docID)
	if err != nil {
		return nil, err
	}
	children, err := b.Client.GetChildBlocks(ctx, docID)
	if err != nil {
		return nil, err
	}
	attrs, err := b.Client.GetBlockAttrs(ctx, docID)
	if err != nil {
		return nil, err
	}
	hpath, _ := b.Client.GetHPathByID(ctx, docID)

	var headings []backend.HeadingItem
	var flatten func(nodes []OutlineNode)
	flatten = func(nodes []OutlineNode) {
		for _, n := range nodes {
			headings = append(headings, backend.HeadingItem{
				ID:      n.ID,
				Name:    n.Name,
				Subtype: n.SubType,
				Depth:   n.Depth,
			})
			if len(n.Blocks) > 0 {
				flatten(n.Blocks)
			}
			if len(n.Children) > 0 {
				flatten(n.Children)
			}
		}
	}
	flatten(outline)

	limit := maxBlocks
	if len(children) < limit {
		limit = len(children)
	}
	previews := make([]backend.BlockPreview, 0, limit)
	for _, ch := range children[:limit] {
		previews = append(previews, backend.BlockPreview{
			ID:      ch.ID,
			Type:    ch.Type,
			Subtype: ch.SubType,
			Preview: truncatePreview(ch.Content, 120),
		})
	}
	ver, _ := strconv.Atoi(attrs[cas.AttrVersion])
	return &backend.OutlineResult{
		Backend:    b.Name(),
		DocID:      docID,
		Path:       hpath,
		Headings:   headings,
		ChildCount: len(children),
		Truncated:  len(children) > maxBlocks,
		Children:   previews,
		CAS: backend.CASMeta{
			Source:      attrs[cas.AttrSource],
			Version:     ver,
			BaseSHA256:  attrs[cas.AttrBaseSHA],
			LocalSHA256: attrs[cas.AttrLocalSHA],
			UpdatedAt:   attrs[cas.AttrUpdatedAt],
		},
	}, nil
}

func (b *Backend) Read(ctx context.Context, targetID, mode string) (*backend.ReadResult, error) {
	if mode == "" || mode == "raw" {
		mode = "kramdown"
	}
	attrs, err := b.Client.GetBlockAttrs(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if mode == "markdown" {
		hpath, body, err := b.readCanonicalRemoteMD(ctx, targetID)
		if err != nil {
			return nil, err
		}
		return &backend.ReadResult{
			Backend: b.Name(),
			ID:      targetID,
			Mode:    "markdown",
			Path:    hpath,
			SHA256:  cas.SHA256Text(body),
			Content: body,
			Attrs:   attrs,
		}, nil
	}
	kd, err := b.Client.GetBlockKramdown(ctx, targetID)
	if err != nil {
		return nil, err
	}
	return &backend.ReadResult{
		Backend: b.Name(),
		ID:      targetID,
		Mode:    "kramdown",
		SHA256:  cas.SHA256Text(kd.Kramdown),
		Content: kd.Kramdown,
		Attrs:   attrs,
	}, nil
}

func (b *Backend) Patch(ctx context.Context, req backend.PatchRequest) (*backend.PatchResult, error) {
	action := req.Action
	switch action {
	case "update", "insert_after", "insert_before", "append", "prepend", "delete":
	default:
		return nil, fmt.Errorf("unsupported siyuan patch action %q", action)
	}

	if (action == "update" || action == "delete") && req.ExpectedBlockSHA256 != "" {
		cur, err := b.Read(ctx, req.TargetID, "kramdown")
		if err != nil {
			return nil, err
		}
		if cur.SHA256 != req.ExpectedBlockSHA256 {
			return &backend.PatchResult{
				Backend:             b.Name(),
				Status:              "conflict",
				Action:              action,
				TargetID:            req.TargetID,
				ExpectedBlockSHA256: req.ExpectedBlockSHA256,
				ActualBlockSHA256:   cur.SHA256,
				CurrentContent:      cur.Content,
				Message:             "Block-level CAS mismatch: block changed since last read. Re-read and retry.",
			}, nil
		}
	}

	if action != "delete" && strings.TrimSpace(req.Markdown) == "" {
		return nil, fmt.Errorf("action %q requires non-empty markdown content", action)
	}

	owningDocID := req.DocID
	if req.RebaseCAS && owningDocID == "" {
		if info, err := b.Client.GetBlockInfo(ctx, req.TargetID); err == nil && info.RootID != "" {
			owningDocID = info.RootID
		} else {
			owningDocID = req.TargetID
		}
	}

	var (
		createdIDs []string
		err        error
	)
	switch action {
	case "update":
		createdIDs, err = b.Client.UpdateBlock(ctx, req.TargetID, req.Markdown, "markdown")
	case "insert_after":
		createdIDs, err = b.Client.InsertBlock(ctx, req.Markdown, "markdown", "", req.TargetID, "")
	case "insert_before":
		createdIDs, err = b.Client.InsertBlock(ctx, req.Markdown, "markdown", req.TargetID, "", "")
	case "append":
		createdIDs, err = b.Client.AppendBlock(ctx, req.TargetID, req.Markdown, "markdown")
	case "prepend":
		createdIDs, err = b.Client.PrependBlock(ctx, req.TargetID, req.Markdown, "markdown")
	case "delete":
		err = b.Client.DeleteBlock(ctx, req.TargetID)
	}
	if err != nil {
		return nil, err
	}

	res := &backend.PatchResult{
		Backend:    b.Name(),
		Status:     "ok",
		Action:     action,
		DocID:      owningDocID,
		TargetID:   req.TargetID,
		CreatedIDs: createdIDs,
	}
	if action == "update" {
		if after, rerr := b.Read(ctx, req.TargetID, "kramdown"); rerr == nil {
			res.NewBlockSHA256 = after.SHA256
		}
	}
	if req.RebaseCAS && owningDocID != "" {
		rebased, rerr := b.rebaseDocCAS(ctx, owningDocID)
		if rerr != nil {
			return nil, rerr
		}
		res.CASRebased = rebased
	}
	return res, nil
}

func (b *Backend) Attrs(ctx context.Context, req backend.AttrsRequest) (*backend.AttrsResult, error) {
	switch req.Action {
	case "get":
		attrs, err := b.Client.GetBlockAttrs(ctx, req.ID)
		if err != nil {
			return nil, err
		}
		return &backend.AttrsResult{Backend: b.Name(), ID: req.ID, Attrs: attrs}, nil
	case "set":
		if err := b.Client.SetBlockAttrs(ctx, req.ID, req.Attrs); err != nil {
			return nil, err
		}
		return &backend.AttrsResult{Backend: b.Name(), ID: req.ID, Updated: req.Attrs}, nil
	default:
		return nil, fmt.Errorf("unsupported attrs action %q", req.Action)
	}
}

func (b *Backend) SQL(ctx context.Context, stmt string) ([]map[string]any, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(stmt)), "select") {
		return nil, fmt.Errorf("sql only permits read-only SELECT statements")
	}
	return b.Client.SQL(ctx, stmt)
}

// -- internal helpers -------------------------------------------------------

func (b *Backend) findDocBySource(ctx context.Context, sourceKey, notebookID string) (string, error) {
	stmt := fmt.Sprintf(
		"SELECT b.id FROM blocks b JOIN attributes a ON b.id = a.block_id WHERE b.type = 'd' AND a.name = '%s' AND a.value = '%s'",
		cas.AttrSource, escSQL(sourceKey),
	)
	if notebookID != "" {
		stmt += fmt.Sprintf(" AND b.box = '%s'", escSQL(notebookID))
	}
	stmt += " LIMIT 2"
	rows, err := b.Client.SQL(ctx, stmt)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return asStr(rows[0]["id"]), nil
}

func (b *Backend) readCanonicalRemoteMD(ctx context.Context, docID string) (string, string, error) {
	exp, err := b.Client.ExportMDContent(ctx, docID)
	if err != nil {
		return "", "", err
	}
	title := ""
	if exp.HPath != "" {
		parts := strings.Split(strings.TrimRight(exp.HPath, "/"), "/")
		title = parts[len(parts)-1]
	}
	body := cas.StripExportedTitle(exp.Content, title)
	return exp.HPath, cas.NormalizeMarkdown(body), nil
}

func (b *Backend) childBlockPreviews(ctx context.Context, docID string, limit int) ([]backend.BlockPreview, error) {
	children, err := b.Client.GetChildBlocks(ctx, docID)
	if err != nil {
		return nil, err
	}
	if len(children) > limit {
		children = children[:limit]
	}
	out := make([]backend.BlockPreview, 0, len(children))
	for _, ch := range children {
		out = append(out, backend.BlockPreview{
			ID:      ch.ID,
			Type:    ch.Type,
			Subtype: ch.SubType,
			Preview: truncatePreview(ch.Content, 100),
		})
	}
	return out, nil
}

func (b *Backend) replaceDocBodyInPlace(ctx context.Context, docID, markdown string) error {
	oldChildren, err := b.Client.GetChildBlocks(ctx, docID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(markdown) != "" {
		if _, err := b.Client.AppendBlock(ctx, docID, strings.TrimSpace(markdown), "markdown"); err != nil {
			return err
		}
	}
	for _, ch := range oldChildren {
		if ch.ID != "" {
			if err := b.Client.DeleteBlock(ctx, ch.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Backend) stampCASAttrs(
	ctx context.Context,
	docID, sourceKey, localSHA string,
	version int,
	assetsMap map[string]string,
	tags []string,
) (string, string, error) {
	hpath, canonical, err := b.readCanonicalRemoteMD(ctx, docID)
	if err != nil {
		return "", "", err
	}
	baseSHA := cas.SHA256Text(canonical)
	attrs := map[string]string{
		cas.AttrSource:    sourceKey,
		cas.AttrLocalSHA:  localSHA,
		cas.AttrBaseSHA:   baseSHA,
		cas.AttrVersion:   strconv.Itoa(version),
		cas.AttrUpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if len(assetsMap) > 0 {
		if raw, err := json.Marshal(assetsMap); err == nil {
			attrs[cas.AttrAssetsMap] = string(raw)
		}
	}
	if len(tags) > 0 {
		attrs["tags"] = strings.Join(tags, ",")
	}
	if err := b.Client.SetBlockAttrs(ctx, docID, attrs); err != nil {
		return "", "", err
	}
	return hpath, baseSHA, nil
}

func (b *Backend) rebaseDocCAS(ctx context.Context, docID string) (*backend.CASRebaseInfo, error) {
	attrs, err := b.Client.GetBlockAttrs(ctx, docID)
	if err != nil {
		return nil, err
	}
	_, canonical, err := b.readCanonicalRemoteMD(ctx, docID)
	if err != nil {
		return nil, err
	}
	newSHA := cas.SHA256Text(canonical)
	ver, _ := strconv.Atoi(attrs[cas.AttrVersion])
	nextVer := ver + 1
	if err := b.Client.SetBlockAttrs(ctx, docID, map[string]string{
		cas.AttrBaseSHA:   newSHA,
		cas.AttrVersion:   strconv.Itoa(nextVer),
		cas.AttrUpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return nil, err
	}
	return &backend.CASRebaseInfo{DocID: docID, Version: nextVer, BaseSHA256: newSHA}, nil
}

func (b *Backend) rewriteAndUploadAssets(
	ctx context.Context,
	mdText, baseDir string,
	existing map[string]string,
	dryRun bool,
) (string, map[string]string, []backend.UploadedAsset, error) {
	assetsMap := map[string]string{}
	for k, v := range existing {
		assetsMap[k] = v
	}
	var uploaded []backend.UploadedAsset
	var uploadErr error

	rewritten := replaceMarkdownImages(mdText, func(alt, target, titlePart, full string) string {
		if uploadErr != nil {
			return full
		}
		low := strings.ToLower(target)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") ||
			strings.HasPrefix(low, "data:") || strings.HasPrefix(low, "#") {
			return full
		}
		clean := strings.Trim(target, "<>")
		clean, _, _ = strings.Cut(clean, "#")
		clean, _, _ = strings.Cut(clean, "?")
		candidate := filepath.Join(baseDir, clean)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			// Not present on local disk (e.g., already-uploaded SiYuan assets/... path): keep untouched.
			return full
		}
		raw, err := os.ReadFile(candidate)
		if err != nil {
			uploadErr = err
			return full
		}
		hash := cas.SHA256Bytes(raw)
		remotePath, ok := assetsMap[hash]
		if !ok {
			if dryRun {
				remotePath = "assets/<dry-run:" + filepath.Base(candidate) + ">"
				uploaded = append(uploaded, backend.UploadedAsset{Local: candidate, Remote: remotePath, SHA256: hash[:12]})
			} else {
				rp, err := b.Client.UploadAsset(ctx, candidate, "/assets/")
				if err != nil {
					uploadErr = err
					return full
				}
				remotePath = rp
				assetsMap[hash] = rp
				uploaded = append(uploaded, backend.UploadedAsset{Local: candidate, Remote: rp, SHA256: hash[:12]})
			}
		}
		return fmt.Sprintf("![%s](%s%s)", alt, remotePath, titlePart)
	})
	return rewritten, assetsMap, uploaded, uploadErr
}

func escSQL(v string) string { return strings.ReplaceAll(v, "'", "''") }

func asStr(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func truncatePreview(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}
