package cas

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// LedgerEntry persists CAS baseline metadata for backends that do not expose
// arbitrary hidden custom attributes on remote documents (e.g. Feishu/Lark Docx).
type LedgerEntry struct {
	Backend       string            `json:"backend"`
	SourceKey     string            `json:"source_key"`
	ContainerID   string            `json:"container_id,omitempty"`
	TargetPath    string            `json:"target_path,omitempty"`
	DocID         string            `json:"doc_id"`
	URL           string            `json:"url,omitempty"`
	BaseSHA256    string            `json:"base_sha256"`
	LocalSHA256   string            `json:"local_sha256"`
	BaseRevision  int               `json:"base_revision,omitempty"`
	Version       int               `json:"version"`
	UpdatedAt     string            `json:"updated_at"`
	Assets        map[string]string `json:"assets,omitempty"`
	ExtraMetadata map[string]string `json:"extra_metadata,omitempty"`
}

type ledgerFile struct {
	SchemaVersion int                    `json:"schema_version"`
	Entries       map[string]LedgerEntry `json:"entries"` // key: "<backend>:<doc_id>"
}

// Ledger is an atomic JSON file store for CAS metadata.
type Ledger struct {
	mu   sync.Mutex
	path string
}

func DefaultLedgerPath() string {
	if p := os.Getenv("DOC_BRIDGE_STATE_FILE"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".doc-bridge-state.json"
	}
	return filepath.Join(home, ".config", "doc-bridge", "state.json")
}

func NewLedger(path string) *Ledger {
	if path == "" {
		path = DefaultLedgerPath()
	}
	return &Ledger{path: path}
}

func (l *Ledger) Path() string { return l.path }

func ledgerKey(backend, docID string) string {
	return backend + ":" + docID
}

func (l *Ledger) loadUnlocked() (*ledgerFile, error) {
	data, err := os.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &ledgerFile{SchemaVersion: 1, Entries: map[string]LedgerEntry{}}, nil
		}
		return nil, err
	}
	var lf ledgerFile
	if err := json.Unmarshal(data, &lf); err != nil {
		return nil, err
	}
	if lf.Entries == nil {
		lf.Entries = map[string]LedgerEntry{}
	}
	if lf.SchemaVersion == 0 {
		lf.SchemaVersion = 1
	}
	return &lf, nil
}

func (l *Ledger) saveUnlocked(lf *ledgerFile) error {
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

func (l *Ledger) GetByDocID(backend, docID string) (LedgerEntry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lf, err := l.loadUnlocked()
	if err != nil {
		return LedgerEntry{}, false, err
	}
	e, ok := lf.Entries[ledgerKey(backend, docID)]
	return e, ok, nil
}

func (l *Ledger) FindBySource(backend, sourceKey string) (LedgerEntry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lf, err := l.loadUnlocked()
	if err != nil {
		return LedgerEntry{}, false, err
	}
	for _, e := range lf.Entries {
		if e.Backend == backend && e.SourceKey == sourceKey && e.DocID != "" {
			return e, true, nil
		}
	}
	return LedgerEntry{}, false, nil
}

func (l *Ledger) Put(entry LedgerEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	lf, err := l.loadUnlocked()
	if err != nil {
		return err
	}
	lf.Entries[ledgerKey(entry.Backend, entry.DocID)] = entry
	return l.saveUnlocked(lf)
}

func (l *Ledger) Delete(backend, docID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	lf, err := l.loadUnlocked()
	if err != nil {
		return err
	}
	delete(lf.Entries, ledgerKey(backend, docID))
	return l.saveUnlocked(lf)
}
