// Package backend defines the unified platform-agnostic interface implemented by
// every document backend (SiYuan Note, Feishu/Lark Docs & Wiki, etc.).
package backend

import "context"

// Backend defines the Mode A (CAS full sync) + Mode B (surgical incremental patch) contract.
type Backend interface {
	Name() string
	Status(ctx context.Context) (*StatusResult, error)
	ListContainers(ctx context.Context, includeClosed bool) ([]Container, error)
	Search(ctx context.Context, req SearchRequest) (*SearchResult, error)

	// Mode A: CAS-safe full synchronization & diff
	SyncMarkdown(ctx context.Context, req SyncRequest) (*SyncResult, error)
	DiffMarkdown(ctx context.Context, req DiffRequest) (*DiffResult, error)

	// Mode B: Surgical block inspection & patching
	Outline(ctx context.Context, docID string, maxBlocks int) (*OutlineResult, error)
	Read(ctx context.Context, targetID, mode string) (*ReadResult, error)
	Patch(ctx context.Context, req PatchRequest) (*PatchResult, error)

	// Attributes & optional SQL escape hatch
	Attrs(ctx context.Context, req AttrsRequest) (*AttrsResult, error)
	SQL(ctx context.Context, stmt string) ([]map[string]any, error)
}

type StatusResult struct {
	Backend string         `json:"backend"`
	OK      bool           `json:"ok"`
	Version string         `json:"version,omitempty"`
	Detail  map[string]any `json:"detail,omitempty"`
}

type Container struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	Closed bool   `json:"closed,omitempty"`
}

type SearchRequest struct {
	Kind      string // containers | docs | blocks
	Query     string
	Container string
	Limit     int
}

type SearchItem struct {
	ID        string `json:"id"`
	RootID    string `json:"root_id,omitempty"`
	Container string `json:"container,omitempty"`
	Path      string `json:"path,omitempty"`
	Title     string `json:"title,omitempty"`
	Type      string `json:"type,omitempty"`
	URL       string `json:"url,omitempty"`
	Preview   string `json:"preview,omitempty"`
	Updated   string `json:"updated,omitempty"`
}

type SearchResult struct {
	Backend    string       `json:"backend"`
	Kind       string       `json:"kind"`
	Containers []Container  `json:"containers,omitempty"`
	Results    []SearchItem `json:"results,omitempty"`
}

type SyncRequest struct {
	FilePath        string
	Container       string // SiYuan notebook ID/name, or Feishu parent_token / "my_library"
	TargetPath      string // SiYuan hPath, or Feishu document title
	DocID           string
	SourceKey       string
	DryRun          bool
	Force           bool
	Adopt           bool
	KeepFrontmatter bool
	SyncTags        bool
}

type UploadedAsset struct {
	Local  string `json:"local"`
	Remote string `json:"remote"`
	SHA256 string `json:"sha256"`
}

type BlockPreview struct {
	ID      string `json:"id"`
	Type    string `json:"type,omitempty"`
	Subtype string `json:"subtype,omitempty"`
	Preview string `json:"preview"`
}

type SyncResult struct {
	Backend            string          `json:"backend"`
	Status             string          `json:"status"` // created | updated | unchanged | dry_run | conflict | untracked | adopted
	DocID              string          `json:"doc_id"`
	URL                string          `json:"url,omitempty"`
	ContainerID        string          `json:"container_id,omitempty"`
	TargetPath         string          `json:"target_path,omitempty"`
	SourceKey          string          `json:"source_key"`
	Version            int             `json:"version"`
	RevisionID         int             `json:"revision_id,omitempty"`
	LocalSHA256        string          `json:"local_sha256,omitempty"`
	RemoteSHA256       string          `json:"remote_sha256,omitempty"`
	ExpectedBaseSHA256 string          `json:"expected_base_sha256,omitempty"`
	UploadedAssets     []UploadedAsset `json:"uploaded_assets,omitempty"`
	Diff               string          `json:"diff,omitempty"`
	Blocks             []BlockPreview  `json:"blocks,omitempty"`
	Message            string          `json:"message,omitempty"`
	Forced             bool            `json:"forced,omitempty"`
}

type DiffRequest struct {
	FilePath        string
	Container       string
	TargetPath      string
	DocID           string
	SourceKey       string
	KeepFrontmatter bool
}

