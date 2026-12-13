package fsutil

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePathAndFormatSize(t *testing.T) {
	dir := t.TempDir()
	got := ResolvePath(dir, "@sub/file.txt")
	want := filepath.Join(dir, "sub", "file.txt")
	if got != want {
		t.Fatalf("ResolvePath = %q, want %q", got, want)
	}

	home, err := os.UserHomeDir()
	if err == nil {
		if h := ResolvePath(dir, "~/notes.md"); h != filepath.Join(home, "notes.md") {
			t.Fatalf("ResolvePath(~) = %q, want %q", h, filepath.Join(home, "notes.md"))
		}
	}

	cases := []struct {
		n    int64
		want string
	}{
		{0, "0B"},
		{512, "512B"},
		{1024, "1.0KB"},
		{1536, "1.5KB"},
		{2 * 1024 * 1024, "2.0MB"},
	}
	for _, tc := range cases {
		if s := FormatSize(tc.n); s != tc.want {
			t.Fatalf("FormatSize(%d) = %q, want %q", tc.n, s, tc.want)
		}
	}
}

func TestAtomicWriteStreamsAndReplacesCleanly(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "data.jsonl")
	if err := AtomicWrite(dst, 0o600, ".test-*", func(w io.Writer) error {
		_, err := io.WriteString(w, "line1\nline2\n")
		return err
	}); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "line1\nline2\n" {
		t.Fatalf("unexpected content: %q", string(b))
	}
}
