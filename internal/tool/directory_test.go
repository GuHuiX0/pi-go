package tool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForDirectory(t *testing.T) {
	base, other := t.TempDir(), t.TempDir()
	original := DefaultRegistry(base, "")
	child := original.ForDirectory(other)
	for _, r := range []*Registry{original, child} {
		if _, err := r.Execute(t.Context(), "write", []byte(`{"path":"note","content":"before"}`), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := child.Execute(t.Context(), "edit", []byte(`{"path":"note","oldText":"before","newText":"after"}`), nil); err != nil {
		t.Fatal(err)
	}
	for r, want := range map[*Registry]string{original: "before", child: "after"} {
		got, err := r.Execute(t.Context(), "read", []byte(`{"path":"note"}`), nil)
		if err != nil || !strings.Contains(got.Output, want) {
			t.Errorf("read = %q, %v, want %q", got.Output, err, want)
		}
	}
	if data, err := os.ReadFile(filepath.Join(other, "note")); err != nil || string(data) != "after" {
		t.Fatalf("unexpected file: %q, %v", data, err)
	}
	bash, _ := child.Get("bash")
	if bash.(*BashTool).cwd != other {
		t.Fatal("bash still bound to previous workspace")
	}
}
