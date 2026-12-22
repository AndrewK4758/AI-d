package tools

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/sandbox"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

// ResolveWorkspacePath confines relPath strictly inside workspaceRoot,
// rejecting '..' traversal and symlink escapes.
func ResolveWorkspacePath(workspaceRoot, relPath string) (string, error) {
	if strings.TrimSpace(workspaceRoot) == "" {
		return "", errors.New("workspace_root is empty")
	}
	absRoot, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		absRoot, err = filepath.Abs(workspaceRoot)
		if err != nil {
			return "", err
		}
	}
	target := relPath
	if !filepath.IsAbs(target) {
		target = filepath.Join(absRoot, target)
	}
	cleanTarget := filepath.Clean(target)
	if resolved, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		cleanTarget = resolved
	} else {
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
				cleanTarget = filepath.Join(parts...)
				break
			}
		}
	}
	rel, err := filepath.Rel(absRoot, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace root %q", relPath, absRoot)
	}
	return cleanTarget, nil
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
}

type GlobResult struct {
	Matches []string `json:"matches"`
}

type SearchArgs struct {
	Query string `json:"query"`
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
	Command   string `json:"command"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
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
	Sandbox         sandbox.Driver
	ArtifactService artifact.Service
	MemoryService   memory.Service
	Scanner         *guard.Scanner
	AppName         string
	UserID          string
	SessionID       string
	OnStepsUpdated  func(steps []StepItem)
}

// BuildWorkspaceTools constructs the M2 native tool pack confined to WorkspaceRoot.
func BuildWorkspaceTools(opts PackOptions) ([]tool.Tool, error) {
	readTool, err := functiontool.New(functiontool.Config{
		Name:        "fs_read",
		Description: "Read a workspace-confined file with optional line range and SHA-256 digest.",
	}, func(ctx agent.Context, args ReadArgs) (ReadResult, error) {
		full, err := ResolveWorkspacePath(opts.WorkspaceRoot, args.Path)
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
		Description: "List files in the workspace matching a glob pattern.",
	}, func(_ agent.Context, args GlobArgs) (GlobResult, error) {
		var matches []string
		err := filepath.WalkDir(opts.WorkspaceRoot, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(opts.WorkspaceRoot, p)
			if rerr != nil {
				return nil
			}
			ok, _ := filepath.Match(args.Pattern, filepath.Base(rel))
			okRel, _ := filepath.Match(args.Pattern, rel)
			if ok || okRel {
				matches = append(matches, rel)
				if len(matches) >= 200 {
					return filepath.SkipAll
				}
			}
			return nil
		})
		return GlobResult{Matches: matches}, err
	})
	if err != nil {
		return nil, err
	}

	searchTool, err := functiontool.New(functiontool.Config{
		Name:        "fs_search",
		Description: "Search for literal text occurrences across workspace files.",
	}, func(_ agent.Context, args SearchArgs) (SearchResult, error) {
		if args.Query == "" {
			return SearchResult{}, errors.New("query is required")
		}
		var matches []string
		_ = filepath.WalkDir(opts.WorkspaceRoot, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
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
			rel, _ := filepath.Rel(opts.WorkspaceRoot, p)
			sc := bufio.NewScanner(bytes.NewReader(raw))
			lineNo := 0
			for sc.Scan() {
				lineNo++
				if strings.Contains(sc.Text(), args.Query) {
					matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, lineNo, sc.Text()))
					if len(matches) >= 100 {
						return filepath.SkipAll
					}
				}
			}
			return nil
		})
		return SearchResult{Matches: matches}, nil
	})
	if err != nil {
		return nil, err
	}

	editTool, err := functiontool.New(functiontool.Config{
		Name:        "fs_edit",
		Description: "Replace exact text inside a workspace file with optional SHA-256 optimistic concurrency check.",
	}, func(_ agent.Context, args EditArgs) (EditResult, error) {
		full, err := ResolveWorkspacePath(opts.WorkspaceRoot, args.Path)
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
		if err := os.WriteFile(full, []byte(updated), 0o644); err != nil {
			return EditResult{}, err
		}
		newSum := sha256.Sum256([]byte(updated))
		return EditResult{Path: args.Path, SHA256: hex.EncodeToString(newSum[:]), Status: "edited"}, nil
	})
	if err != nil {
		return nil, err
	}

	shellTool, err := functiontool.New(functiontool.Config{
		Name:        "shell_exec",
		Description: "Execute a shell command inside the configured OS sandbox (bwrap strict by default).",
	}, func(ctx agent.Context, args ShellArgs) (ShellResult, error) {
		if opts.Sandbox == nil {
			return ShellResult{}, errors.New("sandbox driver unavailable (fail closed)")
		}
		timeout := 30 * time.Second
		if args.TimeoutMS > 0 {
			timeout = time.Duration(args.TimeoutMS) * time.Millisecond
		}
		res, err := opts.Sandbox.Exec(ctx, sandbox.ExecRequest{
			WorkspaceRoot: opts.WorkspaceRoot,
			Command:       args.Command,
			Timeout:       timeout,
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
	return out, nil
}
