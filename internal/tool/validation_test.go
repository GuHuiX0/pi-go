package tool

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRequiredReplacementStrings(t *testing.T) {
	for _, tc := range []struct {
		title, name, args, want string
		invalid                 bool
	}{
		{"write-missing", "write", `{"path":"demo.txt"}`, "start\nmiddle\nend\n", true},
		{"write-null", "write", `{"path":"demo.txt","content":null}`, "start\nmiddle\nend\n", true},
		{"edit-missing", "edit", `{"path":"demo.txt","edits":[{"oldText":"middle"}]}`, "start\nmiddle\nend\n", true},
		{"edit-invalid-type", "edit", `{"path":"demo.txt","edits":[{"oldText":"middle","newText":123}]}`, "start\nmiddle\nend\n", true},
		{"edit-null", "edit", `{"path":"demo.txt","edits":{"oldText":"middle","newText":null}}`, "start\nmiddle\nend\n", true},
		{"legacy-missing", "edit", `{"path":"demo.txt","oldText":"middle"}`, "start\nmiddle\nend\n", true},
		{"bad-batch", "edit", `{"path":"demo.txt","edits":[{"oldText":"start","newText":"ok"},{"oldText":"end","newText":false}]}`, "start\nmiddle\nend\n", true},
		{"encoded", "edit", `{"path":"demo.txt","edits":"{\"oldText\":\"middle\",\"newText\":\"ok\"}"}`, "start\nok\nend\n", false},
		{"edit-explicit-empty", "edit", `{"path":"demo.txt","edits":[{"oldText":"middle","newText":""}]}`, "start\n\nend\n", false},
		{"write-explicit-empty", "write", `{"path":"demo.txt","content":""}`, "", false},
	} {
		t.Run(tc.title, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "demo.txt")
			if err := os.WriteFile(file, []byte("start\nmiddle\nend\n"), 0600); err != nil {
				t.Fatal(err)
			}
			r, err := DefaultRegistry(dir, "").Execute(t.Context(), tc.name, []byte(tc.args), nil)
			got, readErr := os.ReadFile(file)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if (err != nil) != tc.invalid || string(got) != tc.want {
				t.Errorf("result=%q error=%v file=%q want=%q", r.Output, err, got, tc.want)
			}
		})
	}
}

func TestRejectOverlappingOccurrences(t *testing.T) {
	for _, old := range []string{"pass\npass", "pass  \npass"} {
		got, _, err := applyEditsToNormalized("pass\npass\npass\n", []textEdit{{OldText: old, NewText: "done"}}, "demo.txt")
		if err == nil {
			t.Errorf("two possible matches for %q accepted; result=%q", old, got)
		}
	}
}
