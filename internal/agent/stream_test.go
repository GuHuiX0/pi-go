package agent

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"pi-go/internal/llm"
	"pi-go/internal/session"
	"pi-go/internal/tool"
)

func TestToolExecutionRequiresCompleteStream(t *testing.T) {
	for _, tc := range []struct {
		mode, marker string
		wantTool     bool
	}{
		{"eof", "", false},
		{"max-tokens", `,"finishReason":"MAX_TOKENS"`, false},
		{"malformed", `,"finishReason":"MALFORMED_FUNCTION_CALL"`, false},
		{"stop", `,"finishReason":"STOP"`, true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"text":"visible prefix"},{"functionCall":{"name":"write","args":{"path":"answer.txt","content":"edited"}}}]}%s}]}`+"\n\n", tc.marker)
			}))
			defer server.Close()
			d := t.TempDir()
			stream, err := llm.NewStreamFunc(t.Context(), "local-test", server.URL)
			if err != nil {
				t.Fatal(err)
			}
			rt := NewRuntime(Config{Store: session.NewMemory(d), CWD: d, Stream: stream, MaxTurns: 1, ShellEnv: &tool.ShellEnv{}})
			err = rt.Prompt(t.Context(), "test", nil)
			data, _ := os.ReadFile(filepath.Join(d, "answer.txt"))
			if err == nil || errors.Is(err, ErrMaxTurnsReached) != tc.wantTool {
				t.Fatalf("unexpected turn result: %v", err)
			}
			if !tc.wantTool {
				entries := rt.Store().Entries()
				if len(entries) != 2 || llm.ContentText(entries[1].Content) != "visible prefix" || len(llm.ContentFunctionCalls(entries[1].Content)) != 0 {
					t.Fatalf("wanted only user and partial reply, got %+v", entries)
				}
			}
			if (string(data) == "edited") != tc.wantTool {
				t.Errorf("executed tool=%t, want %t", len(data) > 0, tc.wantTool)
			}
		})
	}
}

func TestIncompleteStreamCannotCommitSummary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial…"}]}}]}`+"\n\n")
	}))
	defer server.Close()
	d := t.TempDir()
	stream, err := llm.NewStreamFunc(t.Context(), "local-test", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	st := session.NewMemory(d)
	for _, txt := range []string{"First important fact", "Second turn"} {
		if _, err := st.AppendContent(llm.UserContent(txt), "", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	rt := NewRuntime(Config{Store: st, CWD: d, Stream: stream, ShellEnv: &tool.ShellEnv{}})
	_, err = rt.Compact(t.Context(), "", nil)
	if err == nil || st.BuildContext().HasCompaction {
		t.Errorf("incomplete summary accepted, err=%v, next context=%q", err, llm.ContentText(st.BuildAPIContents()[0]))
	}
}
