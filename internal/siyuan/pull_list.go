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

// ListDocs returns a document index (title + full hPath) for a SiYuan notebook (or all open notebooks).
func (b *Backend) ListDocs(ctx context.Context, req backend.ListRequest) (*backend.ListResult, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	depth := req.Depth
	if depth < 0 {
		depth = 0
	}

	clauses := []string{"type = 'd'"}
	resolvedNB := ""
	if strings.TrimSpace(req.Container) != "" {
		nbID, err := b.Client.ResolveNotebookID(ctx, req.Container)
		if err != nil {
			return nil, err
		}
		resolvedNB = nbID
		clauses = append(clauses, fmt.Sprintf("box = '%s'", escSQL(nbID)))
	}
	prefix := strings.TrimSpace(req.ParentID)
	if prefix != "" {
		if !strings.HasPrefix(prefix, "/") {
			prefix = "/" + prefix
		}
		prefix = strings.TrimRight(prefix, "/")
		clauses = append(clauses, fmt.Sprintf("(hpath = '%s' OR hpath LIKE '%s/%%')", escSQL(prefix), escSQL(prefix)))
	}

	stmt := fmt.Sprintf(
		"SELECT id, box, hpath, content, updated FROM blocks WHERE %s ORDER BY box ASC, hpath ASC LIMIT %d",
		strings.Join(clauses, " AND "), limit+1,
	)
	rows, err := b.Client.SQL(ctx, stmt)
	if err != nil {
		return nil, err
	}

	nbNames := map[string]string{}
	if nbs, err := b.Client.ListNotebooks(ctx, true); err == nil {
		for _, nb := range nbs {
			nbNames[nb.ID] = nb.Name
		}
	}

	prefixDepth := 0
	if prefix != "" {
		prefixDepth = strings.Count(prefix, "/")
	}

	var items []backend.IndexEntry
	truncated := len(rows) > limit
	if truncated {
		rows = rows[:limit]
	}
	for _, r := range rows {
		hp := asStr(r["hpath"])
		if depth > 0 {
			relDepth := strings.Count(hp, "/") - prefixDepth
			if relDepth > depth {
				continue
			}
		}
		boxID := asStr(r["box"])
		boxLabel := nbNames[boxID]
		if boxLabel == "" {
			boxLabel = boxID
		}
		items = append(items, backend.IndexEntry{
			ID:        asStr(r["id"]),
			Container: boxLabel,
			Name:      asStr(r["content"]),
			Path:      hp,
			Type:      "doc",
			Updated:   asStr(r["updated"]),
		})
	}

	return &backend.ListResult{
		Backend:   b.Name(),
		Container: resolvedNB,
		ParentID:  prefix,
		Depth:     depth,
		Total:     len(items),
		Truncated: truncated,
		Items:     items,
	}, nil
}

