package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"google.golang.org/genai"

	"pi-go/internal/fsutil"
)

// BlobRef references an external content-addressed binary attachment (e.g. inline image)
// stored under <sessionDir>/blobs/<sha256> instead of base64 inside JSONL lines.
type BlobRef struct {
	SHA256   string `json:"sha256"`
	MIMEType string `json:"mime_type"`
	Size     int    `json:"size"`
}

func hasInlineBlob(c *genai.Content) bool {
	if c == nil {
		return false
	}
	for _, p := range c.Parts {
		if p != nil && p.InlineData != nil && len(p.InlineData.Data) > 0 {
			return true
		}
	}
	return false
}

// marshalEntryForDisk externalizes InlineData binary payloads to content-addressed files under
// <sessionDir>/blobs/<sha256> so JSONL lines remain compact while keeping in-memory entries untouched.
// If srcSessionPath is provided and differs from dstSessionPath, unhydrated BlobRefs are copied over.
func marshalEntryForDisk(srcSessionPath, dstSessionPath string, e Entry) ([]byte, error) {
	if e.Type != EntryContent || e.Content == nil || dstSessionPath == "" {
		return json.Marshal(e)
	}

	// Copy any still-unhydrated blobs when writing to a different directory (e.g. cross-dir Fork).
	if len(e.BlobRefs) > 0 && srcSessionPath != "" && filepath.Dir(srcSessionPath) != filepath.Dir(dstSessionPath) {
		srcBlobsDir := filepath.Join(filepath.Dir(srcSessionPath), "blobs")
		dstBlobsDir := filepath.Join(filepath.Dir(dstSessionPath), "blobs")
		if err := os.MkdirAll(dstBlobsDir, 0o700); err != nil {
			return nil, fmt.Errorf("create session blobs dir: %w", err)
		}
		for _, ref := range e.BlobRefs {
			if !isValidSHA256Hex(ref.SHA256) {
				continue
			}
			dstPath := filepath.Join(dstBlobsDir, ref.SHA256)
			if _, err := os.Stat(dstPath); err == nil {
				continue
			}
			data, err := os.ReadFile(filepath.Join(srcBlobsDir, ref.SHA256))
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, fmt.Errorf("read source blob %s: %w", ref.SHA256, err)
			}
			if err := fsutil.AtomicWriteFile(dstPath, data, 0o600); err != nil {
				return nil, fmt.Errorf("copy session blob %s: %w", ref.SHA256, err)
			}
		}
	}

	if !hasInlineBlob(e.Content) {
		return json.Marshal(e)
	}

	blobsDir := filepath.Join(filepath.Dir(dstSessionPath), "blobs")
	if err := os.MkdirAll(blobsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create session blobs dir: %w", err)
	}

	diskEntry := e
	partsCopy := make([]*genai.Part, len(e.Content.Parts))
	refs := make(map[int]BlobRef, len(e.BlobRefs))
	for k, v := range e.BlobRefs {
		refs[k] = v
	}

	for i, p := range e.Content.Parts {
		if p == nil || p.InlineData == nil || len(p.InlineData.Data) == 0 {
			partsCopy[i] = p
			continue
		}
		sum := sha256.Sum256(p.InlineData.Data)
		hashHex := hex.EncodeToString(sum[:])
		blobPath := filepath.Join(blobsDir, hashHex)
		if _, err := os.Stat(blobPath); errors.Is(err, os.ErrNotExist) {
			if werr := fsutil.AtomicWriteFile(blobPath, p.InlineData.Data, 0o600); werr != nil {
				return nil, fmt.Errorf("write session blob %s: %w", hashHex, werr)
			}
		} else if err != nil {
			return nil, fmt.Errorf("stat session blob %s: %w", hashHex, err)
		}

		pCopy := *p
		pCopy.InlineData = nil
		partsCopy[i] = &pCopy
		refs[i] = BlobRef{
			SHA256:   hashHex,
			MIMEType: p.InlineData.MIMEType,
			Size:     len(p.InlineData.Data),
		}
	}

	diskEntry.Content = &genai.Content{
		Role:  e.Content.Role,
		Parts: partsCopy,
	}
	diskEntry.BlobRefs = refs
	return json.Marshal(diskEntry)
}

// hydrateEntryBlobs lazily reads referenced side-file blobs from <sessionDir>/blobs/<sha256>
// back into e.Content.Parts[idx].InlineData and clears e.BlobRefs once loaded.
func hydrateEntryBlobs(sessionFilePath string, e *Entry) {
	if e == nil || len(e.BlobRefs) == 0 || e.Content == nil || sessionFilePath == "" {
		return
	}
	blobsDir := filepath.Join(filepath.Dir(sessionFilePath), "blobs")
	for idx, ref := range e.BlobRefs {
		if idx < 0 || idx >= len(e.Content.Parts) {
			continue
		}
		if e.Content.Parts[idx] == nil {
			e.Content.Parts[idx] = &genai.Part{}
		}
		if !isValidSHA256Hex(ref.SHA256) {
			e.Content.Parts[idx].Text = fmt.Sprintf("[invalid attachment ref %s]", ref.MIMEType)
			continue
		}
		data, err := os.ReadFile(filepath.Join(blobsDir, ref.SHA256))
		if err != nil {
			mime := ref.MIMEType
			if mime == "" {
				mime = "attachment"
			}
			e.Content.Parts[idx].Text = fmt.Sprintf("[missing attached %s (%s)]", mime, fsutil.FormatSize(int64(ref.Size)))
			continue
		}
		e.Content.Parts[idx].InlineData = &genai.Blob{
			MIMEType: ref.MIMEType,
			Data:     data,
		}
	}
	e.BlobRefs = nil
}

// IsValidSHA256Hex reports whether s is a canonical 64-character lowercase hexadecimal SHA-256 digest.
func IsValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isValidSHA256Hex(s string) bool {
	return IsValidSHA256Hex(s)
}

// ReadBlob loads a content-addressed binary blob from <resolvedSessionDir>/blobs/<sha256>.
func ReadBlob(cwd, sessionDir, sha256Hex string) ([]byte, error) {
	if !IsValidSHA256Hex(sha256Hex) {
		return nil, fmt.Errorf("invalid blob hash %q", sha256Hex)
	}
	dir, err := ResolveSessionDir(cwd, sessionDir)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(dir, "blobs", sha256Hex))
}
