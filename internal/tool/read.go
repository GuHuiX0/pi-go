package tool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ReadTool reads text files with optional 1-indexed line offset and limit.
type ReadTool struct {
	cwd string
}

// NewReadTool creates a ReadTool anchored at cwd.
func NewReadTool(cwd string) *ReadTool {
	return &ReadTool{cwd: cwd}
}

func (t *ReadTool) Name() string          { return "read" }
func (t *ReadTool) PromptSnippet() string { return "Read file contents" }
func (t *ReadTool) PromptGuidelines() []string {
	return []string{"Use read to examine files instead of cat or sed."}
}

func (t *ReadTool) Description() string {
	return fmt.Sprintf(
		"Read the contents of a file. Output is truncated to %d lines or %s (whichever is hit first). Use offset and limit for large files, continuing with offset until complete.",
		DefaultMaxLines,
		FormatSize(DefaultMaxBytes),
	)
}

func (t *ReadTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to read (relative or absolute)",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Line number to start reading from (1-indexed)",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of lines to read",
			},
		},
		"required": []string{"path"},
	}
}

type readArgs struct {
	Path   string `json:"path"`
	Offset *int   `json:"offset,omitempty"`
	Limit  *int   `json:"limit,omitempty"`
}

func (t *ReadTool) Execute(ctx context.Context, rawArgs json.RawMessage, _ func(string)) (Result, error) {
	var args readArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{}, fmt.Errorf("invalid read arguments: %w", err)
	}
	if strings.TrimSpace(args.Path) == "" {
		return Result{}, errors.New("path is required")
	}

	absPath := ResolvePath(t.cwd, args.Path)
	info, err := os.Stat(absPath)
	if err != nil {
		return Result{}, err
	}
	if info.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory, not a file", args.Path)
	}

	f, err := os.Open(absPath)
	if err != nil {
		return Result{}, err
	}
	defer f.Close()

	// Detect binary files by scanning the first 8KB for NUL bytes.
	probe := make([]byte, 8192)
	n, err := f.Read(probe)
	if err != nil && !errors.Is(err, io.EOF) {
		return Result{}, err
	}
	if bytes.IndexByte(probe[:n], 0) != -1 {
		return Result{
			Output: fmt.Sprintf("[Binary file: %s (%s). Cannot display as text.]", args.Path, FormatSize(int(info.Size()))),
		}, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Result{}, err
	}

	startLine := 0
	if args.Offset != nil && *args.Offset > 1 {
		startLine = *args.Offset - 1
	}
	maxUserLines := -1
	if args.Limit != nil {
		if *args.Limit < 0 {
			return Result{}, errors.New("limit must be non-negative")
		}
		maxUserLines = *args.Limit
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var (
		selected       []string
		selectedBytes  int
		totalLines     int
		storedPastCap  bool
		firstLineBytes int
		truncatedBy    string
	)

	for {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		line, rerr := reader.ReadString('\n')
		if len(line) == 0 && errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return Result{}, rerr
		}

		// Strip trailing '\n' (and '\r' if CRLF).
		cleanLine := strings.TrimSuffix(line, "\n")
		cleanLine = strings.TrimSuffix(cleanLine, "\r")

		lineIdx := totalLines
		totalLines++

		inRange := lineIdx >= startLine && (maxUserLines < 0 || lineIdx < startLine+maxUserLines)
		if inRange && !storedPastCap {
			if len(selected) == 0 {
				firstLineBytes = len(cleanLine)
				if firstLineBytes > DefaultMaxBytes {
					truncatedBy = "bytes"
					storedPastCap = true
				}
			}
			if !storedPastCap {
				addBytes := len(cleanLine)
				if len(selected) > 0 {
					addBytes++ // '\n'
				}
				switch {
				case len(selected) >= DefaultMaxLines:
					truncatedBy = "lines"
					storedPastCap = true
				case selectedBytes+addBytes > DefaultMaxBytes:
					truncatedBy = "bytes"
					storedPastCap = true
				default:
					selected = append(selected, cleanLine)
					selectedBytes += addBytes
				}
			}
		}

		if errors.Is(rerr, io.EOF) {
			break
		}
	}

	if totalLines == 0 {
		if startLine > 0 {
			return Result{}, fmt.Errorf("offset %d is beyond end of file (0 lines total)", startLine+1)
		}
		return Result{Output: ""}, nil
	}
	if startLine >= totalLines {
		return Result{}, fmt.Errorf("offset %d is beyond end of file (%d lines total)", startLine+1, totalLines)
	}

	startDisplay := startLine + 1
	content := strings.Join(selected, "\n")

	if truncatedBy == "bytes" && len(selected) == 0 {
		msg := fmt.Sprintf(
			"[Line %d is %s, exceeds %s limit. Use bash: sed -n '%dp' %s | head -c %d]",
			startDisplay, FormatSize(firstLineBytes), FormatSize(DefaultMaxBytes), startDisplay, args.Path, DefaultMaxBytes,
		)
		return Result{Output: msg, Meta: map[string]any{"truncated": true}}, nil
	}

	if storedPastCap {
		endDisplay := startDisplay + len(selected) - 1
		nextOffset := endDisplay + 1
		var note string
		if truncatedBy == "lines" {
			note = fmt.Sprintf("\n\n[Showing lines %d-%d of %d. Use offset=%d to continue.]", startDisplay, endDisplay, totalLines, nextOffset)
		} else {
			note = fmt.Sprintf("\n\n[Showing lines %d-%d of %d (%s limit). Use offset=%d to continue.]", startDisplay, endDisplay, totalLines, FormatSize(DefaultMaxBytes), nextOffset)
		}
		return Result{
			Output: content + note,
			Meta:   map[string]any{"truncated": true, "total_lines": totalLines},
		}, nil
	}

	if maxUserLines >= 0 && startLine+len(selected) < totalLines {
		remaining := totalLines - (startLine + len(selected))
		nextOffset := startLine + len(selected) + 1
		note := fmt.Sprintf("\n\n[%d more lines in file. Use offset=%d to continue.]", remaining, nextOffset)
		return Result{
			Output: content + note,
			Meta:   map[string]any{"total_lines": totalLines},
		}, nil
	}

	return Result{
		Output: content,
		Meta:   map[string]any{"total_lines": totalLines},
	}, nil
}
