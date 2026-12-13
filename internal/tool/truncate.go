package tool

import (
	"strings"
	"unicode/utf8"

	"pi-go/internal/fsutil"
)

const (
	DefaultMaxLines = 2000
	DefaultMaxBytes = 50 * 1024 // 50KB
)

// TruncationResult describes how text was truncated by line or byte limits.
type TruncationResult struct {
	Content         string
	Truncated       bool
	TruncatedBy     string // "lines", "bytes", or ""
	TotalLines      int
	TotalBytes      int
	OutputLines     int
	OutputBytes     int
	LastLinePartial bool
	MaxLines        int
	MaxBytes        int
}

// FormatSize formats a byte count as B, KB, or MB.
func FormatSize(n int) string {
	return fsutil.FormatSize(int64(n))
}

func splitLinesForCounting(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	if strings.HasSuffix(content, "\n") {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// TruncateTail keeps the trailing lines up to maxLines or maxBytes (whichever hits first)
// using a reverse scan without splitting the entire input string.
func TruncateTail(content string, maxLines, maxBytes int) TruncationResult {
	if maxLines <= 0 {
		maxLines = DefaultMaxLines
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}

	totalBytes := len(content)
	totalLines := 0
	if totalBytes > 0 {
		totalLines = strings.Count(content, "\n")
		if content[totalBytes-1] != '\n' {
			totalLines++
		}
	}

	if totalLines <= maxLines && totalBytes <= maxBytes {
		return TruncationResult{
			Content:     content,
			TotalLines:  totalLines,
			TotalBytes:  totalBytes,
			OutputLines: totalLines,
			OutputBytes: totalBytes,
			MaxLines:    maxLines,
			MaxBytes:    maxBytes,
		}
	}

	end := totalBytes
	if end > 0 && content[end-1] == '\n' {
		end--
	}

	outLines := 0
	outBytes := 0
	truncatedBy := "lines"
	lastLinePartial := false
	start := end
	cursor := end

	for cursor >= 0 && outLines < maxLines {
		nl := -1
		if cursor > 0 {
			nl = strings.LastIndexByte(content[:cursor], '\n')
		}
		lineStart := nl + 1
		lineBytes := cursor - lineStart
		addBytes := lineBytes
		if outLines > 0 {
			addBytes++ // '\n'
		}
		if outBytes+addBytes > maxBytes {
			truncatedBy = "bytes"
			if outLines == 0 {
				partial := tailBytesUTF8(content[lineStart:cursor], maxBytes)
				return TruncationResult{
					Content:         partial,
					Truncated:       true,
					TruncatedBy:     "bytes",
					TotalLines:      totalLines,
					TotalBytes:      totalBytes,
					OutputLines:     1,
					OutputBytes:     len(partial),
					LastLinePartial: true,
					MaxLines:        maxLines,
					MaxBytes:        maxBytes,
				}
			}
			break
		}
		start = lineStart
		outLines++
		outBytes += addBytes
		if nl < 0 {
			break
		}
		cursor = nl
	}

	joined := content[start:end]
	return TruncationResult{
		Content:         joined,
		Truncated:       true,
		TruncatedBy:     truncatedBy,
		TotalLines:      totalLines,
		TotalBytes:      totalBytes,
		OutputLines:     outLines,
		OutputBytes:     len(joined),
		LastLinePartial: lastLinePartial,
		MaxLines:        maxLines,
		MaxBytes:        maxBytes,
	}
}

func tailBytesUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
