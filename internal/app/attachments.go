package app

import (
	"crypto/sha256"
	"encoding/hex"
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

// MaxInlineImageBytes caps per-image inline attachment size sent to Gemini.
const MaxInlineImageBytes = 15 * 1024 * 1024

var supportedImageExtMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

var supportedImageMIME = map[string]string{
	"image/png":  "image/png",
	"image/jpeg": "image/jpeg",
	"image/jpg":  "image/jpeg",
	"image/webp": "image/webp",
	"image/gif":  "image/gif",
}

// ImageUpload represents an in-memory image attachment (e.g. pasted or dropped in the WebUI).
type ImageUpload struct {
	Name     string
	MIMEType string
	Data     []byte
}

// NormalizeImageMIME validates and normalizes an image MIME type for Gemini InlineData.
func NormalizeImageMIME(mimeType string) (string, bool) {
	base := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	norm, ok := supportedImageMIME[base]
	return norm, ok
}

// BuildUserContentWithImages inspects userText for @path references to local image files
// (.png, .jpg, .jpeg, .webp, .gif) and attaches them plus any direct uploads as genai.Part.InlineData.
func BuildUserContentWithImages(cwd, userText string, uploads ...ImageUpload) (content *genai.Content, labels []string, warnings []string) {
	var parts []*genai.Part
	if userText != "" || len(uploads) == 0 {
		parts = append(parts, genai.NewPartFromText(userText))
	}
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
		mimeType, ok := supportedImageExtMIME[ext]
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
		if info.Size() > MaxInlineImageBytes {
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

	for i, u := range uploads {
		name := strings.TrimSpace(u.Name)
		if name == "" {
			name = fmt.Sprintf("image-%d", i+1)
		}
		mimeType, ok := NormalizeImageMIME(u.MIMEType)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("Skipped unsupported image type %q (%s)", u.MIMEType, name))
			continue
		}
		if len(u.Data) == 0 {
			warnings = append(warnings, fmt.Sprintf("Skipped empty image %s", name))
			continue
		}
		if len(u.Data) > MaxInlineImageBytes {
			warnings = append(warnings, fmt.Sprintf("Skipped %s (%s exceeds 15MB inline limit)", name, fsutil.FormatSize(int64(len(u.Data)))))
			continue
		}
		parts = append(parts, genai.NewPartFromBytes(u.Data, mimeType))
		labels = append(labels, fmt.Sprintf("%s (%s, %s)", filepath.Base(name), mimeType, fsutil.FormatSize(int64(len(u.Data)))))
	}

	if len(parts) == 0 {
		parts = append(parts, genai.NewPartFromText(userText))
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
		if _, ok := supportedImageExtMIME[ext]; !ok {
			continue
		}
		p := fsutil.ResolvePath(cwd, c)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, true
		}
	}
	return "", false
}

// InlineImageLabelsFromContent extracts display labels for inline binary parts in a Content.
func InlineImageLabelsFromContent(c *genai.Content) []string {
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

// ImageAttachmentRef pairs a display label with its content-addressed SHA-256 digest and metadata.
type ImageAttachmentRef struct {
	Label    string
	SHA256   string
	MIMEType string
	Size     int
}

// InlineImageRefsFromContent extracts structured image refs (including SHA-256 hashes) from c.
// Optional labels override default "image (...)" captions in positional order.
func InlineImageRefsFromContent(c *genai.Content, labels []string) []ImageAttachmentRef {
	if c == nil {
		return nil
	}
	var out []ImageAttachmentRef
	imgIdx := 0
	for _, p := range c.Parts {
		if p == nil || p.InlineData == nil || len(p.InlineData.Data) == 0 {
			continue
		}
		mime := p.InlineData.MIMEType
		if mime == "" {
			mime = "application/octet-stream"
		}
		label := fmt.Sprintf("image (%s, %s)", mime, fsutil.FormatSize(int64(len(p.InlineData.Data))))
		if imgIdx < len(labels) && labels[imgIdx] != "" {
			label = labels[imgIdx]
		}
		sum := sha256.Sum256(p.InlineData.Data)
		out = append(out, ImageAttachmentRef{
			Label:    label,
			SHA256:   hex.EncodeToString(sum[:]),
			MIMEType: mime,
			Size:     len(p.InlineData.Data),
		})
		imgIdx++
	}
	return out
}

// InlineImageRefsFromEntry extracts structured image refs from both hydrated InlineData
// parts and lazily unhydrated session BlobRefs without forcing disk reads on /resume.
func InlineImageRefsFromEntry(e session.Entry) []ImageAttachmentRef {
	if e.Content == nil {
		return nil
	}
	var out []ImageAttachmentRef
	for i, p := range e.Content.Parts {
		if p != nil && p.InlineData != nil && len(p.InlineData.Data) > 0 {
			mime := p.InlineData.MIMEType
			if mime == "" {
				mime = "application/octet-stream"
			}
			sum := sha256.Sum256(p.InlineData.Data)
			out = append(out, ImageAttachmentRef{
				Label:    fmt.Sprintf("image (%s, %s)", mime, fsutil.FormatSize(int64(len(p.InlineData.Data)))),
				SHA256:   hex.EncodeToString(sum[:]),
				MIMEType: mime,
				Size:     len(p.InlineData.Data),
			})
		} else if ref, ok := e.BlobRefs[i]; ok {
			mime := ref.MIMEType
			if mime == "" {
				mime = "application/octet-stream"
			}
			out = append(out, ImageAttachmentRef{
				Label:    fmt.Sprintf("image (%s, %s)", mime, fsutil.FormatSize(int64(ref.Size))),
				SHA256:   ref.SHA256,
				MIMEType: mime,
				Size:     ref.Size,
			})
		}
	}
	return out
}

// InlineImageLabelsFromEntry extracts image attachment badges from both hydrated InlineData
// parts and lazily unhydrated session BlobRefs without forcing disk reads on /resume.
func InlineImageLabelsFromEntry(e session.Entry) []string {
	refs := InlineImageRefsFromEntry(e)
	if len(refs) == 0 {
		return nil
	}
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Label
	}
	return out
}
