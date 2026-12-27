// Package cli implements the unified `doc-bridge` command-line interface.
package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/NolanHo/doc-bridge/internal/backend"
	"github.com/NolanHo/doc-bridge/internal/mcp"
)

func Run(ctx context.Context, reg *backend.Registry, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(reg)
		return 0
	}

	// Parse optional leading global flags: --backend <name>
	backendName := "siyuan"
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "--backend" || args[0] == "-b" {
			if len(args) < 2 {
				return failErr(fmt.Errorf("%s requires a value", args[0]))
			}
			backendName = args[1]
			args = args[2:]
		} else if strings.HasPrefix(args[0], "--backend=") {
			backendName = strings.TrimPrefix(args[0], "--backend=")
			args = args[1:]
		} else if args[0] == "--version" || args[0] == "-v" {
			fmt.Printf("doc-bridge %s\n", mcp.ServerVersion)
			return 0
		} else {
			break
		}
	}
	if len(args) == 0 {
		printUsage(reg)
		return 0
	}

	cmd := args[0]
	subArgs := args[1:]

	if cmd == "mcp" {
		srv := mcp.NewServer(reg)
		if err := srv.ServeStdio(ctx); err != nil {
			return failErr(err)
		}
		return 0
	}

	// Allow `--backend` after subcommand too for ergonomic CLI usage.
	fs := flag.NewFlagSet("doc-bridge "+cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	bFlag := fs.String("backend", backendName, "Backend: siyuan | feishu")
	asJSON := fs.Bool("json", false, "Output structured JSON")

	switch cmd {
	case "status":
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.Status(ctx)
		if err != nil {
			return failErr(err)
		}
		emitJSON(res)
		return 0

	case "containers", "notebooks", "spaces":
		includeAll := fs.Bool("all", false, "Include closed containers")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		items, err := b.ListContainers(ctx, *includeAll)
		if err != nil {
			return failErr(err)
		}
		if *asJSON {
			emitJSON(items)
		} else {
			for _, it := range items {
				closed := ""
				if it.Closed {
					closed = " [closed]"
				}
				fmt.Printf("%s  %s (%s)%s\n", it.ID, it.Name, it.Type, closed)
			}
		}
		return 0

	case "list", "index", "ls":
		container := fs.String("container", "", "SiYuan notebook (empty=all); Feishu: my_library (default), drive, wiki space_id, or folder_token")
		nbAlias := fs.String("notebook", "", "Alias for --container")
		parentID := fs.String("parent", "", "Optional parent folder/node token (Feishu) or hPath prefix (SiYuan)")
		depth := fs.Int("depth", 1, "Tree depth (1 = direct children, up to 5)")
		limit := fs.Int("limit", 100, "Max items (default 100, max 500)")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.ListDocs(ctx, backend.ListRequest{
			Container: firstNonEmpty(*container, *nbAlias),
			ParentID:  *parentID,
			Depth:     *depth,
			Limit:     *limit,
		})
		if err != nil {
			return failErr(err)
		}
		if *asJSON {
			emitJSON(res)
		} else {
			for _, it := range res.Items {
				childMark := ""
				if it.HasChild {
					childMark = "/"
				}
				extra := "id=" + it.ID
				if it.NodeToken != "" {
					extra += " node=" + it.NodeToken
				}
				label := firstNonEmpty(it.Path, it.Name)
				fmt.Printf("[%-8s] %s%s  (%s)\n", it.Type, label, childMark, extra)
			}
			if res.Truncated {
				fmt.Fprintf(os.Stderr, "... truncated at %d items (use --limit or --parent to narrow)\n", res.Total)
			}
		}
		return 0

	case "search":
		kind := fs.String("kind", "docs", "containers | docs | blocks")
		query := fs.String("query", "", "Search keyword")
		container := fs.String("container", "", "Optional container filter")
		limit := fs.Int("limit", 15, "Max results")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		q := *query
		if q == "" && fs.NArg() > 0 {
			q = fs.Arg(0)
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.Search(ctx, backend.SearchRequest{Kind: *kind, Query: q, Container: *container, Limit: *limit})
		if err != nil {
			return failErr(err)
		}
		emitJSON(res)
		return 0

	case "push":
		container := fs.String("container", "", "Target notebook/space/folder ID or name")
		nbAlias := fs.String("notebook", "", "Alias for --container")
		targetPath := fs.String("target-path", "", "SiYuan hPath or Feishu document title")
		hpathAlias := fs.String("hpath", "", "Alias for --target-path")
		docID := fs.String("doc-id", "", "Explicit target document ID")
		sourceKey := fs.String("source-key", "", "Stable source key for CAS tracking")
		dryRun := fs.Bool("dry-run", false, "Preview CAS state without writing")
		force := fs.Bool("force", false, "Bypass CAS conflict protection")
		adopt := fs.Bool("adopt", false, "Record CAS baseline on untracked doc without overwriting")
		keepFM := fs.Bool("keep-frontmatter", false, "Preserve YAML frontmatter in body")
		noTags := fs.Bool("no-tags", false, "Skip syncing frontmatter tags")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		if fs.NArg() < 1 {
			return failErr(fmt.Errorf("usage: doc-bridge push [--backend siyuan|feishu] <file.md> --container <id|name>"))
		}
		ctr := firstNonEmpty(*container, *nbAlias)
		tp := firstNonEmpty(*targetPath, *hpathAlias)
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.SyncMarkdown(ctx, backend.SyncRequest{
			FilePath:        fs.Arg(0),
			Container:       ctr,
			TargetPath:      tp,
			DocID:           *docID,
			SourceKey:       *sourceKey,
			DryRun:          *dryRun,
			Force:           *force,
			Adopt:           *adopt,
			KeepFrontmatter: *keepFM,
			SyncTags:        !*noTags,
		})
		if err != nil {
			return failErr(err)
		}
		emitJSON(res)
		if res.Status == "conflict" || res.Status == "untracked" {
			return 2
		}
		return 0

	case "diff":
		container := fs.String("container", "", "Target container ID or name")
		nbAlias := fs.String("notebook", "", "Alias for --container")
		targetPath := fs.String("target-path", "", "SiYuan hPath or Feishu title")
		hpathAlias := fs.String("hpath", "", "Alias for --target-path")
		docID := fs.String("doc-id", "", "Explicit target document ID")
		sourceKey := fs.String("source-key", "", "Stable source key")
		keepFM := fs.Bool("keep-frontmatter", false, "Preserve YAML frontmatter")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		if fs.NArg() < 1 {
			return failErr(fmt.Errorf("usage: doc-bridge diff <file.md> [--container ...] [--doc-id ...]"))
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.DiffMarkdown(ctx, backend.DiffRequest{
			FilePath:        fs.Arg(0),
			Container:       firstNonEmpty(*container, *nbAlias),
			TargetPath:      firstNonEmpty(*targetPath, *hpathAlias),
			DocID:           *docID,
			SourceKey:       *sourceKey,
			KeepFrontmatter: *keepFM,
		})
		if err != nil {
			return failErr(err)
		}
		if *asJSON {
			emitJSON(res)
		} else {
			fmt.Printf("backend=%s exists=%v cas_state=%s doc_id=%s rev=%d\n", res.Backend, res.Exists, res.CASState, res.DocID, res.RevisionID)
			if res.Diff != "" {
				fmt.Print(res.Diff)
			}
		}
		if res.CASState == "conflict" || res.CASState == "untracked" {
			return 2
		}
		return 0

	case "pull":
		outPath := fs.String("out", "", "Write exported Markdown to local file (enables reverse CAS protection)")
		downloadAssets := fs.Bool("download-assets", false, "Download remote images/media locally and rewrite links")
		assetsDir := fs.String("assets-dir", "", "Local directory for downloaded assets (default: <out_dir>/assets)")
		track := fs.Bool("track", false, "Record bidirectional CAS baseline so subsequent push tracks this file")
		withFM := fs.Bool("with-frontmatter", false, "Prepend YAML frontmatter (title, source_backend, source_doc_id)")
		force := fs.Bool("force", false, "Override local reverse-CAS conflict protection")
		dryRun := fs.Bool("dry-run", false, "Preview reverse-CAS state and diff without writing")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		if fs.NArg() < 1 {
			return failErr(fmt.Errorf("usage: doc-bridge pull <doc_id_or_url> [--out file.md] [--download-assets] [--track]"))
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.PullMarkdown(ctx, backend.PullRequest{
			DocID:           fs.Arg(0),
			OutPath:         *outPath,
			AssetsDir:       *assetsDir,
			DownloadAssets:  *downloadAssets,
			Track:           *track,
			WithFrontmatter: *withFM,
			Force:           *force,
			DryRun:          *dryRun,
		})
		if err != nil {
			return failErr(err)
		}
		if *outPath != "" || *asJSON {
			emitJSON(res)
		} else {
			fmt.Print(res.Content)
		}
		if res.Status == "conflict" || res.Status == "untracked" {
			return 2
		}
		return 0

	case "outline":
		maxBlocks := fs.Int("max-blocks", 60, "Max child blocks to list")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		if fs.NArg() < 1 {
			return failErr(fmt.Errorf("usage: doc-bridge outline <doc_id>"))
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.Outline(ctx, fs.Arg(0), *maxBlocks)
		if err != nil {
			return failErr(err)
		}
		emitJSON(res)
		return 0

	case "read":
		mode := fs.String("mode", "raw", "raw | kramdown | xml | markdown")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		if fs.NArg() < 1 {
			return failErr(fmt.Errorf("usage: doc-bridge read <id> [--mode raw|markdown]"))
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.Read(ctx, fs.Arg(0), *mode)
		if err != nil {
			return failErr(err)
		}
		if *asJSON {
			emitJSON(res)
		} else {
			fmt.Println(res.Content)
		}
		return 0

	case "patch":
		docID := fs.String("doc-id", "", "Owning document ID")
		endID := fs.String("end-target-id", "", "Optional range end block ID")
		pattern := fs.String("pattern", "", "Pattern for Feishu str_replace")
		markdown := fs.String("markdown", "", "Markdown/XML content (or '-' to read stdin)")
		format := fs.String("format", "markdown", "markdown | xml")
		expectedSHA := fs.String("expected-sha", "", "Expected block SHA-256 (block CAS)")
		expectedRev := fs.Int("expected-rev", 0, "Expected Feishu revision_id")
		rebaseCAS := fs.Bool("rebase-cas", false, "Refresh doc CAS baseline after patch")
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		if fs.NArg() < 1 {
			return failErr(fmt.Errorf("usage: doc-bridge patch <action> [target_id] [flags]"))
		}
		action := fs.Arg(0)
		targetID := ""
		if fs.NArg() >= 2 {
			targetID = fs.Arg(1)
		}
		md := *markdown
		if md == "-" {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				return failErr(err)
			}
			md = string(raw)
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.Patch(ctx, backend.PatchRequest{
			Action:              action,
			DocID:               *docID,
			TargetID:            targetID,
			EndTargetID:         *endID,
			Pattern:             *pattern,
			Markdown:            md,
			Format:              *format,
			ExpectedBlockSHA256: *expectedSHA,
			ExpectedRevisionID:  *expectedRev,
			RebaseCAS:           *rebaseCAS,
		})
		if err != nil {
			return failErr(err)
		}
		emitJSON(res)
		if res.Status == "conflict" {
			return 2
		}
		return 0

	case "attrs":
		if err := fs.Parse(subArgs); err != nil {
			return 2
		}
		if fs.NArg() < 2 {
			return failErr(fmt.Errorf("usage: doc-bridge attrs <get|set> <id> [k=v ...]"))
		}
		action := fs.Arg(0)
		id := fs.Arg(1)
		kv := map[string]string{}
		for _, pair := range fs.Args()[2:] {
			k, v, ok := strings.Cut(pair, "=")
			if ok {
				kv[k] = v
			}
		}
		b, err := reg.Get(*bFlag)
		if err != nil {
			return failErr(err)
		}
		res, err := b.Attrs(ctx, backend.AttrsRequest{Action: action, ID: id, Attrs: kv})
		if err != nil {
			return failErr(err)
		}
		emitJSON(res)
		return 0

	default:
		return failErr(fmt.Errorf("unknown subcommand %q (run 'doc-bridge --help')", cmd))
	}
}

func emitJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func failErr(err error) int {
	b, _ := json.Marshal(map[string]string{"error": err.Error()})
	fmt.Fprintln(os.Stderr, string(b))
	return 1
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func printUsage(reg *backend.Registry) {
	fmt.Fprintf(os.Stderr, `doc-bridge %s — CAS-safe Markdown sync + slim MCP server (backends: %s)

Usage:
  doc-bridge [--backend siyuan|feishu] <command> [flags]

Commands:
  mcp          Start the ultra-slim 8-tool Stdio MCP server (supports both siyuan & feishu)
  status       Check backend connectivity and auth/version
  containers   List notebooks (siyuan) or my_library / drive / wiki spaces (feishu)
  list         List document/folder name index (Feishu my_library/drive/wiki or SiYuan notebooks)
  search       Search documents or blocks by keyword
  push         Mode A: CAS-safe full in-place Markdown sync (exit 2 on CAS conflict)
  diff         Compare local Markdown against remote doc without writing
  pull         Reverse Mode A: pull remote doc to local Markdown (reverse-CAS, --download-assets, --track)
  outline      Mode B: Get heading tree, child block IDs, revision_id, and CAS state
  read         Mode B: Read lossless Kramdown/XML or Markdown + SHA-256
  patch        Mode B: Surgical block patch with block/revision CAS & optional --rebase-cas
  attrs        Get/set document or block custom attributes / CAS metadata
`, mcp.ServerVersion, strings.Join(reg.Names(), ", "))
}