// PullMarkdown exports a SiYuan document to local Markdown with optional asset localization,
// reverse-CAS local overwrite protection, and bidirectional CAS tracking (--track).
func (b *Backend) PullMarkdown(ctx context.Context, req backend.PullRequest) (*backend.PullResult, error) {
	if strings.TrimSpace(req.DocID) == "" {
		return nil, fmt.Errorf("doc_id is required for siyuan pull")
	}

	attrs, err := b.Client.GetBlockAttrs(ctx, req.DocID)
	if err != nil {
		return nil, err
	}
	hpath, remoteBody, err := b.readCanonicalRemoteMD(ctx, req.DocID)
	if err != nil {
		return nil, err
	}
	remoteSHA := cas.SHA256Text(remoteBody)
	title := ""
	if hpath != "" {
		parts := strings.Split(strings.TrimRight(hpath, "/"), "/")
		title = parts[len(parts)-1]
	}
	ver, _ := strconv.Atoi(attrs[cas.AttrVersion])

	// In-memory export when OutPath is omitted.
	if strings.TrimSpace(req.OutPath) == "" {
		content := remoteBody
		if req.WithFrontmatter {
			content = renderPullFrontmatter("siyuan", req.DocID, title, hpath, attrs["tags"]) + content
		}
		return &backend.PullResult{
			Backend:      b.Name(),
			Status:       "pulled",
			DocID:        req.DocID,
			Title:        title,
			Path:         hpath,
			Version:      ver,
			RemoteSHA256: remoteSHA,
			Content:      content,
		}, nil
	}

	absOut, err := filepath.Abs(req.OutPath)
	if err != nil {
		return nil, err
	}

	// Reverse CAS protection: refuse to overwrite locally modified files unless --force.
	var existingBytes []byte
	fileExists := false
	if raw, rerr := os.ReadFile(absOut); rerr == nil {
		existingBytes = raw
		fileExists = true
	}

	if fileExists {
		_, existingBody := cas.SplitFrontmatter(string(existingBytes))
		existingNorm := cas.NormalizeMarkdown(strings.TrimLeft(existingBody, "\n"))
		existingLocalSHA := cas.SHA256Text(existingNorm)
		expectedLocalSHA := strings.TrimSpace(attrs[cas.AttrLocalSHA])

		if existingLocalSHA == remoteSHA && !req.DownloadAssets && !req.Force {
			return &backend.PullResult{
				Backend:      b.Name(),
				Status:       "unchanged",
				DocID:        req.DocID,
				Title:        title,
				Path:         hpath,
				OutPath:      absOut,
				Version:      ver,
				RemoteSHA256: remoteSHA,
				LocalSHA256:  existingLocalSHA,
				Message:      "Local Markdown already matches remote SiYuan document; skipped write.",
			}, nil
		}

		if !req.Force {
			if expectedLocalSHA == "" {
				return &backend.PullResult{
					Backend:      b.Name(),
					Status:       "untracked",
					DocID:        req.DocID,
					Title:        title,
					Path:         hpath,
					OutPath:      absOut,
					Version:      ver,
					RemoteSHA256: remoteSHA,
					LocalSHA256:  existingLocalSHA,
					Diff:         cas.UnifiedDiff(existingNorm, remoteBody, "local", "siyuan", 120),
					Message:      "Target local file exists without a CAS baseline for this SiYuan doc. Pass force=true to overwrite.",
				}, nil
			}
			if existingLocalSHA != expectedLocalSHA {
				return &backend.PullResult{
					Backend:      b.Name(),
					Status:       "conflict",
					DocID:        req.DocID,
					Title:        title,
					Path:         hpath,
					OutPath:      absOut,
					Version:      ver,
					RemoteSHA256: remoteSHA,
					LocalSHA256:  existingLocalSHA,
					Diff:         cas.UnifiedDiff(existingNorm, remoteBody, "local", "siyuan", 120),
					Message:      "Local Markdown has unsynced edits (reverse CAS mismatch). Merge first or pass force=true to overwrite.",
				}, nil
			}
		}
	}

	// Download SiYuan assets locally if requested.
	finalBody := remoteBody
	var downloaded []backend.UploadedAsset
	assetsMap := map[string]string{}
	if rawMap := attrs[cas.AttrAssetsMap]; rawMap != "" {
		_ = json.Unmarshal([]byte(rawMap), &assetsMap)
	}
	if req.DownloadAssets {
		assetsDir := req.AssetsDir
		if assetsDir == "" {
			assetsDir = filepath.Join(filepath.Dir(absOut), "assets")
		}
		var derr error
		finalBody, downloaded, assetsMap, derr = b.downloadRemoteAssets(ctx, remoteBody, filepath.Dir(absOut), assetsDir, assetsMap, req.DryRun)
		if derr != nil {
			return nil, derr
		}
	}

	outContent := finalBody
	if req.WithFrontmatter {
		outContent = renderPullFrontmatter("siyuan", req.DocID, title, hpath, attrs["tags"]) + finalBody
	}
	localSHA := cas.SHA256Text(finalBody)

	if req.DryRun {
		return &backend.PullResult{
			Backend:          b.Name(),
			Status:           "dry_run",
			DocID:            req.DocID,
			Title:            title,
			Path:             hpath,
			OutPath:          absOut,
			Version:          ver,
			RemoteSHA256:     remoteSHA,
			LocalSHA256:      localSHA,
			DownloadedAssets: downloaded,
			Message:          "Would write remote SiYuan Markdown to local file.",
		}, nil
	}

	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(absOut, []byte(outContent), 0o644); err != nil {
		return nil, err
	}

	tracked := false
	nextVer := ver
	if req.Track {
		if nextVer == 0 {
			nextVer = 1
		}
		newAttrs := map[string]string{
			cas.AttrSource:    absOut,
			cas.AttrLocalSHA:  localSHA,
			cas.AttrBaseSHA:   remoteSHA,
			cas.AttrVersion:   strconv.Itoa(nextVer),
			cas.AttrUpdatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		if len(assetsMap) > 0 {
			if raw, err := json.Marshal(assetsMap); err == nil {
				newAttrs[cas.AttrAssetsMap] = string(raw)
			}
		}
		if err := b.Client.SetBlockAttrs(ctx, req.DocID, newAttrs); err != nil {
			return nil, err
		}
		tracked = true
	}

	return &backend.PullResult{
		Backend:          b.Name(),
		Status:           "pulled",
		DocID:            req.DocID,
		Title:            title,
		Path:             hpath,
		OutPath:          absOut,
		Version:          nextVer,
		RemoteSHA256:     remoteSHA,
		LocalSHA256:      localSHA,
		DownloadedAssets: downloaded,
		Tracked:          tracked,
		Message:          "Pulled SiYuan document to local Markdown.",
	}, nil
}

func (b *Backend) downloadRemoteAssets(
	ctx context.Context,
	mdText, outDir, assetsDir string,
	existing map[string]string,
	dryRun bool,
) (string, []backend.UploadedAsset, map[string]string, error) {
	assetsMap := map[string]string{}
	for k, v := range existing {
		assetsMap[k] = v
	}
	var downloaded []backend.UploadedAsset
	var dlErr error

	rewritten := mdImageRe.ReplaceAllStringFunc(mdText, func(full string) string {
		if dlErr != nil {
			return full
		}
		m := mdImageRe.FindStringSubmatch(full)
		if len(m) < 4 {
			return full
		}
		alt, target, titlePart := m[1], m[2], m[3]
		clean := strings.Trim(target, "<>")
		clean, _, _ = strings.Cut(clean, "#")
		clean, _, _ = strings.Cut(clean, "?")
		low := strings.ToLower(clean)
		if !strings.HasPrefix(low, "assets/") && !strings.HasPrefix(low, "/assets/") {
			return full
		}
		relAsset := strings.TrimLeft(clean, "/")
		fileName := filepath.Base(relAsset)
		localDest := filepath.Join(assetsDir, fileName)
		relLink, rerr := filepath.Rel(outDir, localDest)
		if rerr != nil {
			relLink = filepath.ToSlash(localDest)
		} else {
			relLink = filepath.ToSlash(relLink)
		}

		if dryRun {
			downloaded = append(downloaded, backend.UploadedAsset{Local: localDest, Remote: relAsset})
			return fmt.Sprintf("![%s](%s%s)", alt, relLink, titlePart)
		}

		raw, err := b.Client.GetFile(ctx, "/data/"+relAsset)
		if err != nil {
			dlErr = err
			return full
		}
		if err := os.MkdirAll(assetsDir, 0o755); err != nil {
			dlErr = err
			return full
		}
		if err := os.WriteFile(localDest, raw, 0o644); err != nil {
			dlErr = err
			return full
		}
		hash := cas.SHA256Bytes(raw)
		assetsMap[hash] = relAsset
		downloaded = append(downloaded, backend.UploadedAsset{Local: localDest, Remote: relAsset, SHA256: hash[:12]})
		return fmt.Sprintf("![%s](%s%s)", alt, relLink, titlePart)
	})

	return rewritten, downloaded, assetsMap, dlErr
}

func renderPullFrontmatter(backendName, docID, title, path, tags string) string {
	var sb strings.Builder
	sb.WriteString("---\n")
	if title != "" {
		sb.WriteString("title: " + title + "\n")
	}
	sb.WriteString("source_backend: " + backendName + "\n")
	sb.WriteString("source_doc_id: " + docID + "\n")
	if path != "" {
		sb.WriteString("source_path: " + path + "\n")
	}
	if strings.TrimSpace(tags) != "" {
		sb.WriteString("tags: [" + tags + "]\n")
	}
	sb.WriteString("---\n\n")
	return sb.String()
}