type DiffResult struct {
	Backend            string `json:"backend"`
	Exists             bool   `json:"exists"`
	DocID              string `json:"doc_id,omitempty"`
	URL                string `json:"url,omitempty"`
	TargetPath         string `json:"target_path,omitempty"`
	CASState           string `json:"cas_state,omitempty"`
	Version            int    `json:"version,omitempty"`
	RevisionID         int    `json:"revision_id,omitempty"`
	ExpectedRevisionID int    `json:"expected_revision_id,omitempty"`
	LocalSHA256        string `json:"local_sha256"`
	RemoteSHA256       string `json:"remote_sha256,omitempty"`
	ExpectedBaseSHA256 string `json:"expected_base_sha256,omitempty"`
	Diff               string `json:"diff,omitempty"`
}

type HeadingItem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Subtype string `json:"subtype,omitempty"`
	Depth   int    `json:"depth,omitempty"`
}

type CASMeta struct {
	Source      string `json:"source,omitempty"`
	Version     int    `json:"version"`
	RevisionID  int    `json:"revision_id,omitempty"`
	BaseSHA256  string `json:"base_sha256,omitempty"`
	LocalSHA256 string `json:"local_sha256,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type OutlineResult struct {
	Backend    string         `json:"backend"`
	DocID      string         `json:"doc_id"`
	Title      string         `json:"title,omitempty"`
	Path       string         `json:"path,omitempty"`
	URL        string         `json:"url,omitempty"`
	RevisionID int            `json:"revision_id,omitempty"`
	Headings   []HeadingItem  `json:"headings,omitempty"`
	ChildCount int            `json:"child_count,omitempty"`
	Truncated  bool           `json:"truncated,omitempty"`
	Children   []BlockPreview `json:"children,omitempty"`
	RawOutline string         `json:"raw_outline,omitempty"`
	CAS        CASMeta        `json:"cas"`
}

type ReadResult struct {
	Backend    string            `json:"backend"`
	ID         string            `json:"id"`
	Mode       string            `json:"mode"`
	Path       string            `json:"path,omitempty"`
	Title      string            `json:"title,omitempty"`
	URL        string            `json:"url,omitempty"`
	RevisionID int               `json:"revision_id,omitempty"`
	SHA256     string            `json:"sha256"`
	Content    string            `json:"content"`
	Attrs      map[string]string `json:"attrs,omitempty"`
}

type PatchRequest struct {
	Action              string // update | insert_after | insert_before | append | prepend | delete | str_replace
	DocID               string // Required for Feishu; optional helper for SiYuan rebase_cas
	TargetID            string // Block ID (or parent/doc ID for append/prepend)
	EndTargetID         string // Optional range end block ID (Feishu block_replace / block_delete)
	Pattern             string // For str_replace (Feishu)
	Markdown            string
	Format              string // markdown (default) | xml (Feishu DocxXML)
	ExpectedBlockSHA256 string
	ExpectedRevisionID  int
	RebaseCAS           bool
}

type CASRebaseInfo struct {
	DocID      string `json:"doc_id"`
	Version    int    `json:"version"`
	RevisionID int    `json:"revision_id,omitempty"`
	BaseSHA256 string `json:"base_sha256"`
}

type PatchResult struct {
	Backend             string         `json:"backend"`
	Status              string         `json:"status"` // ok | conflict
	Action              string         `json:"action"`
	DocID               string         `json:"doc_id,omitempty"`
	TargetID            string         `json:"target_id,omitempty"`
	CreatedIDs          []string       `json:"created_ids,omitempty"`
	NewRevisionID       int            `json:"new_revision_id,omitempty"`
	NewBlockSHA256      string         `json:"new_block_sha256,omitempty"`
	ExpectedBlockSHA256 string         `json:"expected_block_sha256,omitempty"`
	ActualBlockSHA256   string         `json:"actual_block_sha256,omitempty"`
	CurrentContent      string         `json:"current_content,omitempty"`
	Warnings            []string       `json:"warnings,omitempty"`
	CASRebased          *CASRebaseInfo `json:"cas_rebased,omitempty"`
	Message             string         `json:"message,omitempty"`
}

type AttrsRequest struct {
	Action string // get | set
	ID     string
	Attrs  map[string]string
}

type AttrsResult struct {
	Backend string            `json:"backend"`
	ID      string            `json:"id"`
	Attrs   map[string]string `json:"attrs,omitempty"`
	Updated map[string]string `json:"updated,omitempty"`
}
