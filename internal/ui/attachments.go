package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/genai"

	"pi-go/internal/fsutil"
	"pi-go/internal/session"
)

const maxInlineImageBytes = 15 * 1024 * 1024

var supportedImageMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

// buildUserContentWithImages inspects userText for @path references to local image files
// (.png, .jpg, .jpeg, .webp, .gif) and attaches them as genai.Part.InlineData alongside the text.
func buildUserContentWithImages(cwd, userText string) (content *genai.Content, labels []string, warnings []string) {
	parts := []*genai.Part{genai.NewPartFromText(userText)}
	seen := make(map[string]struct{})

	for _, rawRef := range extractAtFileRefs(userText) {
		absPath, ok := resolveExistingImagePath(cwd, rawRef)
		if !ok {
			continue
		}
		if _, dup := seen[absPath]; dup {
			continue
		}
		seen[absPath] = struct{}{}

		ext := strings.ToLower(filepath.Ext(absPath))
		mimeType, ok := supportedImageMIME[ext]
		if !ok {
			continue
		}
		info, err := os.Stat(absPath)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Size() == 0 {
			warnings = append(warnings, fmt.Sprintf("Skipped empty image %s", rawRef))
			continue
		}
		if info.Size() > maxInlineImageBytes {
			warnings = append(warnings, fmt.Sprintf("Skipped %s (%s exceeds 15MB inline limit)", rawRef, fsutil.FormatSize(info.Size())))
			continue
		}
		data, err := os.ReadFile(absPath)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Failed to read image %s: %v", rawRef, err))
			continue
		}
		parts = append(parts, genai.NewPartFromBytes(data, mimeType))
		labels = append(labels, fmt.Sprintf("%s (%s, %s)", filepath.Base(absPath), mimeType, fsutil.FormatSize(int64(len(data)))))
	}

	return &genai.Content{Role: genai.RoleUser, Parts: parts}, labels, warnings
}

// extractAtFileRefs finds @path and @"path with spaces" references without matching email addresses.
func extractAtFileRefs(text string) []string {
	var refs []string
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if !unicode.IsSpace(prev) && prev != '(' && prev != '[' && prev != '{' && prev != '"' && prev != '\'' {
				continue
			}
		}
		j := i + 1
		if j >= len(text) {
			break
		}
		if text[j] == '"' {
			j++
			end := strings.IndexByte(text[j:], '"')
			if end > 0 {
				refs = append(refs, text[j:j+end])
				i = j + end
			}
			continue
		}
		end := j
		for end < len(text) {
			r, size := utf8.DecodeRuneInString(text[end:])
			if unicode.IsSpace(r) {
				break
			}
			end += size
		}
		if end > j {
			refs = append(refs, text[j:end])
			i = end - 1
		}
	}
	return refs
}

func resolveExistingImagePath(cwd, rawRef string) (string, bool) {
	candidates := []string{rawRef}
	if trimmed := strings.TrimRight(rawRef, ",.;:!?)]}'\""); trimmed != "" && trimmed != rawRef {
		candidates = append(candidates, trimmed)
	}
	for _, c := range candidates {
		ext := strings.ToLower(filepath.Ext(c))
		if _, ok := supportedImageMIME[ext]; !ok {
			continue
		}
		p := fsutil.ResolvePath(cwd, c)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, true
		}
	}
	return "", false
}

func inlineImageLabelsFromContent(c *genai.Content) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, p := range c.Parts {
		if p != nil && p.InlineData != nil {
			mime := p.InlineData.MIMEType
			if mime == "" {
				mime = "application/octet-stream"
			}
			out = append(out, fmt.Sprintf("image (%s, %s)", mime, fsutil.FormatSize(int64(len(p.InlineData.Data)))))
		}
	}
	return out
}

// inlineImageLabelsFromEntry extracts image attachment badges from both hydrated InlineData
// parts and lazily unhydrated session BlobRefs without forcing disk reads on /resume.
func inlineImageLabelsFromEntry(e session.Entry) []string {
	if e.Content == nil {
		return nil
	}
	var out []string
	for i, p := range e.Content.Parts {
		if p != nil && p.InlineData != nil {
			mime := p.InlineData.MIMEType
			if mime == "" {
				mime = "application/octet-stream"
			}
			out = append(out, fmt.Sprintf("image (%s, %s)", mime, fsutil.FormatSize(int64(len(p.InlineData.Data)))))
		} else if ref, ok := e.BlobRefs[i]; ok {
			mime := ref.MIMEType
			if mime == "" {
				mime = "application/octet-stream"
			}
			out = append(out, fmt.Sprintf("image (%s, %s)", mime, fsutil.FormatSize(int64(ref.Size))))
		}
	}
	return out
}
