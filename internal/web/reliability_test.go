package web

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pi-go/internal/agent"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

func TestMultipartRejectsOver4MiB(t *testing.T) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	v := strings.Repeat("a", 4<<20) + "END"
	if err := w.WriteField("text", v); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/input", &b)
	r.Header.Set("Content-Type", w.FormDataContentType())
	got, _, err := parseMultipartInput(r)
	if err == nil && got != v {
		t.Fatalf("silent truncation from %d to %d bytes", len(v), len(got))
	}
}

func TestConfigPersistenceFailurePreservesRuntime(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "sessions")
	s, err := session.New(d, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("a regular file"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(agent.Config{CWD: d, Store: s, Model: "before"})
	if rt.SetModel("after") == nil {
		t.Fatal("expected persistence failure")
	}
	if rt.Model() != "before" {
		t.Fatalf("model changed to %q despite persistence failure", rt.Model())
	}
}

func TestEmptyStreamReturnsError(t *testing.T) {
	d := t.TempDir()
	s, err := session.New(d, d)
	if err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(agent.Config{CWD: s.CWD(), Store: s, Stream: noopStream})
	if err := rt.Prompt(context.Background(), "hello", nil); err == nil && len(s.Entries()) == 1 {
		t.Fatal("empty stream treated as success with only user prompt persisted")
	}
}

func TestCancelShellDoesNotRunQueuedPrompt(t *testing.T) {
	d := t.TempDir()
	s, err := session.New(d, d)
	if err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(agent.Config{CWD: s.CWD(), Store: s, Stream: noopStream})
	srv := NewServer(rt, "local-test", "", nil)
	defer srv.Stop()

	_, status := srv.submitPrepared(prepareInput(s.CWD(), "!!sleep 10", nil))
	if status != "bash" {
		t.Fatalf("expected bash status, got %q", status)
	}
	time.Sleep(100 * time.Millisecond)

	_, status = srv.submitPrepared(prepareInput(s.CWD(), "queued prompt", nil))
	if status != "queued" {
		t.Fatalf("expected queued status, got %q", status)
	}

	srv.handleCancel(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/cancel", nil))
	deadline := time.Now().Add(8 * time.Second)
	for {
		srv.mu.Lock()
		busy := srv.running
		srv.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancelled shell run still running after 8s")
		}
		time.Sleep(10 * time.Millisecond)
	}

	entries := s.Entries()
	if len(entries) < 1 || entries[0].Bash == nil || !entries[0].Bash.Cancelled {
		t.Fatalf("expected a cancelled shell record, got %+v", entries)
	}
	for _, e := range entries {
		if e.Content != nil && llm.ContentText(e.Content) == "queued prompt" {
			t.Fatal("cancelled shell run unexpectedly executed queued prompt")
		}
	}
}

func TestReloadAfterInterruptedRun(t *testing.T) {
	d := t.TempDir()
	st, err := session.New(d, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendContent(llm.UserContent("saved"), "", "", nil); err != nil {
		t.Fatal(err)
	}

	s := NewServer(agent.NewRuntime(agent.Config{CWD: d, Store: st, Stream: noopStream}), "test", "", nil)
	defer s.Stop()

	s.mu.Lock()
	s.startAsyncRunLocked("test", true, func(context.Context, func(agent.Event)) error {
		panic("fixture")
	})
	done := s.runDone
	s.mu.Unlock()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run cleanup blocked")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.transcript.snapshot()
	if s.running || s.rt.Store() == st || len(items) < 2 || items[0].Text != "saved" || !items[len(items)-1].IsError {
		t.Fatalf("unexpected recovery state: running=%v sameStore=%v items=%+v", s.running, s.rt.Store() == st, items)
	}
}
