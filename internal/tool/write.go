package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pi-go/internal/fsutil"
)

const writeDiffMaxFileBytes = 256 * 1024

// WriteTool creates or overwrites files, creating parent directories automatically.
type WriteTool struct {
	cwd    string
	locker *fileLocker
}

// NewWriteTool creates a WriteTool anchored at cwd.
func NewWriteTool(cwd string, locker *fileLocker) *WriteTool {
	if locker == nil {
		locker = newFileLocker()
	}
	return &WriteTool{cwd: cwd, locker: locker}
}

func (t *WriteTool) Name() string          { return "write" }
func (t *WriteTool) PromptSnippet() string { return "Create or overwrite files" }

func (t *WriteTool) FileOps(args map[string]any) FileOp {
	if p, _ := args["path"].(string); p != "" {
		return FileOp{Modified: []string{p}}
	}
	return FileOp{}
}

func (t *WriteTool) SummarizeArgs(args map[string]any) string {
	p, _ := args["path"].(string)
	return p
}
func (t *WriteTool) PromptGuidelines() []string {
	return []string{"Use write only for new files or complete rewrites."}
}

func (t *WriteTool) Description() string {
	return "Write content to a file. Creates the file if it doesn't exist, overwrites if it does. Automatically creates parent directories."
}

func (t *WriteTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to write (relative or absolute)",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Content to write to the file",
			},
		},
		"required": []string{"path", "content"},
	}
}

type writeArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

func (t *WriteTool) Execute(ctx context.Context, rawArgs json.RawMessage, _ func(string)) (Result, error) {
	var args writeArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{}, fmt.Errorf("invalid write arguments: %w", err)
	}
	if strings.TrimSpace(args.Path) == "" {
		return Result{}, errors.New("path is required")
	}

	if args.Content == nil {
		return Result{}, errors.New("content is required and must be a string")
	}
	content := *args.Content

	absPath := ResolvePath(t.cwd, args.Path)
	unlock := t.locker.Lock(absPath)
	defer unlock()

	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}

	targetPath, err := fsutil.ResolveWriteTarget(absPath)
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return Result{}, fmt.Errorf("create parent directories: %w", err)
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}

	perm := os.FileMode(0o644)
	var diffText string
	if info, err := os.Stat(targetPath); err == nil && !info.IsDir() {
		perm = info.Mode().Perm()
		if info.Size() <= writeDiffMaxFileBytes && len(content) <= writeDiffMaxFileBytes && strings.IndexByte(content, 0) == -1 {
			if oldBytes, rerr := os.ReadFile(targetPath); rerr == nil && bytes.IndexByte(oldBytes, 0) == -1 {
				oldNorm := normalizeToLF(strings.TrimPrefix(string(oldBytes), utf8BOM))
				newNorm := normalizeToLF(strings.TrimPrefix(content, utf8BOM))
				if oldNorm != newNorm {
					diffText = generateDisplayDiff(oldNorm, newNorm, 3)
				}
			}
		}
	}
	if err := fsutil.AtomicWriteFile(targetPath, []byte(content), perm); err != nil {
		return Result{}, err
	}

	lines := len(splitLinesForCounting(content))
	return Result{
		Output: fmt.Sprintf("Successfully wrote to %s (%d bytes, %d lines)", args.Path, len(content), lines),
		Diff:   diffText,
		Meta:   map[string]any{"bytes": len(content), "lines": lines},
	}, nil
}
