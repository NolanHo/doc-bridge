// Package cas provides platform-agnostic Compare-And-Swap (CAS) hashing,
// Markdown canonicalization, frontmatter parsing, and unified diff helpers.
package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	AttrSource    = "custom-sync-source"
	AttrLocalSHA  = "custom-sync-local-sha256"
	AttrBaseSHA   = "custom-sync-base-sha256"
	AttrVersion   = "custom-sync-version"
	AttrUpdatedAt = "custom-sync-updated-at"
	AttrAssetsMap = "custom-sync-assets"
)

type State string

const (
	StateMatch     State = "match"
	StateConflict  State = "conflict"
	StateUntracked State = "untracked"
)

type CheckResult struct {
	State             State
	CurrentRemoteSHA  string
	ExpectedBaseSHA   string
	CurrentRevisionID int
	ExpectedRevision  int
	RemoteVersion     int
	RemoteMD          string
	Diff              string
}

type Frontmatter struct {
	Title  string
	Tags   []string
	Fields map[string]string
}

var frontmatterRe = regexp.MustCompile(`(?s)\A---\r?\n(.*?)\r?\n---(?:\r?\n|\z)`)

// NormalizeMarkdown canonicalizes CRLF/CR, trims trailing whitespace on every line,
// and removes leading/trailing blank lines for deterministic CAS hashing.
func NormalizeMarkdown(text string) string {
	s := strings.ReplaceAll(text, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	rawLines := strings.Split(s, "\n")
	lines := make([]string, len(rawLines))
	for i, l := range rawLines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	start := 0
	for start < len(lines) && lines[start] == "" {
		start++
	}
	end := len(lines)
	for end > start && lines[end-1] == "" {
		end--
	}
	if start >= end {
		return ""
	}
	return strings.Join(lines[start:end], "\n") + "\n"
}

func SHA256Text(text string) string {
	sum := sha256.Sum256([]byte(NormalizeMarkdown(text)))
	return hex.EncodeToString(sum[:])
}

func SHA256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SplitFrontmatter extracts simple YAML frontmatter (key: value and inline list tags)
// without external YAML dependencies.
func SplitFrontmatter(raw string) (Frontmatter, string) {
	fm := Frontmatter{Fields: map[string]string{}}
	loc := frontmatterRe.FindStringSubmatchIndex(raw)
	if loc == nil {
		return fm, raw
	}
	block := raw[loc[2]:loc[3]]
	for _, line := range strings.Split(block, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		idx := strings.IndexByte(s, ':')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(s[:idx])
		v := strings.TrimSpace(s[idx+1:])
		if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
			inner := v[1 : len(v)-1]
			var items []string
			for _, part := range strings.Split(inner, ",") {
				it := strings.Trim(strings.TrimSpace(part), `"'`)
				if it != "" {
					items = append(items, it)
				}
			}
			if k == "tags" {
				fm.Tags = items
			}
			fm.Fields[k] = strings.Join(items, ",")
		} else {
			unquoted := strings.Trim(v, `"'`)
			fm.Fields[k] = unquoted
			if k == "title" {
				fm.Title = unquoted
			}
		}
	}
	return fm, raw[loc[1]:]
}

// StripExportedTitle removes exported YAML frontmatter (e.g. SiYuan volatile lastmod)
// and an optional leading `# <docTitle>` H1 line so CAS hashes pure document body.
func StripExportedTitle(exportedMD, docTitle string) string {
	s := strings.ReplaceAll(exportedMD, "\r\n", "\n")
	_, s = SplitFrontmatter(s)
	s = strings.TrimLeft(s, "\n")
	if docTitle = strings.TrimSpace(docTitle); docTitle != "" {
		first, rest, found := strings.Cut(s, "\n")
		if strings.TrimSpace(first) == "# "+docTitle {
			if !found {
				return ""
			}
			return strings.TrimLeft(rest, "\n")
		}
	}
	return s
}

// EvaluateAttrs compares live remote canonical Markdown against stored CAS attributes.
func EvaluateAttrs(attrs map[string]string, remoteMD, localMD, remoteLabel string) CheckResult {
	expectedSHA := strings.TrimSpace(attrs[AttrBaseSHA])
	ver, _ := strconv.Atoi(strings.TrimSpace(attrs[AttrVersion]))
	return Evaluate(expectedSHA, 0, ver, remoteMD, 0, localMD, remoteLabel)
}

