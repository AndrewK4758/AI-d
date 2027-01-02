package tools

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/sandbox"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

// ContextDir describes an additional directory granted to workspace tools and the bwrap sandbox.
type ContextDir struct {
	Path     string
	ReadOnly bool
}

func expandHomePrefix(raw string) (string, error) {
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if raw == "~" {
			return home, nil
		}
		return filepath.Join(home, raw[2:]), nil
	}
	return raw, nil
}

func canonicalizePath(p string) string {
	cleanTarget := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		return resolved
	}
	var tail []string
	cur := cleanTarget
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolvedAnc, aerr := filepath.EvalSymlinks(cur); aerr == nil {
			parts := append([]string{resolvedAnc}, tail...)
			return filepath.Join(parts...)
		}
	}
	return cleanTarget
}

func canonicalizeRoot(raw string) (string, error) {
	expanded, err := expandHomePrefix(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	return canonicalizePath(abs), nil
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ResolveAllowedPath confines targetPath to workspaceRoot (read-write) or any
// configured extraDirs, selecting the most-specific matching root to match
// bwrap mount-overlay precedence and enforcing read-only access when requireWrite is true.
func ResolveAllowedPath(workspaceRoot string, extraDirs []ContextDir, targetPath string, requireWrite bool) (string, error) {
	if strings.TrimSpace(workspaceRoot) == "" {
		return "", errors.New("workspace_root is empty")
	}
	wsCanon, err := canonicalizeRoot(workspaceRoot)
	if err != nil {
		return "", err
	}
	type allowedRoot struct {
		path     string
		readOnly bool
	}
	roots := make([]allowedRoot, 0, 1+len(extraDirs))
	roots = append(roots, allowedRoot{path: wsCanon, readOnly: false})
	for _, d := range extraDirs {
		if strings.TrimSpace(d.Path) == "" {
			continue
		}
		canon, cerr := canonicalizeRoot(d.Path)
		if cerr != nil || canon == wsCanon {
			continue
		}
		roots = append(roots, allowedRoot{path: canon, readOnly: d.ReadOnly})
	}

	expandedTarget, err := expandHomePrefix(targetPath)
	if err != nil {
		return "", err
	}
	target := expandedTarget
	if !filepath.IsAbs(target) {
		target = filepath.Join(wsCanon, target)
	}
	cleanTarget := canonicalizePath(target)

	var best *allowedRoot
	for i := range roots {
		r := &roots[i]
		if !isWithinRoot(r.path, cleanTarget) {
			continue
		}
		if best == nil || len(r.path) > len(best.path) {
			best = r
		}
	}
	if best == nil {
		return "", fmt.Errorf("path %q escapes workspace %q and allowed context directories", targetPath, wsCanon)
	}
	if requireWrite && best.readOnly {
		return "", fmt.Errorf("path %q is inside read-only context directory %q", targetPath, best.path)
	}
	return cleanTarget, nil
}

// ResolveWorkspacePath confines relPath strictly inside workspaceRoot,
// rejecting '..' traversal and symlink escapes.
func ResolveWorkspacePath(workspaceRoot, relPath string) (string, error) {
	return ResolveAllowedPath(workspaceRoot, nil, relPath, true)
}

type ReadArgs struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
}

type ReadResult struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	SHA256     string `json:"sha256"`
	Lines      int    `json:"lines"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Offloaded  bool   `json:"offloaded,omitempty"`
}

type GlobArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"`
}

type GlobResult struct {
	Matches []string `json:"matches"`
}

type SearchArgs struct {
	Query string `json:"query"`
	Path  string `json:"path,omitempty"`
}

type SearchResult struct {
	Matches []string `json:"matches"`
}

type EditArgs struct {
	Path           string `json:"path"`
	OldText        string `json:"old_text"`
	NewText        string `json:"new_text"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

type EditResult struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Status string `json:"status"`
}

type ShellArgs struct {
	Command      string `json:"command"`
	TimeoutMS    int    `json:"timeout_ms,omitempty"`
	AllowNetwork bool   `json:"allow_network,omitempty"`
}

type ShellResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	Truncated  bool   `json:"truncated"`
	Profile    string `json:"profile"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Offloaded  bool   `json:"offloaded,omitempty"`
}

