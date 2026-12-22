package web

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/session"
)

func TestSessionHubConcurrentRunsSwitchForkAndDelete(t *testing.T) {
	dir := t.TempDir()
	sessDir := t.TempDir()
	started := make(chan string, 4)

	stream := func(ctx context.Context, _ string, c []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			started <- c[0].Parts[0].Text
			<-ctx.Done()
			yield(nil, ctx.Err())
		}
	}

	rootStore, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(agent.NewRuntime(agent.Config{
		Stream:     stream,
		CWD:        dir,
		SessionDir: sessDir,
		Store:      rootStore,
	}), "test", "", nil)
	defer s.Stop()

	doJSON := func(method, sid, path, body string) (int, map[string]any) {
		t.Helper()
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		target := "/api/" + path
		if sid != "" {
			target += sep + "sid=" + sid
		}
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test")
		if method == http.MethodPost || method == http.MethodPatch {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 1. Start a prompt on root session A, then open a new session B while A is still running.
	rootID := rootStore.ID()
	if code, _ := doJSON(http.MethodPost, rootID, "input", `{"text":"one"}`); code != http.StatusOK {
		t.Fatalf("expected 200 starting root session, got %d", code)
	}
	if got := <-started; got != "one" {
		t.Fatalf("expected prompt 'one', got %q", got)
	}

	code, act := doJSON(http.MethodPost, rootID, "activate", `{"action":"new"}`)
	if code != http.StatusOK {
		t.Fatalf("expected 200 creating new session while running, got %d (%+v)", code, act)
	}
	childID, _ := act["sessionId"].(string)
	if childID == "" || childID == rootID {
		t.Fatalf("expected distinct child sessionId, got %q", childID)
	}

	// 2. Start a concurrent prompt on session B.
	if code, _ := doJSON(http.MethodPost, childID, "input", `{"text":"two"}`); code != http.StatusOK {
		t.Fatalf("expected 200 starting child session, got %d", code)
	}
	if got := <-started; got != "two" {
		t.Fatalf("expected prompt 'two', got %q", got)
	}

	// 2b. GET /api/jobs reports both active workers as Running.
	reqJobs := httptest.NewRequest(http.MethodGet, "/api/jobs?sid="+rootID, nil)
	reqJobs.Header.Set("Authorization", "Bearer test")
	recJobs := httptest.NewRecorder()
	s.ServeHTTP(recJobs, reqJobs)
	if recJobs.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/jobs, got %d", recJobs.Code)
	}
	var jobs []jobDTO
	if err := json.Unmarshal(recJobs.Body.Bytes(), &jobs); err != nil || len(jobs) != 2 {
		t.Fatalf("expected 2 jobs, got err=%v jobs=%+v", err, jobs)
	}
	for _, j := range jobs {
		if j.Status != "Running" {
			t.Fatalf("expected job %s Running, got %+v", j.ID, j)
		}
	}

	// 2c. Unknown sid returns 404.
	if code, _ := doJSON(http.MethodGet, "unknown-sid", "ping", ""); code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown sid, got %d", code)
	}

	// 3. Forking or deleting a busy session must return 409 Conflict.
	if code, _ := doJSON(http.MethodPost, rootID, "activate", `{"action":"fork"}`); code != http.StatusConflict {
		t.Fatalf("expected 409 forking running session, got %d", code)
	}
	if code, _ := doJSON(http.MethodDelete, childID, "sessions/"+rootID, ""); code != http.StatusConflict {
		t.Fatalf("expected 409 deleting running session, got %d", code)
	}

	// 4. Cancelling session A stops A cleanly while leaving session B running.
	if code, _ := doJSON(http.MethodPost, rootID, "cancel", `{}`); code != http.StatusOK {
		t.Fatalf("expected 200 cancelling root session, got %d", code)
	}
	s.mu.Lock()
	rootDone := s.runDone
	s.mu.Unlock()
	if rootDone != nil {
		select {
		case <-rootDone:
		case <-time.After(2 * time.Second):
			t.Fatal("root session did not stop after cancel")
		}
	}

	child := s.hub.find(childID)
	if child == nil {
		t.Fatal("missing child worker")
	}
	child.mu.Lock()
	childRunning := child.running
	child.mu.Unlock()
	if !childRunning {
		t.Fatal("cancelling session A stopped independent session B")
	}

	// 5. Deleting idle root session succeeds and leaves B intact; cancelling B lets it delete cleanly.
	if code, del := doJSON(http.MethodDelete, childID, "sessions/"+rootID, ""); code != http.StatusOK || del["deletedId"] != rootID {
		t.Fatalf("expected 200 deleting idle root session, got code=%d body=%+v", code, del)
	}
	if code, _ := doJSON(http.MethodPost, childID, "cancel", `{}`); code != http.StatusOK {
		t.Fatalf("expected 200 cancelling child session, got %d", code)
	}
	child.mu.Lock()
	childDone := child.runDone
	child.mu.Unlock()
	if childDone != nil {
		select {
		case <-childDone:
		case <-time.After(2 * time.Second):
			t.Fatal("child session did not stop after cancel")
		}
	}
	if code, _ := doJSON(http.MethodDelete, s.rt.Store().ID(), "sessions/"+childID, ""); code != http.StatusOK {
		t.Fatalf("expected 200 deleting idle child session, got %d", code)
	}
}

func TestEmptyWorkersDoNotExhaustSlots(t *testing.T) {
	dir := t.TempDir()
	st := session.NewMemory(dir)
	s := NewServer(agent.NewRuntime(agent.Config{CWD: dir, Store: st, NoSession: true}), "test", "", nil)
	defer s.Stop()
	cur := s
	for i := 0; i < maxResidentSessions+4; i++ {
		var err error
		cur, _, err = cur.selectWorker(activationRequest{Action: "new"})
		if err != nil {
			t.Fatal(err)
		}
	}
	cur.transcript.appendNotice("Help", false)
	rec := httptest.NewRecorder()
	s.handleJobs(rec, httptest.NewRequest("GET", "/api/jobs", nil))
	var jobs []jobDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &jobs); err != nil || len(jobs) != maxResidentSessions {
		t.Fatalf("jobs: %v %v", jobs, err)
	}
	for _, job := range jobs {
		if !job.Empty {
			t.Errorf("unused worker marked nonempty: %+v", job)
		}
	}
	cur.transcript.startBash("pwd", false)
	if preview, empty := cur.transcript.sidebarPreview(); empty || preview != "!pwd" {
		t.Errorf("lost shell-only session: %q %v", preview, empty)
	}
}

func TestEmptySavedSessionSummary(t *testing.T) {
	dir := t.TempDir()
	st, err := session.New(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		list, err := session.ListSessions(dir, dir)
		if err != nil || len(list) != 1 || summaryToDTO(list[0], st.ID()).Empty != want {
			t.Fatalf("want empty=%v, got %+v, %v", want, list, err)
		}
	}
	if _, err := st.AppendConfig("demo", ""); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := st.AppendBash(session.BashRecord{Command: "pwd"}); err != nil {
		t.Fatal(err)
	}
	check(false)
	if _, err := st.UndoLastTurn(); err != nil {
		t.Fatal(err)
	}
	// Undo keeps the saved path reachable from the sidebar.
	check(false)
}
