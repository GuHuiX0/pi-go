package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadWriteEditTools(t *testing.T) {
	dir := t.TempDir()
	reg := DefaultRegistry(dir, "")

	// 1. Write file in nested directory.
	res, err := reg.Execute(context.Background(), "write", json.RawMessage(`{"path":"sub/hello.txt","content":"line 1\r\nline 2\r\nline 3\r\n"}`), nil)
	if err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if !strings.Contains(res.Output, "sub/hello.txt") {
		t.Fatalf("unexpected write output: %q", res.Output)
	}

	// 2. Read with offset & limit.
	res, err = reg.Execute(context.Background(), "read", json.RawMessage(`{"path":"sub/hello.txt","offset":2,"limit":1}`), nil)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !strings.HasPrefix(res.Output, "line 2") || !strings.Contains(res.Output, "offset=3") {
		t.Fatalf("unexpected read output: %q", res.Output)
	}

	// 3. Edit with multiple disjoint replacements preserving CRLF.
	res, err = reg.Execute(context.Background(), "edit", json.RawMessage(`{
		"path": "sub/hello.txt",
		"edits": [
			{"oldText": "line 1", "newText": "LINE ONE"},
			{"oldText": "line 3", "newText": "LINE THREE"}
		]
	}`), nil)
	if err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if res.Diff == "" || !strings.Contains(res.Diff, "-1 line 1") || !strings.Contains(res.Diff, "+1 LINE ONE") {
		t.Fatalf("unexpected diff:\n%s", res.Diff)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "sub", "hello.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	expected := "LINE ONE\r\nline 2\r\nLINE THREE\r\n"
	if string(raw) != expected {
		t.Fatalf("expected %q, got %q", expected, string(raw))
	}

	// 4. Edit fuzzy fallback (trailing whitespace mismatch on multiline match + smart quotes)
	// while keeping untouched lines byte-identical.
	if err := os.WriteFile(filepath.Join(dir, "fuzzy.txt"), []byte("alpha   \nbeta\ngamma   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = reg.Execute(context.Background(), "edit", json.RawMessage(`{"path":"fuzzy.txt","edits":[{"oldText":"alpha\nbeta","newText":"ALPHA\nbeta"}]}`), nil)
	if err != nil {
		t.Fatalf("fuzzy edit failed: %v", err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "fuzzy.txt"))
	if string(raw) != "ALPHA\nbeta\ngamma   \n" {
		t.Fatalf("unexpected fuzzy result: %q", string(raw))
	}
}

func TestBashTool(t *testing.T) {
	dir := t.TempDir()
	reg := DefaultRegistry(dir, "")

	res, err := reg.Execute(context.Background(), "bash", json.RawMessage(`{"command":"printf 'hello\\nworld\\n'"}`), nil)
	if err != nil {
		t.Fatalf("bash failed: %v", err)
	}
	if strings.TrimSpace(res.Output) != "hello\nworld" {
		t.Fatalf("unexpected bash output: %q", res.Output)
	}
}

func TestTruncateTail(t *testing.T) {
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = "line"
	}
	res := TruncateTail(strings.Join(lines, "\n"), 10, DefaultMaxBytes)
	if !res.Truncated || res.OutputLines != 10 || res.TruncatedBy != "lines" {
		t.Fatalf("unexpected truncation: %+v", res)
	}
}