type ArtifactReadArgs struct {
	FileName  string `json:"file_name"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	Grep      string `json:"grep,omitempty"`
}

type ArtifactReadResult struct {
	FileName string `json:"file_name"`
	Content  string `json:"content"`
	Lines    int    `json:"lines"`
}

type MemorySearchArgs struct {
	Query string `json:"query"`
}

type MemorySearchResult struct {
	Matches []string `json:"matches"`
}

type StepItem struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}

type UpdateStepsArgs struct {
	Steps []StepItem `json:"steps"`
}

type UpdateStepsResult struct {
	Count  int    `json:"count"`
	Status string `json:"status"`
}

type PackOptions struct {
	WorkspaceRoot   string
	ContextDirs     []ContextDir
	Sandbox         sandbox.Driver
	NetworkGrants   *NetworkGrantStore
	ArtifactService artifact.Service
	MemoryService   memory.Service
	Scanner         *guard.Scanner
	AppName         string
	UserID          string
	SessionID       string
	WebSearch       config.WebSearchConfig
	WebHTTPClient   *http.Client
	OnStepsUpdated  func(steps []StepItem)
}

type walkRoot struct {
	abs     string
	relBase string // empty -> emit absolute paths
}

func resolveWalkRoots(opts PackOptions, scopePath string) ([]walkRoot, error) {
	wsCanon, err := canonicalizeRoot(opts.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(scopePath) != "" {
		resolved, err := ResolveAllowedPath(opts.WorkspaceRoot, opts.ContextDirs, scopePath, false)
		if err != nil {
			return nil, err
		}
		relBase := ""
		if isWithinRoot(wsCanon, resolved) {
			relBase = wsCanon
		}
		return []walkRoot{{abs: resolved, relBase: relBase}}, nil
	}
	roots := []walkRoot{{abs: wsCanon, relBase: wsCanon}}
	for _, d := range opts.ContextDirs {
		if strings.TrimSpace(d.Path) == "" {
			continue
		}
		canon, cerr := canonicalizeRoot(d.Path)
		if cerr != nil {
			continue
		}
		covered := false
		for _, existing := range roots {
			if isWithinRoot(existing.abs, canon) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		roots = append(roots, walkRoot{abs: canon, relBase: ""})
	}
	return roots, nil
}

// BuildWorkspaceTools constructs the M2 native tool pack confined to WorkspaceRoot
// and any explicitly configured ContextDirs.
func BuildWorkspaceTools(opts PackOptions) ([]tool.Tool, error) {
	readTool, err := functiontool.New(functiontool.Config{
		Name:        "fs_read",
		Description: "Read a file inside the primary workspace or configured context directories with optional line range and SHA-256 digest.",
	}, func(ctx agent.Context, args ReadArgs) (ReadResult, error) {
		full, err := ResolveAllowedPath(opts.WorkspaceRoot, opts.ContextDirs, args.Path, false)
		if err != nil {
			return ReadResult{}, err
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			return ReadResult{}, err
		}
		sum := sha256.Sum256(raw)
		lines := strings.Split(string(raw), "\n")
		start := args.StartLine
		if start <= 0 {
			start = 1
		}
		end := args.EndLine
		if end <= 0 || end > len(lines) {
			end = len(lines)
		}
		if start > len(lines) {
			return ReadResult{Path: args.Path, SHA256: hex.EncodeToString(sum[:]), Lines: len(lines)}, nil
		}
		content := strings.Join(lines[start-1:end], "\n")
		preview, artFile, offloaded, oerr := OffloadIfOversized(ctx, opts.ArtifactService, opts.Scanner, opts.AppName, opts.UserID, opts.SessionID, "fs_read", content)
		if oerr != nil {
			return ReadResult{}, oerr
		}
		return ReadResult{
			Path:       args.Path,
			Content:    preview,
			SHA256:     hex.EncodeToString(sum[:]),
			Lines:      len(lines),
			ArtifactID: artFile,
			Offloaded:  offloaded,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	globTool, err := functiontool.New(functiontool.Config{
		Name:        "fs_glob",
		Description: "List files matching a glob pattern across the workspace and configured context directories (or inside optional path).",
	}, func(_ agent.Context, args GlobArgs) (GlobResult, error) {
		roots, err := resolveWalkRoots(opts, args.Path)
		if err != nil {
			return GlobResult{}, err
		}
		var matches []string
		seen := make(map[string]bool)
		for _, wr := range roots {
			_ = filepath.WalkDir(wr.abs, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || d.IsDir() {
					return nil
				}
				if seen[p] {
					return nil
				}
				display := p
				relMatch := p
				if wr.relBase != "" {
					rel, rerr := filepath.Rel(wr.relBase, p)
					if rerr != nil {
						return nil
					}
					display = rel
					relMatch = rel
				}
				ok, _ := filepath.Match(args.Pattern, filepath.Base(p))
				okRel, _ := filepath.Match(args.Pattern, relMatch)
				if ok || okRel {
					seen[p] = true
					matches = append(matches, display)
					if len(matches) >= 200 {
						return filepath.SkipAll
					}
				}
				return nil
			})
			if len(matches) >= 200 {
				break
			}
		}
		return GlobResult{Matches: matches}, nil
	})
	if err != nil {
		return nil, err
	}

	searchTool, err := functiontool.New(functiontool.Config{
		Name:        "fs_search",
		Description: "Search for literal text occurrences across workspace and configured context directories (or inside optional path).",
	}, func(_ agent.Context, args SearchArgs) (SearchResult, error) {
		if args.Query == "" {
			return SearchResult{}, errors.New("query is required")
		}
		roots, err := resolveWalkRoots(opts, args.Path)
		if err != nil {
			return SearchResult{}, err
		}
		var matches []string
		seen := make(map[string]bool)
		for _, wr := range roots {
			_ = filepath.WalkDir(wr.abs, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || d.IsDir() || seen[p] {
					return nil
				}
				info, ierr := d.Info()
				if ierr != nil || info.Size() > 1<<20 {
					return nil
				}
				raw, rerr := os.ReadFile(p)
				if rerr != nil || bytes.IndexByte(raw, 0) >= 0 {
					return nil
				}
				seen[p] = true
				display := p
				if wr.relBase != "" {
					if rel, rerr := filepath.Rel(wr.relBase, p); rerr == nil {
						display = rel
					}
				}
				sc := bufio.NewScanner(bytes.NewReader(raw))
				lineNo := 0
				for sc.Scan() {
					lineNo++
					if strings.Contains(sc.Text(), args.Query) {
						matches = append(matches, fmt.Sprintf("%s:%d: %s", display, lineNo, sc.Text()))
						if len(matches) >= 100 {
							return filepath.SkipAll
						}
					}
				}
				return nil
			})
			if len(matches) >= 100 {
				break
			}
		}
		return SearchResult{Matches: matches}, nil
	})
	if err != nil {
		return nil, err
	}

	editTool, err := functiontool.New(functiontool.Config{
		Name:        "fs_edit",
		Description: "Replace exact text inside a file in the workspace or a read-write context directory with optional SHA-256 optimistic concurrency check.",
	}, func(_ agent.Context, args EditArgs) (EditResult, error) {
		full, err := ResolveAllowedPath(opts.WorkspaceRoot, opts.ContextDirs, args.Path, true)
		if err != nil {
			return EditResult{}, err
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			return EditResult{}, err
		}
		sum := sha256.Sum256(raw)
		curSHA := hex.EncodeToString(sum[:])
		if args.ExpectedSHA256 != "" && args.ExpectedSHA256 != curSHA {
			return EditResult{}, fmt.Errorf("sha256 conflict: got %s, expected %s", curSHA, args.ExpectedSHA256)
		}
		content := string(raw)
		if args.OldText == "" || !strings.Contains(content, args.OldText) {
			return EditResult{}, fmt.Errorf("old_text not found in %s", args.Path)
		}
		updated := strings.Replace(content, args.OldText, args.NewText, 1)
		mode := fs.FileMode(0o644)
		if info, serr := os.Stat(full); serr == nil {
			mode = info.Mode().Perm()
		}
		tmpFile, terr := os.CreateTemp(filepath.Dir(full), ".aid-edit-*")
		if terr != nil {
			return EditResult{}, terr
		}
		tmpPath := tmpFile.Name()
		if _, werr := tmpFile.WriteString(updated); werr != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return EditResult{}, werr
		}
		if cerr := tmpFile.Close(); cerr != nil {
			_ = os.Remove(tmpPath)
			return EditResult{}, cerr
		}
		_ = os.Chmod(tmpPath, mode)
		if rerr := os.Rename(tmpPath, full); rerr != nil {
			_ = os.Remove(tmpPath)
			return EditResult{}, rerr
		}
		newSum := sha256.Sum256([]byte(updated))
		return EditResult{Path: args.Path, SHA256: hex.EncodeToString(newSum[:]), Status: "edited"}, nil
	})
	if err != nil {
		return nil, err
	}

	shellTool, err := functiontool.New(functiontool.Config{
		Name:        "shell_exec",
		Description: "Execute a shell command inside the configured OS sandbox (bwrap strict by default) with primary workspace and configured context directories mounted.",
	}, func(ctx agent.Context, args ShellArgs) (ShellResult, error) {
		if opts.Sandbox == nil {
			return ShellResult{}, errors.New("sandbox driver unavailable (fail closed)")
		}
		allowNet := false
		if args.AllowNetwork {
			if ctx == nil || opts.NetworkGrants == nil || !opts.NetworkGrants.Consume(ctx.FunctionCallID()) {
				return ShellResult{}, errors.New("shell_exec allow_network=true denied: missing network capability grant (fail closed)")
			}
			allowNet = true
		}
		timeout := 30 * time.Second
		if args.TimeoutMS > 0 {
			timeout = time.Duration(args.TimeoutMS) * time.Millisecond
		}
		mounts := make([]sandbox.Mount, 0, len(opts.ContextDirs))
		for _, d := range opts.ContextDirs {
			mounts = append(mounts, sandbox.Mount{Path: d.Path, ReadOnly: d.ReadOnly})
		}
		res, err := opts.Sandbox.Exec(ctx, sandbox.ExecRequest{
			WorkspaceRoot: opts.WorkspaceRoot,
			ExtraMounts:   mounts,
			Command:       args.Command,
			Timeout:       timeout,
			AllowNetwork:  allowNet,
		})
		if err != nil {
			return ShellResult{Stdout: res.Stdout, Stderr: res.Stderr, ExitCode: res.ExitCode, Profile: opts.Sandbox.Profile()}, err
		}
		stdout, artFile, offloaded, oerr := OffloadIfOversized(ctx, opts.ArtifactService, opts.Scanner, opts.AppName, opts.UserID, opts.SessionID, "shell_exec", res.Stdout)
		if oerr != nil {
			return ShellResult{}, oerr
		}
		return ShellResult{
			Stdout:     stdout,
			Stderr:     res.Stderr,
			ExitCode:   res.ExitCode,
			Truncated:  res.Truncated,
			Profile:    opts.Sandbox.Profile(),
			ArtifactID: artFile,
			Offloaded:  offloaded,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	artTool, err := functiontool.New(functiontool.Config{
		Name:        "artifact_read",
		Description: "Read a stored session artifact by filename with optional line range or case-insensitive grep.",
	}, func(ctx agent.Context, args ArtifactReadArgs) (ArtifactReadResult, error) {
		if opts.ArtifactService == nil {
			return ArtifactReadResult{}, errors.New("artifact service not configured")
		}
		resp, err := opts.ArtifactService.Load(ctx, &artifact.LoadRequest{
			AppName:   opts.AppName,
			UserID:    opts.UserID,
			SessionID: opts.SessionID,
			FileName:  args.FileName,
		})
		if err != nil {
			return ArtifactReadResult{}, err
		}
		lines := strings.Split(resp.Part.Text, "\n")
		if strings.TrimSpace(args.Grep) != "" {
			needle := strings.ToLower(args.Grep)
			var hits []string
			for i, ln := range lines {
				if strings.Contains(strings.ToLower(ln), needle) {
					hits = append(hits, fmt.Sprintf("%d: %s", i+1, ln))
					if len(hits) >= 200 {
						break
					}
				}
			}
			return ArtifactReadResult{FileName: args.FileName, Content: strings.Join(hits, "\n"), Lines: len(lines)}, nil
		}
		start := args.StartLine
		if start <= 0 {
			start = 1
		}
		end := args.EndLine
		if end <= 0 || end > len(lines) {
			end = len(lines)
		}
		if start > len(lines) {
			return ArtifactReadResult{FileName: args.FileName, Lines: len(lines)}, nil
		}
		return ArtifactReadResult{
			FileName: args.FileName,
			Content:  strings.Join(lines[start-1:end], "\n"),
			Lines:    len(lines),
		}, nil
	})
	if err != nil {
		return nil, err
	}

	out := []tool.Tool{readTool, globTool, searchTool, editTool, shellTool, artTool}
	if opts.MemoryService != nil {
		memTool, err := functiontool.New(functiontool.Config{
			Name:        "memory_search",
			Description: "Search long-term session memory using hybrid FTS5 keyword and embedding similarity.",
		}, func(ctx agent.Context, args MemorySearchArgs) (MemorySearchResult, error) {
			res, err := opts.MemoryService.SearchMemory(ctx, &memory.SearchRequest{
				AppName: opts.AppName,
				UserID:  opts.UserID,
				Query:   args.Query,
			})
			if err != nil {
				return MemorySearchResult{}, err
			}
			matches := make([]string, 0, len(res.Memories))
			for _, m := range res.Memories {
				if m.Content != nil {
					for _, p := range m.Content.Parts {
						if p != nil && p.Text != "" {
							matches = append(matches, p.Text)
						}
					}
				}
			}
			return MemorySearchResult{Matches: matches}, nil
		})
		if err != nil {
			return nil, err
		}
		out = append(out, memTool)
	}
	stepsTool, err := functiontool.New(functiontool.Config{
		Name:        "update_steps",
		Description: "Publish a concise live progress checklist (up to 12 steps) with status pending, in_progress, done, skipped, or failed.",
	}, func(_ agent.Context, args UpdateStepsArgs) (UpdateStepsResult, error) {
		valid := map[string]bool{
			"pending":     true,
			"in_progress": true,
			"done":        true,
			"skipped":     true,
			"failed":      true,
		}
		if len(args.Steps) > 12 {
			return UpdateStepsResult{}, errors.New("update_steps accepts at most 12 steps")
		}
		cleaned := make([]StepItem, 0, len(args.Steps))
		for _, st := range args.Steps {
			title := strings.TrimSpace(st.Title)
			status := strings.TrimSpace(strings.ToLower(st.Status))
			if title == "" {
				return UpdateStepsResult{}, errors.New("step title cannot be empty")
			}
			if !valid[status] {
				return UpdateStepsResult{}, fmt.Errorf("invalid step status %q", st.Status)
			}
			cleaned = append(cleaned, StepItem{Title: title, Status: status})
		}
		if opts.OnStepsUpdated != nil {
			opts.OnStepsUpdated(cleaned)
		}
		return UpdateStepsResult{Count: len(cleaned), Status: "ok"}, nil
	})
	if err != nil {
		return nil, err
	}
	out = append(out, stepsTool)
	if opts.WebSearch.Enabled {
		webTools, err := buildWebTools(opts)
		if err != nil {
			return nil, err
		}
		out = append(out, webTools...)
	}
	return out, nil
}