// Evaluate checks both canonical SHA-256 and optional server-side revision ID.
// If expectedRev > 0 and liveRev > 0, BOTH revision and content hash must match.
func Evaluate(
	expectedBaseSHA string,
	expectedRev int,
	remoteVersion int,
	remoteMD string,
	liveRev int,
	localMD string,
	remoteLabel string,
) CheckResult {
	currentSHA := SHA256Text(remoteMD)
	expectedBaseSHA = strings.TrimSpace(expectedBaseSHA)

	if expectedBaseSHA == "" && expectedRev <= 0 {
		diff := ""
		if localMD != "" {
			diff = UnifiedDiff(remoteMD, localMD, remoteLabel, "local", 120)
		}
		return CheckResult{
			State:             StateUntracked,
			CurrentRemoteSHA:  currentSHA,
			ExpectedBaseSHA:   "",
			CurrentRevisionID: liveRev,
			ExpectedRevision:  expectedRev,
			RemoteVersion:     remoteVersion,
			RemoteMD:          remoteMD,
			Diff:              diff,
		}
	}

	shaMatch := expectedBaseSHA == "" || currentSHA == expectedBaseSHA
	revMatch := expectedRev <= 0 || liveRev <= 0 || liveRev == expectedRev
	if shaMatch && revMatch {
		return CheckResult{
			State:             StateMatch,
			CurrentRemoteSHA:  currentSHA,
			ExpectedBaseSHA:   expectedBaseSHA,
			CurrentRevisionID: liveRev,
			ExpectedRevision:  expectedRev,
			RemoteVersion:     remoteVersion,
			RemoteMD:          remoteMD,
		}
	}

	diff := ""
	if localMD != "" {
		diff = UnifiedDiff(remoteMD, localMD, remoteLabel, "local", 120)
	}
	return CheckResult{
		State:             StateConflict,
		CurrentRemoteSHA:  currentSHA,
		ExpectedBaseSHA:   expectedBaseSHA,
		CurrentRevisionID: liveRev,
		ExpectedRevision:  expectedRev,
		RemoteVersion:     remoteVersion,
		RemoteMD:          remoteMD,
		Diff:              diff,
	}
}

// UnifiedDiff produces a concise unified diff using LCS without external deps.
func UnifiedDiff(remoteMD, localMD, fromLabel, toLabel string, maxLines int) string {
	a := splitNonEmptyLines(NormalizeMarkdown(remoteMD))
	b := splitNonEmptyLines(NormalizeMarkdown(localMD))
	if equalSlices(a, b) {
		return ""
	}
	if fromLabel == "" {
		fromLabel = "remote"
	}
	if toLabel == "" {
		toLabel = "local"
	}

	// Guard LCS DP size on huge documents to stay fast and memory-bounded.
	if len(a)*len(b) > 2_000_000 {
		return fmt.Sprintf("--- %s\n+++ %s\n@@ large document diff omitted (remote=%d lines, local=%d lines) @@\n",
			fromLabel, toLabel, len(a), len(b))
	}

	type op struct {
		kind byte // ' ', '-', '+'
		text string
	}
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var ops []op
	i, j := 0, 0
	for i < m && j < n {
		if a[i] == b[j] {
			ops = append(ops, op{' ', a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, op{'-', a[i]})
			i++
		} else {
			ops = append(ops, op{'+', b[j]})
			j++
		}
	}
	for ; i < m; i++ {
		ops = append(ops, op{'-', a[i]})
	}
	for ; j < n; j++ {
		ops = append(ops, op{'+', b[j]})
	}

	// Keep context window of 3 lines around changes.
	const ctx = 3
	keep := make([]bool, len(ops))
	for idx, o := range ops {
		if o.kind != ' ' {
			lo := idx - ctx
			if lo < 0 {
				lo = 0
			}
			hi := idx + ctx + 1
			if hi > len(ops) {
				hi = len(ops)
			}
			for k := lo; k < hi; k++ {
				keep[k] = true
			}
		}
	}

	var out []string
	out = append(out, "--- "+fromLabel, "+++ "+toLabel)
	inHunk := false
	for idx, o := range ops {
		if !keep[idx] {
			inHunk = false
			continue
		}
		if !inHunk {
			out = append(out, "@@")
			inHunk = true
		}
		out = append(out, string(o.kind)+o.text)
	}

	if maxLines > 0 && len(out) > maxLines {
		omitted := len(out) - maxLines
		out = append(out[:maxLines], fmt.Sprintf("... (%d more diff lines omitted)", omitted))
	}
	return strings.Join(out, "\n") + "\n"
}

func splitNonEmptyLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
