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

// readExactCountMaxFileBytes caps when ReadTool scans the remainder of a file solely to report
// an exact total line count. Larger files stop immediately once the requested slice is read.
var readExactCountMaxFileBytes int64 = 2 * 1024 * 1024

// ReadTool reads text files with optional 1-indexed line offset and limit.
type ReadTool struct {
	cwd string
}

// NewReadTool creates a ReadTool anchored at cwd.
func NewReadTool(cwd string) *ReadTool {
	return &ReadTool{cwd: cwd}
}

func (t *ReadTool) Name() string          { return "read" }
func (t *ReadTool) ReadOnly() bool        { return true }
func (t *ReadTool) PromptSnippet() string { return "Read file contents" }

func (t *ReadTool) FileOps(args map[string]any) FileOp {
	if p, _ := args["path"].(string); p != "" {
		return FileOp{Read: []string{p}}
	}
	return FileOp{}
}

func (t *ReadTool) SummarizeArgs(args map[string]any) string {
	p, _ := args["path"].(string)
	var extra []string
	if v, ok := args["offset"]; ok {
		extra = append(extra, fmt.Sprintf("offset=%v", v))
	}
	if v, ok := args["limit"]; ok {
		extra = append(extra, fmt.Sprintf("limit=%v", v))
	}
	if len(extra) > 0 {
		return fmt.Sprintf("%s (%s)", p, strings.Join(extra, ", "))
	}
	return p
}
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
	if args.Offset != nil {
		if *args.Offset <= 0 {
			return Result{}, errors.New("offset must be >= 1 (1-indexed)")
		}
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
		hasMore        bool
		totalKnown     = true
	)

	// 1. Skip lines before startLine without heap-allocating skipped line strings.
	for totalLines < startLine {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		hadData, eof, serr := skipLine(reader)
		if serr != nil {
			return Result{}, serr
		}
		if hadData {
			totalLines++
		}
		if eof {
			break
		}
	}

	// 2. Read requested window up to limit / DefaultMaxLines / DefaultMaxBytes.
	hitEOF := false
	if totalLines == startLine {
		if maxUserLines == 0 {
			_, perr := reader.Peek(1)
			if errors.Is(perr, io.EOF) {
				hitEOF = true
			} else if perr != nil {
				return Result{}, perr
			} else {
				hasMore = true
			}
		} else {
			for {
				if ctx.Err() != nil {
					return Result{}, ctx.Err()
				}
				line, rerr := reader.ReadString('\n')
				if len(line) == 0 && errors.Is(rerr, io.EOF) {
					hitEOF = true
					break
				}
				if rerr != nil && !errors.Is(rerr, io.EOF) {
					return Result{}, rerr
				}

				// Strip trailing '\n' (and '\r' if CRLF).
				cleanLine := strings.TrimSuffix(line, "\n")
				cleanLine = strings.TrimSuffix(cleanLine, "\r")
				totalLines++

				if len(selected) == 0 {
					firstLineBytes = len(cleanLine)
					if firstLineBytes > DefaultMaxBytes {
						truncatedBy = "bytes"
						storedPastCap = true
						hasMore = true
						break
					}
				}

				addBytes := len(cleanLine)
				if len(selected) > 0 {
					addBytes++ // '\n'
				}
				switch {
				case len(selected) >= DefaultMaxLines:
					truncatedBy = "lines"
					storedPastCap = true
					hasMore = true
				case selectedBytes+addBytes > DefaultMaxBytes:
					truncatedBy = "bytes"
					storedPastCap = true
					hasMore = true
				default:
					selected = append(selected, cleanLine)
					selectedBytes += addBytes
				}

				if errors.Is(rerr, io.EOF) {
					hitEOF = true
					break
				}
				if storedPastCap {
					break
				}
				if maxUserLines >= 0 && len(selected) >= maxUserLines {
					_, perr := reader.Peek(1)
					if errors.Is(perr, io.EOF) {
						hitEOF = true
					} else if perr != nil {
						return Result{}, perr
					} else {
						hasMore = true
					}
					break
				}
			}
		}
	} else {
		hitEOF = true
	}

	// 3. Only count remaining lines on reasonably sized files; stop early on huge files.
	if !hitEOF && !(truncatedBy == "bytes" && len(selected) == 0) {
		if info.Size() <= readExactCountMaxFileBytes {
			rem, cerr := countRemainingLines(ctx, reader)
			if cerr != nil {
				return Result{}, cerr
			}
			totalLines += rem
		} else {
			totalKnown = false
		}
	}

	if totalLines == 0 && !hasMore {
		if startLine > 0 {
			return Result{}, fmt.Errorf("offset %d is beyond end of file (0 lines total)", startLine+1)
		}
		return Result{Output: ""}, nil
	}
	if !hasMore && startLine >= totalLines {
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
		meta := map[string]any{"truncated": true}
		if totalKnown {
			meta["total_lines"] = totalLines
			if truncatedBy == "lines" {
				note = fmt.Sprintf("\n\n[Showing lines %d-%d of %d. Use offset=%d to continue.]", startDisplay, endDisplay, totalLines, nextOffset)
			} else {
				note = fmt.Sprintf("\n\n[Showing lines %d-%d of %d (%s limit). Use offset=%d to continue.]", startDisplay, endDisplay, totalLines, FormatSize(DefaultMaxBytes), nextOffset)
			}
		} else {
			meta["file_size"] = info.Size()
			if truncatedBy == "lines" {
				note = fmt.Sprintf("\n\n[Showing lines %d-%d of large file (%s). Use offset=%d to continue.]", startDisplay, endDisplay, FormatSize(int(info.Size())), nextOffset)
			} else {
				note = fmt.Sprintf("\n\n[Showing lines %d-%d of large file (%s) (%s limit). Use offset=%d to continue.]", startDisplay, endDisplay, FormatSize(int(info.Size())), FormatSize(DefaultMaxBytes), nextOffset)
			}
		}
		return Result{
			Output: content + note,
			Meta:   meta,
		}, nil
	}

	if maxUserLines >= 0 && hasMore {
		nextOffset := startLine + len(selected) + 1
		if totalKnown {
			remaining := totalLines - (startLine + len(selected))
			note := fmt.Sprintf("\n\n[%d more lines in file. Use offset=%d to continue.]", remaining, nextOffset)
			return Result{
				Output: content + note,
				Meta:   map[string]any{"total_lines": totalLines},
			}, nil
		}
		note := fmt.Sprintf("\n\n[More lines remain in large file (%s). Use offset=%d to continue.]", FormatSize(int(info.Size())), nextOffset)
		return Result{
			Output: content + note,
			Meta:   map[string]any{"file_size": info.Size()},
		}, nil
	}

	return Result{
		Output: content,
		Meta:   map[string]any{"total_lines": totalLines},
	}, nil
}

func skipLine(r *bufio.Reader) (hadData bool, eof bool, err error) {
	for {
		slice, rerr := r.ReadSlice('\n')
		if len(slice) > 0 {
			hadData = true
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(rerr, io.EOF) {
			return hadData, true, nil
		}
		return hadData, false, rerr
	}
}

func countRemainingLines(ctx context.Context, r io.Reader) (int, error) {
	buf := make([]byte, 32*1024)
	lines := 0
	var lastByte byte
	readAny := false
	for {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		n, err := r.Read(buf)
		if n > 0 {
			readAny = true
			lines += bytes.Count(buf[:n], []byte{'\n'})
			lastByte = buf[n-1]
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	if readAny && lastByte != '\n' {
		lines++
	}
	return lines, nil
}
