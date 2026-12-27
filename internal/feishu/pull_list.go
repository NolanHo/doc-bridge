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
	feishuImgTagRe        = regexp.MustCompile(`<(?:img|image)\b[^>]*\btoken="([^"]+)"[^>]*(?:/>|>\s*</(?:img|image)>)`)
	feishuWhiteboardTagRe = regexp.MustCompile(`<whiteboard\b[^>]*\btoken="([^"]+)"[^>]*(?:/>|>\s*</whiteboard>)`)
	feishuFileURLRe       = regexp.MustCompile(`https://(?:[a-zA-Z0-9.-]+\.)?(?:feishu\.cn|larksuite\.com|larkoffice\.com)/file/([A-Za-z0-9_-]+)`)
	feishuDigitsRe        = regexp.MustCompile(`^\d{10,}$`)
)

// ListDocs builds a file/document name index for Feishu:
//   - container="" or "my_library": lists the user's personal Wiki Library (`wiki +node-list --space-id my_library`)
//   - container="drive" or "my_space": lists the user's personal Drive root (`drive files list`)
//   - container=<numeric space_id>: lists nodes in that Wiki Space
//   - container=<folder_token>: lists items in that Drive folder
// Supports recursive tree walk up to Depth (default 1, max 5).
func (b *Backend) ListDocs(ctx context.Context, req backend.ListRequest) (*backend.ListResult, error) {
	depth := req.Depth
	if depth <= 0 {
		depth = 1
	}
	if depth > 5 {
		depth = 5
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	ctr := strings.TrimSpace(req.Container)
	if ctr == "" {
		ctr = "my_library"
	}

	var items []backend.IndexEntry
	truncated := false

	isDrive := ctr == "drive" || ctr == "my_space" || (ctr != "my_library" && !feishuDigitsRe.MatchString(ctr))
	if isDrive {
		rootFolder := req.ParentID
		if ctr != "drive" && ctr != "my_space" && rootFolder == "" {
			rootFolder = ctr
		}
		var walkDrive func(folderTok, pathPrefix string, curDepth int) error
		walkDrive = func(folderTok, pathPrefix string, curDepth int) error {
			files, hasMore, err := b.Client.ListDriveFiles(ctx, folderTok, min(limit, 200))
			if err != nil {
				return err
			}
			if hasMore {
				truncated = true
			}
			for _, f := range files {
				if len(items) >= limit {
					truncated = true
					return nil
				}
				fullPath := pathPrefix + "/" + f.Name
				items = append(items, backend.IndexEntry{
					ID:        f.Token,
					ParentID:  f.ParentToken,
					Container: ctr,
					Name:      f.Name,
					Path:      fullPath,
					Type:      f.Type,
					URL:       f.URL,
					HasChild:  f.Type == "folder",
					Updated:   f.ModifiedTime,
				})
				if f.Type == "folder" && curDepth < depth && len(items) < limit {
					if err := walkDrive(f.Token, fullPath, curDepth+1); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := walkDrive(rootFolder, "", 1); err != nil {
			return nil, err
		}
	} else {
		var walkWiki func(parentNode, pathPrefix string, curDepth int) error
		walkWiki = func(parentNode, pathPrefix string, curDepth int) error {
			nodes, hasMore, err := b.Client.ListWikiNodes(ctx, ctr, parentNode, min(limit, 50))
			if err != nil {
				return err
			}
			if hasMore {
				truncated = true
			}
			for _, n := range nodes {
				if len(items) >= limit {
					truncated = true
					return nil
				}
				fullPath := pathPrefix + "/" + n.Title
				items = append(items, backend.IndexEntry{
					ID:        firstNonEmpty(n.ObjToken, n.NodeToken),
					NodeToken: n.NodeToken,
					ParentID:  n.ParentNodeToken,
					Container: firstNonEmpty(n.SpaceID, ctr),
					Name:      n.Title,
					Path:      fullPath,
					Type:      n.ObjType,
					HasChild:  n.HasChild,
				})
				if n.HasChild && curDepth < depth && len(items) < limit {
					if err := walkWiki(n.NodeToken, fullPath, curDepth+1); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := walkWiki(req.ParentID, "", 1); err != nil {
			return nil, err
		}
	}

	return &backend.ListResult{
		Backend:   b.Name(),
		Container: ctr,
		ParentID:  req.ParentID,
		Depth:     depth,
		Total:     len(items),
		Truncated: truncated,
		Items:     items,
	}, nil
}

// PullMarkdown exports a Feishu Docx/Wiki document (by ID or URL) into local Markdown
// with reverse-CAS local overwrite protection, optional media localization, and --track baseline.
func (b *Backend) PullMarkdown(ctx context.Context, req backend.PullRequest) (*backend.PullResult, error) {
	if strings.TrimSpace(req.DocID) == "" {
		return nil, fmt.Errorf("doc_id (or Feishu URL) is required for feishu pull")
	}

	fetched, err := b.Client.FetchDoc(ctx, req.DocID, FetchOptions{DocFormat: "markdown", Detail: "simple"})
	if err != nil {
		return nil, err
	}
	docID := firstNonEmpty(fetched.DocumentID, req.DocID)
	title := fetched.Title
	remoteBody := canonicalFeishuMD(fetched.Content, title)
	remoteSHA := cas.SHA256Text(remoteBody)

	entry, hasEntry, _ := b.Ledger.GetByDocID(b.Name(), docID)

	if strings.TrimSpace(req.OutPath) == "" {
		content := remoteBody
		if req.WithFrontmatter {
			content = renderFeishuFrontmatter(docID, title, firstNonEmpty(fetched.URL, entry.URL), fetched.RevisionID) + content
		}
		return &backend.PullResult{
			Backend:      b.Name(),
			Status:       "pulled",
			DocID:        docID,
			Title:        title,
			URL:          firstNonEmpty(fetched.URL, entry.URL),
			RevisionID:   fetched.RevisionID,
			Version:      entry.Version,
			RemoteSHA256: remoteSHA,
			Content:      content,
		}, nil
	}

	absOut, err := filepath.Abs(req.OutPath)
	if err != nil {
		return nil, err
	}

	// Reverse CAS check on existing local Markdown file.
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

		if existingLocalSHA == remoteSHA && !req.DownloadAssets && !req.Force {
			return &backend.PullResult{
				Backend:      b.Name(),
				Status:       "unchanged",
				DocID:        docID,
				Title:        title,
				URL:          firstNonEmpty(fetched.URL, entry.URL),
				OutPath:      absOut,
				RevisionID:   fetched.RevisionID,
				Version:      entry.Version,
				RemoteSHA256: remoteSHA,
				LocalSHA256:  existingLocalSHA,
				Message:      "Local Markdown already matches remote Feishu document; skipped write.",
			}, nil
		}

		if !req.Force {
			if !hasEntry || strings.TrimSpace(entry.LocalSHA256) == "" {
				return &backend.PullResult{
					Backend:      b.Name(),
					Status:       "untracked",
					DocID:        docID,
					Title:        title,
					URL:          firstNonEmpty(fetched.URL, entry.URL),
					OutPath:      absOut,
					RevisionID:   fetched.RevisionID,
					Version:      entry.Version,
					RemoteSHA256: remoteSHA,
					LocalSHA256:  existingLocalSHA,
					Diff:         cas.UnifiedDiff(existingNorm, remoteBody, "local", "feishu", 120),
					Message:      "Target local file exists without a CAS baseline for this Feishu doc. Pass force=true to overwrite.",
				}, nil
			}
			if existingLocalSHA != entry.LocalSHA256 {
				return &backend.PullResult{
					Backend:      b.Name(),
					Status:       "conflict",
					DocID:        docID,
					Title:        title,
					URL:          firstNonEmpty(fetched.URL, entry.URL),
					OutPath:      absOut,
					RevisionID:   fetched.RevisionID,
					Version:      entry.Version,
					RemoteSHA256: remoteSHA,
					LocalSHA256:  existingLocalSHA,
					Diff:         cas.UnifiedDiff(existingNorm, remoteBody, "local", "feishu", 120),
					Message:      "Local Markdown has unsynced edits (reverse CAS mismatch). Merge first or pass force=true to overwrite.",
				}, nil
			}
		}
	}

	finalBody := remoteBody
	var downloaded []backend.UploadedAsset
	if req.DownloadAssets {
		assetsDir := req.AssetsDir
		if assetsDir == "" {
			assetsDir = filepath.Join(filepath.Dir(absOut), "assets")
		}
		var derr error
		finalBody, downloaded, derr = b.downloadFeishuMedia(ctx, remoteBody, filepath.Dir(absOut), assetsDir, req.DryRun)
		if derr != nil {
			return nil, derr
		}
	}

	outContent := finalBody
	if req.WithFrontmatter {
		outContent = renderFeishuFrontmatter(docID, title, firstNonEmpty(fetched.URL, entry.URL), fetched.RevisionID) + finalBody
	}
	localSHA := cas.SHA256Text(finalBody)

	if req.DryRun {
		return &backend.PullResult{
			Backend:          b.Name(),
			Status:           "dry_run",
			DocID:            docID,
			Title:            title,
			URL:              firstNonEmpty(fetched.URL, entry.URL),
			OutPath:          absOut,
			RevisionID:       fetched.RevisionID,
			Version:          entry.Version,
			RemoteSHA256:     remoteSHA,
			LocalSHA256:      localSHA,
			DownloadedAssets: downloaded,
			Message:          "Would write remote Feishu Markdown to local file.",
		}, nil
	}

	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(absOut, []byte(outContent), 0o644); err != nil {
		return nil, err
	}

	tracked := false
	nextVer := entry.Version
	if req.Track {
		if nextVer == 0 {
			nextVer = 1
		}
		newEntry := cas.LedgerEntry{
			Backend:      b.Name(),
			SourceKey:    absOut,
			ContainerID:  entry.ContainerID,
			TargetPath:   title,
			DocID:        docID,
			URL:          firstNonEmpty(fetched.URL, entry.URL),
			BaseSHA256:   remoteSHA,
			LocalSHA256:  localSHA,
			BaseRevision: fetched.RevisionID,
			Version:      nextVer,
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
		if err := b.Ledger.Put(newEntry); err != nil {
			return nil, err
		}
		tracked = true
	}

	return &backend.PullResult{
		Backend:          b.Name(),
		Status:           "pulled",
		DocID:            docID,
		Title:            title,
		URL:              firstNonEmpty(fetched.URL, entry.URL),
		OutPath:          absOut,
		RevisionID:       fetched.RevisionID,
		Version:          nextVer,
		RemoteSHA256:     remoteSHA,
		LocalSHA256:      localSHA,
		DownloadedAssets: downloaded,
		Tracked:          tracked,
		Message:          "Pulled Feishu document to local Markdown.",
	}, nil
}

func (b *Backend) downloadFeishuMedia(
	ctx context.Context,
	mdText, outDir, assetsDir string,
	dryRun bool,
) (string, []backend.UploadedAsset, error) {
	var downloaded []backend.UploadedAsset
	var dlErr error
	cache := map[string]string{} // "mediaType:token" -> relative path

	fetchOne := func(tok, mediaType string) (string, bool) {
		key := mediaType + ":" + tok
		if rel, ok := cache[key]; ok {
			return rel, true
		}
		targetBase := filepath.Join(assetsDir, tok)
		if dryRun {
			downloaded = append(downloaded, backend.UploadedAsset{Local: targetBase, Remote: tok})
			rel, err := filepath.Rel(outDir, targetBase)
			if err != nil {
				rel = targetBase
			}
			rel = filepath.ToSlash(rel)
			cache[key] = rel
			return rel, true
		}
		if err := os.MkdirAll(assetsDir, 0o755); err != nil {
			dlErr = err
			return "", false
		}
		saved, err := b.Client.DownloadMedia(ctx, tok, mediaType, targetBase)
		if err != nil {
			dlErr = err
			return "", false
		}
		hash := ""
		if raw, rerr := os.ReadFile(saved); rerr == nil && len(raw) > 0 {
			hash = cas.SHA256Bytes(raw)[:12]
		}
		rel, rerr := filepath.Rel(outDir, saved)
		if rerr != nil {
			rel = saved
		}
		rel = filepath.ToSlash(rel)
		cache[key] = rel
		downloaded = append(downloaded, backend.UploadedAsset{Local: saved, Remote: tok, SHA256: hash})
		return rel, true
	}

	replaceTag := func(re *regexp.Regexp, mediaType, altPrefix string, text string) string {
		return re.ReplaceAllStringFunc(text, func(full string) string {
			if dlErr != nil {
				return full
			}
			m := re.FindStringSubmatch(full)
			if len(m) < 2 {
				return full
			}
			rel, ok := fetchOne(m[1], mediaType)
			if !ok {
				return full
			}
			return fmt.Sprintf("![%s](%s)", altPrefix, rel)
		})
	}

	out := replaceTag(feishuImgTagRe, "media", "image", mdText)
	out = replaceTag(feishuWhiteboardTagRe, "whiteboard", "whiteboard", out)
	// lark-cli docs +fetch renders embedded images as ![alt](https://feishu.cn/file/<token>).
	out = feishuFileURLRe.ReplaceAllStringFunc(out, func(full string) string {
		if dlErr != nil {
			return full
		}
		m := feishuFileURLRe.FindStringSubmatch(full)
		if len(m) < 2 {
			return full
		}
		rel, ok := fetchOne(m[1], "media")
		if !ok {
			return full
		}
		return rel
	})
	return out, downloaded, dlErr
}

func renderFeishuFrontmatter(docID, title, url string, revID int) string {
	var sb strings.Builder
	sb.WriteString("---\n")
	if title != "" {
		sb.WriteString("title: " + title + "\n")
	}
	sb.WriteString("source_backend: feishu\n")
	sb.WriteString("source_doc_id: " + docID + "\n")
	if url != "" {
		sb.WriteString("source_url: " + url + "\n")
	}
	if revID > 0 {
		sb.WriteString(fmt.Sprintf("source_revision: %d\n", revID))
	}
	sb.WriteString("---\n\n")
	return sb.String()
}
