package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/llm"
	"pi-go/internal/session"
	"pi-go/internal/tool"
)

func noopStream(_ context.Context, _ string, _ []*genai.Content, _ *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
	return func(yield func(*genai.GenerateContentResponse, error) bool) {}
}

func TestValidateLoopbackAddr(t *testing.T) {
	okAddrs := []string{
		"127.0.0.1:0",
		"127.0.0.1:8765",
		"[::1]:8765",
		"localhost:8765",
	}
	for _, a := range okAddrs {
		if err := validateLoopbackAddr(a); err != nil {
			t.Fatalf("expected %q to be allowed, got error: %v", a, err)
		}
	}

	badAddrs := []string{
		"0.0.0.0:8765",
		":8765",
		"[::]:8765",
		"192.168.1.10:8765",
		"example.com:8765",
		"not-an-addr",
	}
	for _, a := range badAddrs {
		if err := validateLoopbackAddr(a); err == nil {
			t.Fatalf("expected %q to be rejected", a)
		}
	}
}

func TestWebSecurityAuthHostAndOrigin(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	const secret = "test-secret-token-123"
	var srv *Server
	ts := httptest.NewUnstartedServer(nil)
	host := ts.Listener.Addr().String()
	srv = NewServer(rt, secret, host, nil)
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Unauthenticated index and API rejected.
	resp, err := noRedirect.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /, got %d", resp.StatusCode)
	}

	resp, err = noRedirect.Get(ts.URL + "/api/files?q=a")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /api/files, got %d", resp.StatusCode)
	}

	// 2. Wrong query token rejected.
	resp, err = noRedirect.Get(ts.URL + "/?token=wrong")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong query token, got %d", resp.StatusCode)
	}

	// 3. Valid query token sets HttpOnly SameSite=Strict cookie and redirects to /.
	resp, err = noRedirect.Get(ts.URL + "/?token=" + secret)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("expected 303 redirect to /, got %d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var authCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == srv.CookieName() {
			authCookie = c
		}
	}
	if authCookie == nil || !authCookie.HttpOnly || authCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict auth cookie %q, got %+v", srv.CookieName(), authCookie)
	}
	if !strings.HasPrefix(srv.CookieName(), tokenCookiePrefix+"_") {
		t.Fatalf("expected port-scoped cookie name to isolate concurrent instances, got %q", srv.CookieName())
	}

	// 4. Subsequent GET / with cookie serves embedded index.html with security headers.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(authCookie)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	_, _ = body.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(body.String(), "/static/app.js") {
		t.Fatalf("expected 200 HTML index referencing /static/app.js, got %d", resp.StatusCode)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if resp.Header.Get("X-Frame-Options") != "DENY" || csp == "" || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("expected strict CSP without unsafe-inline, got headers: %v", resp.Header)
	}

	// 4b. Static assets require auth and serve clean CSS/JS MIME types.
	resp, err = noRedirect.Get(ts.URL + "/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /static/app.js, got %d", resp.StatusCode)
	}
	for _, tc := range []struct {
		path string
		mime string
	}{
		{"/static/app.css", "text/css"},
		{"/static/app.js", "text/javascript"},
	} {
		req, _ = http.NewRequest(http.MethodGet, ts.URL+tc.path, nil)
		req.AddCookie(authCookie)
		resp, err = noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), tc.mime) || len(b) == 0 {
			t.Fatalf("unexpected static asset %s: status=%d ct=%q len=%d", tc.path, resp.StatusCode, resp.Header.Get("Content-Type"), len(b))
		}
	}

	// 5. DNS rebinding Host mismatch rejected, while localhost:<same-port> is accepted.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/ping", nil)
	req.Host = "evil.rebind.local:1234"
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched Host, got %d", resp.StatusCode)
	}

	_, port, _ := strings.Cut(host, ":")
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/ping", nil)
	req.Host = "localhost:" + port
	req.Header.Set("Origin", "http://localhost:"+port)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for localhost:%s Host/Origin, got %d", port, resp.StatusCode)
	}

	// 6. Cross-origin Origin header rejected.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/cancel", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Origin", "https://attacker.example")
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin Origin, got %d", resp.StatusCode)
	}

	// 7. Cross-site Sec-Fetch-Site rejected.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/cancel", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site=cross-site, got %d", resp.StatusCode)
	}

	// 8. Non-JSON Content-Type rejected on POST.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/input", strings.NewReader("text=hi"))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain POST, got %d", resp.StatusCode)
	}
}

type sseFrame struct {
	Event string
	Data  string
}

func openSSE(t *testing.T, ctx context.Context, url, token string) (<-chan sseFrame, func()) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("expected 200 SSE, got %d", resp.StatusCode)
	}

	ch := make(chan sseFrame, 128)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		var curEvent string
		var dataLines []string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if curEvent != "" || len(dataLines) > 0 {
					ch <- sseFrame{Event: curEvent, Data: strings.Join(dataLines, "\n")}
					curEvent = ""
					dataLines = nil
				}
			case strings.HasPrefix(line, ":"):
				// keepalive comment
			case strings.HasPrefix(line, "event:"):
				curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
	}()
	return ch, func() { resp.Body.Close() }
}

func waitFrame(t *testing.T, ch <-chan sseFrame, timeout time.Duration) sseFrame {
	t.Helper()
	select {
	case f, ok := <-ch:
		if !ok {
			t.Fatalf("SSE stream closed unexpectedly")
		}
		return f
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for SSE frame")
		return sseFrame{}
	}
}

func TestWebSSEStreamingToolCallAndSnapshotReplay(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello from file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var callCount atomic.Int32
	fakeStream := func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		turn := callCount.Add(1)
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			if turn == 1 {
				// Emit thought + function call to read hello.txt.
				if !yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{
								{Text: "checking file", Thought: true},
								{FunctionCall: &genai.FunctionCall{
									ID:   "call-read-1",
									Name: "read",
									Args: map[string]any{"path": "hello.txt"},
								}},
							},
						},
						FinishReason: genai.FinishReasonStop,
					}},
					UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
						PromptTokenCount:     100,
						CandidatesTokenCount: 25,
						ThoughtsTokenCount:   10,
						TotalTokenCount:      135,
					},
				}, nil) {
					return
				}
				return
			}
			// Turn 2: stream final answer in two chunks.
			if !yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					Content: &genai.Content{
						Role:  genai.RoleModel,
						Parts: []*genai.Part{genai.NewPartFromText("File says: ")},
					},
				}},
			}, nil) {
				return
			}
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					Content: &genai.Content{
						Role:  genai.RoleModel,
						Parts: []*genai.Part{genai.NewPartFromText("hello from file!")},
					},
					FinishReason: genai.FinishReasonStop,
				}},
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
					PromptTokenCount:     140,
					CandidatesTokenCount: 15,
					TotalTokenCount:      155,
				},
			}, nil)
		}
	}

	rt := agent.NewRuntime(agent.Config{
		Stream:    fakeStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	const tok = "stream-tok"
	ts := httptest.NewUnstartedServer(nil)
	host := ts.Listener.Addr().String()
	srv := NewServer(rt, tok, host, nil)
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch, closeStream := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream()

	// Initial frame must be an atomic snapshot.
	first := waitFrame(t, ch, 3*time.Second)
	if first.Event != "snapshot" {
		t.Fatalf("expected initial snapshot frame, got %q", first.Event)
	}
	var initSnap SnapshotDTO
	if err := json.Unmarshal([]byte(first.Data), &initSnap); err != nil {
		t.Fatalf("decode initial snapshot: %v", err)
	}
	if len(initSnap.Tools) == 0 || len(initSnap.Commands) == 0 || len(initSnap.Models) == 0 {
		t.Fatalf("expected populated metadata in snapshot: %+v", initSnap)
	}

	// Submit prompt with an inline PNG upload.
	pngB64 := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	payload, _ := json.Marshal(map[string]any{
		"text": "read hello.txt",
		"images": []map[string]string{{
			"name":       "shot.png",
			"mimeType":   "image/png",
			"dataBase64": "data:image/png;base64," + pngB64,
		}},
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/input", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Origin", "http://"+host)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/input, got %d", resp.StatusCode)
	}

	// Collect events until run_state reports running=false after having run.
	seenRunStart := false
	seenToolEnd := false
	var streamedText strings.Builder
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for run completion (seenRunStart=%v seenToolEnd=%v text=%q)", seenRunStart, seenToolEnd, streamedText.String())
		case f := <-ch:
			switch f.Event {
			case "assistant_delta":
				var d struct {
					Kind  string `json:"kind"`
					Delta string `json:"delta"`
				}
				_ = json.Unmarshal([]byte(f.Data), &d)
				if d.Kind == "text" {
					streamedText.WriteString(d.Delta)
				}
			case "tool_end":
				var te struct {
					Item ViewItem `json:"item"`
				}
				_ = json.Unmarshal([]byte(f.Data), &te)
				if te.Item.ToolName == "read" && strings.Contains(te.Item.ToolOutput, "hello from file") {
					seenToolEnd = true
				}
			case "run_state":
				var rs RunStateDTO
				_ = json.Unmarshal([]byte(f.Data), &rs)
				if rs.Running {
					seenRunStart = true
				} else if seenRunStart {
					goto done
				}
			}
		}
	}
done:
	if !seenToolEnd {
		t.Fatalf("expected tool_end event for read tool")
	}
	if streamedText.String() != "File says: hello from file!" {
		t.Fatalf("unexpected streamed text: %q", streamedText.String())
	}

	// A newly connected client (or F5 reload) must receive the full synced transcript in its snapshot.
	ch2, closeStream2 := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream2()
	snap2Frame := waitFrame(t, ch2, 3*time.Second)
	var snap2 SnapshotDTO
	if err := json.Unmarshal([]byte(snap2Frame.Data), &snap2); err != nil {
		t.Fatal(err)
	}
	if len(snap2.Items) < 3 {
		t.Fatalf("expected at least 3 items in reconnect snapshot, got %d: %+v", len(snap2.Items), snap2.Items)
	}
	if snap2.Items[0].Kind != "user" || len(snap2.Items[0].ImageRefs) != 1 || !strings.Contains(snap2.Items[0].ImageRefs[0].Label, "shot.png") {
		t.Fatalf("expected uploaded image ref in snapshot item 0, got %+v", snap2.Items[0])
	}
}

func TestWebSteeringCancelSlashConfigAndFiles(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 1)
	blockingStream := func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			yield(nil, ctx.Err())
		}
	}

	store, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(agent.Config{
		Stream:     blockingStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      store,
		CWD:        dir,
		SessionDir: sessDir,
		Model:      "gemini-2.5-pro",
	})

	var quitCalled atomic.Bool
	const tok = "ctrl-tok"
	ts := httptest.NewUnstartedServer(nil)
	host := ts.Listener.Addr().String()
	srv := NewServer(rt, tok, host, func() { quitCalled.Store(true) })
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	postJSON := func(path string, body any) (*http.Response, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Origin", "http://"+host)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp, out
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, closeStream := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream()
	_ = waitFrame(t, ch, 3*time.Second) // initial snapshot

	// 1. Start blocking prompt, steer while running, verify /config returns 409 while busy, then cancel.
	resp, _ := postJSON("/api/input", map[string]any{"text": "long task"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 starting prompt, got %d", resp.StatusCode)
	}
	<-started

	resp, res := postJSON("/api/input", map[string]any{"text": "keep it short"})
	if resp.StatusCode != http.StatusOK || res["status"] != "steered" {
		t.Fatalf("expected steered status, got code=%d body=%+v", resp.StatusCode, res)
	}

	resp, _ = postJSON("/api/config", map[string]any{"model": "gemini-2.5-flash"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 changing config while running, got %d", resp.StatusCode)
	}

	resp, _ = postJSON("/api/cancel", map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 cancel, got %d", resp.StatusCode)
	}

	// Verify restore_draft returns the unsent steering input and run stops cleanly.
	var mu sync.Mutex
	gotRestore := ""
	gotIdle := false
	deadline := time.After(5 * time.Second)
	for !(gotRestore != "" && gotIdle) {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for restore_draft & idle (restore=%q idle=%v)", gotRestore, gotIdle)
		case f := <-ch:
			if f.Event == "restore_draft" {
				var rd struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal([]byte(f.Data), &rd)
				mu.Lock()
				gotRestore = rd.Text
				mu.Unlock()
			}
			if f.Event == "run_state" {
				var rs RunStateDTO
				_ = json.Unmarshal([]byte(f.Data), &rs)
				if !rs.Running {
					gotIdle = true
				}
			}
		}
	}
	if gotRestore != "keep it short" {
		t.Fatalf("expected restore_draft='keep it short', got %q", gotRestore)
	}

	// 2. When idle, /api/config updates model & thinking level on shared agent.Runtime.
	resp, _ = postJSON("/api/config", map[string]any{"model": "gemini-2.5-flash", "thinking": "high"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/config, got %d", resp.StatusCode)
	}
	if rt.Model() != "gemini-2.5-flash" || rt.ThinkingLevel() != llm.ThinkingHigh {
		t.Fatalf("runtime not updated: model=%q thinking=%q", rt.Model(), rt.ThinkingLevel())
	}

	// 3. /api/files serves workspace paths from shared app.FileIndexCache.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/files?q=main", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	fResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var fBody struct {
		Files []string `json:"files"`
	}
	_ = json.NewDecoder(fResp.Body).Decode(&fBody)
	fResp.Body.Close()
	if len(fBody.Files) != 1 || fBody.Files[0] != "main.go" {
		t.Fatalf("expected [main.go] from /api/files, got %v", fBody.Files)
	}

	// 4. /fork and /api/sessions work seamlessly.
	origID := rt.Store().ID()
	resp, res = postJSON("/api/input", map[string]any{"text": "/fork"})
	if resp.StatusCode != http.StatusOK || res["status"] != "reloaded" || rt.Store().ID() == origID {
		t.Fatalf("expected /fork to switch to new session, got code=%d res=%+v id=%s", resp.StatusCode, res, rt.Store().ID())
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	sResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var sBody struct {
		Sessions []SessionSummaryDTO `json:"sessions"`
	}
	_ = json.NewDecoder(sResp.Body).Decode(&sBody)
	sResp.Body.Close()
	if len(sBody.Sessions) < 2 {
		t.Fatalf("expected at least 2 sessions after /fork, got %d", len(sBody.Sessions))
	}

	// Switch back to original session via /api/sessions/switch.
	resp, _ = postJSON("/api/sessions/switch", map[string]any{"ref": origID})
	if resp.StatusCode != http.StatusOK || rt.Store().ID() != origID {
		t.Fatalf("expected switch back to %s, got code=%d id=%s", origID, resp.StatusCode, rt.Store().ID())
	}

	// 5. /new leaves snapshot items empty and emits a separate toast SSE event (no F5 toast replay).
	resp, res = postJSON("/api/input", map[string]any{"text": "/new"})
	if resp.StatusCode != http.StatusOK || res["status"] != "reloaded" {
		t.Fatalf("expected /new reloaded, got code=%d res=%+v", resp.StatusCode, res)
	}
	gotEmptySnap := false
	gotToast := false
	toastDeadline := time.After(3 * time.Second)
	for !(gotEmptySnap && gotToast) {
		select {
		case <-toastDeadline:
			t.Fatalf("expected empty snapshot + toast on /new (snap=%v toast=%v)", gotEmptySnap, gotToast)
		case f := <-ch:
			if f.Event == "snapshot" {
				var snap SnapshotDTO
				_ = json.Unmarshal([]byte(f.Data), &snap)
				if len(snap.Items) == 0 {
					gotEmptySnap = true
				}
			}
			if f.Event == "toast" && strings.Contains(f.Data, "Started fresh session") {
				gotToast = true
			}
		}
	}

	// 6. /quit triggers shutdown callback.
	resp, res = postJSON("/api/input", map[string]any{"text": "/quit"})
	if resp.StatusCode != http.StatusOK || res["quit"] != true {
		t.Fatalf("expected quit=true on /quit, got code=%d res=%+v", resp.StatusCode, res)
	}
	deadlineQuit := time.After(2 * time.Second)
	for !quitCalled.Load() {
		select {
		case <-deadlineQuit:
			t.Fatalf("expected onQuit callback to be invoked")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestWebPanicRecovery(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})
	srv := NewServer(rt, "tok", "", nil)
	defer srv.Stop()
	srv.mux.HandleFunc("GET /panic-test", func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panic-test", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 after recovered panic, got %d", rec.Code)
	}
}

func TestWebMultipartUploadDroppedImagesAndInterruptedToolReplay(t *testing.T) {
	dir := t.TempDir()

	// 1. Interrupted tool call in stored session must replay with IsError=true (not ✓).
	store := session.NewMemory(dir)
	_, _ = store.AppendContent(llm.UserContent("run something"), "", "", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: "orphan-1", Name: "bash", Args: map[string]any{"command": "sleep 99"}}},
		},
	}, "gemini-2.5-pro", "stop", nil)

	started := make(chan struct{}, 1)
	blockingStream := func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			yield(nil, ctx.Err())
		}
	}

	rt := agent.NewRuntime(agent.Config{
		Stream:    blockingStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     store,
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	const tok = "mp-tok"
	ts := httptest.NewUnstartedServer(nil)
	host := ts.Listener.Addr().String()
	srv := NewServer(rt, tok, host, nil)
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, closeStream := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream()

	snapFrame := waitFrame(t, ch, 3*time.Second)
	var snap SnapshotDTO
	if err := json.Unmarshal([]byte(snapFrame.Data), &snap); err != nil {
		t.Fatal(err)
	}
	foundInterrupted := false
	for _, it := range snap.Items {
		if it.Kind == "tool" && it.ToolKey == "orphan-1" {
			if !it.ToolDone || !it.IsError || !strings.Contains(it.ToolOutput, "interrupted") {
				t.Fatalf("expected interrupted orphan tool marked as error, got %+v", it)
			}
			foundInterrupted = true
		}
	}
	if !foundInterrupted {
		t.Fatalf("expected orphan-1 tool item in replay snapshot: %+v", snap.Items)
	}

	// 2. Submit a multipart/form-data prompt with a raw binary PNG, then steer with another binary PNG and cancel.
	sendMultipart := func(text, fileName string, pngData []byte) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("text", text)
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", `form-data; name="images"; filename="`+fileName+`"`)
		h.Set("Content-Type", "image/png")
		pw, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = pw.Write(pngData)
		_ = mw.Close()

		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/input", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Origin", "http://"+host)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	pngHeader := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}
	resp := sendMultipart("inspect screenshot", "first.png", pngHeader)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on multipart prompt, got %d", resp.StatusCode)
	}
	<-started

	resp = sendMultipart("follow up with image", "steer.png", pngHeader)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on multipart steering, got %d", resp.StatusCode)
	}

	reqCancel, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/cancel", strings.NewReader("{}"))
	reqCancel.Header.Set("Content-Type", "application/json")
	reqCancel.Header.Set("Authorization", "Bearer "+tok)
	reqCancel.Header.Set("Origin", "http://"+host)
	cResp, err := http.DefaultClient.Do(reqCancel)
	if err != nil {
		t.Fatal(err)
	}
	cResp.Body.Close()

	// Verify initial multipart user card carried first.png and restore_draft reports dropped steer.png.
	sawFirstImg := false
	sawDroppedSteer := false
	deadline := time.After(5 * time.Second)
	for !(sawFirstImg && sawDroppedSteer) {
		select {
		case <-deadline:
			t.Fatalf("timed out (sawFirstImg=%v sawDroppedSteer=%v)", sawFirstImg, sawDroppedSteer)
		case f := <-ch:
			if f.Event == "item_add" {
				var add struct {
					Item ViewItem `json:"item"`
				}
				_ = json.Unmarshal([]byte(f.Data), &add)
				if add.Item.Kind == "user" && len(add.Item.ImageRefs) == 1 && strings.Contains(add.Item.ImageRefs[0].Label, "first.png") {
					sawFirstImg = true
				}
			}
			if f.Event == "restore_draft" {
				var rd struct {
					Text          string   `json:"text"`
					DroppedImages []string `json:"droppedImages"`
				}
				_ = json.Unmarshal([]byte(f.Data), &rd)
				if rd.Text == "follow up with image" && len(rd.DroppedImages) == 1 && rd.DroppedImages[0] == "steer.png" {
					sawDroppedSteer = true
				}
			}
		}
	}
}

func TestWebRewindBranchSearchAndSessionManagement(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")

	var turn atomic.Int32
	fakeStream := func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		n := turn.Add(1)
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			reply := "answer one"
			if n == 2 {
				reply = "answer two with secret_keyword_xyz"
			}
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					Content:      genai.NewContentFromText(reply, genai.RoleModel),
					FinishReason: genai.FinishReasonStop,
				}},
			}, nil)
		}
	}

	store, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	rt := agent.NewRuntime(agent.Config{
		Stream:     fakeStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      store,
		CWD:        dir,
		SessionDir: sessDir,
		Model:      "gemini-2.5-pro",
	})

	const tok = "rb-tok"
	ts := httptest.NewUnstartedServer(nil)
	host := ts.Listener.Addr().String()
	srv := NewServer(rt, tok, host, nil)
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	doJSON := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Origin", "http://"+host)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp.StatusCode, out
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, closeStream := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream()
	_ = waitFrame(t, ch, 3*time.Second) // initial snapshot

	runTurn := func(prompt string) {
		t.Helper()
		code, _ := doJSON(http.MethodPost, "/api/input", map[string]any{"text": prompt})
		if code != http.StatusOK {
			t.Fatalf("input %q failed with %d", prompt, code)
		}
		started := false
		deadline := time.After(5 * time.Second)
		for {
			select {
			case <-deadline:
				t.Fatalf("timed out waiting for turn %q", prompt)
			case f := <-ch:
				if f.Event == "run_state" {
					var rs RunStateDTO
					_ = json.Unmarshal([]byte(f.Data), &rs)
					if rs.Running {
						started = true
					} else if started {
						return
					}
				}
			}
		}
	}

	runTurn("first prompt")
	runTurn("second prompt")

	origID := rt.Store().ID()
	entries := rt.Store().Entries()
	if len(entries) != 4 {
		t.Fatalf("expected 4 entries across 2 turns, got %d", len(entries))
	}
	u1ID := entries[0].ID
	u2ID := entries[2].ID

	// 1. Rewind preview before turn 2 reports 2 entries removed and restoredText="second prompt".
	code, prev := doJSON(http.MethodPost, "/api/turns/rewind/preview", map[string]any{"entryId": u2ID, "mode": "before"})
	if code != http.StatusOK || int(prev["removedEntries"].(float64)) != 2 || prev["restoredText"] != "second prompt" {
		t.Fatalf("unexpected rewind preview: code=%d body=%+v", code, prev)
	}

	if prev["fromId"] != entries[3].ID || prev["leafId"] != entries[1].ID {
		t.Fatalf("missing preview boundary: %+v", prev)
	}
	if code, _ := doJSON(http.MethodPost, "/api/turns/rewind", map[string]any{"entryId": u2ID, "fromId": entries[1].ID}); code != http.StatusConflict || rt.Store().LeafID() != entries[3].ID {
		t.Fatalf("stale preview status: %d", code)
	}

	// 2. Branch before turn 2 creates a child session with parentId=origID and leaves orig untouched.
	code, br := doJSON(http.MethodPost, "/api/turns/branch", map[string]any{"entryId": u2ID, "mode": "before"})
	if code != http.StatusOK || br["restoredText"] != "second prompt" || br["oldSessionId"] != origID {
		t.Fatalf("unexpected branch response: code=%d body=%+v", code, br)
	}
	branchID := br["newSessionId"].(string)
	if rt.Store().ID() != branchID || rt.Store().ParentID() != origID || len(rt.Store().Entries()) != 2 {
		t.Fatalf("unexpected branched store state: id=%s parent=%s entries=%d", rt.Store().ID(), rt.Store().ParentID(), len(rt.Store().Entries()))
	}

	// 3. Rewind branch before turn 1 restores "first prompt" and leaves 0 entries.
	code, rw := doJSON(http.MethodPost, "/api/turns/rewind", map[string]any{"entryId": u1ID, "mode": "before"})
	if code != http.StatusOK || rw["restoredText"] != "first prompt" || len(rt.Store().Entries()) != 0 {
		t.Fatalf("unexpected rewind response: code=%d body=%+v entries=%d", code, rw, len(rt.Store().Entries()))
	}

	// History still includes the old branch tip after rewinding to the root.
	code, tree := doJSON(http.MethodGet, "/api/turns/tree", nil)
	if code != http.StatusOK || tree["leafId"] != "" || len(tree["nodes"].([]any)) != 2 {
		t.Fatalf("unexpected tree response: %d %+v", code, tree)
	}
	selectTip := map[string]any{"fromId": "", "entryId": entries[1].ID}
	if code, _ := doJSON(http.MethodPost, "/api/turns/select", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("missing target status: %d", code)
	}
	if code, _ := doJSON(http.MethodPost, "/api/turns/select", selectTip); code != http.StatusOK ||
		rt.Store().ID() != branchID || len(rt.Store().Entries()) != 2 {
		t.Fatalf("select tip status: %d", code)
	}
	if code, _ := doJSON(http.MethodPost, "/api/turns/select", selectTip); code != http.StatusConflict {
		t.Fatalf("stale selection status: %d", code)
	}
	if turn.Load() != 2 {
		t.Fatal("restoring the previous path unexpectedly ran the model")
	}

	// 4. Rename & pin original session via PATCH /api/sessions/{id}.
	code, _ = doJSON(http.MethodPatch, "/api/sessions/"+origID, map[string]any{"title": "Main Investigation", "pinned": true})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on PATCH session, got %d", code)
	}

	// 5. Cross-session search finds secret_keyword_xyz in original session with exact EntryID.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/sessions/search?q=secret_keyword_xyz", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	sResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var searchBody struct {
		Results []SessionSearchResultDTO `json:"results"`
	}
	_ = json.NewDecoder(sResp.Body).Decode(&searchBody)
	sResp.Body.Close()
	if len(searchBody.Results) != 1 || searchBody.Results[0].Session.ID != origID || searchBody.Results[0].Session.Title != "Main Investigation" {
		t.Fatalf("unexpected search results: %+v", searchBody.Results)
	}
	if len(searchBody.Results[0].Matches) == 0 || searchBody.Results[0].Matches[0].EntryID != entries[3].ID {
		t.Fatalf("expected match entryId=%s, got %+v", entries[3].ID, searchBody.Results[0].Matches)
	}

	// 6. Deleting the active branch session switches cleanly to a fresh session.
	code, del := doJSON(http.MethodDelete, "/api/sessions/"+branchID, nil)
	if code != http.StatusOK || del["switched"] != true || rt.Store().ID() == branchID {
		t.Fatalf("unexpected delete active session response: code=%d body=%+v active=%s", code, del, rt.Store().ID())
	}
}

func TestWebBashToolPreservesFullMultilineCommand(t *testing.T) {
	dir := t.TempDir()
	longCmd := "set -euo pipefail\n# multi-line script exceeding 90 character summary limit\necho \"line-one-marker\"\necho \"line-two-tail-marker\""

	store := session.NewMemory(dir)
	_, _ = store.AppendContent(llm.UserContent("run script"), "", "", nil)
	_, _ = store.AppendContent(&genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{
				ID:   "bash-ml-1",
				Name: "bash",
				Args: map[string]any{"command": longCmd + "\n"},
			}},
		},
	}, "gemini-2.5-pro", "stop", nil)
	_, _ = store.AppendContent(genai.NewContentFromParts([]*genai.Part{
		llm.NewFunctionResponsePart(&genai.FunctionCall{ID: "bash-ml-1", Name: "bash"}, "line-one-marker\nline-two-tail-marker", nil),
	}, genai.RoleUser), "", "", nil)

	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     store,
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	const tok = "cmd-tok"
	ts := httptest.NewUnstartedServer(nil)
	srv := NewServer(rt, tok, ts.Listener.Addr().String(), nil)
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, closeStream := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream()

	snapFrame := waitFrame(t, ch, 3*time.Second)
	var snap SnapshotDTO
	if err := json.Unmarshal([]byte(snapFrame.Data), &snap); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range snap.Items {
		if it.Kind == "tool" && it.ToolKey == "bash-ml-1" {
			found = true
			if it.ToolCmd != longCmd {
				t.Fatalf("expected full multiline ToolCmd:\ngot:  %q\nwant: %q", it.ToolCmd, longCmd)
			}
			if !strings.HasSuffix(it.ToolArg, "...") {
				t.Fatalf("expected truncated 1-line ToolArg summary, got %q", it.ToolArg)
			}
		}
	}
	if !found {
		t.Fatalf("bash-ml-1 tool item not found in snapshot: %+v", snap.Items)
	}
}

func TestFormatToolMeta(t *testing.T) {
	cases := []struct {
		name string
		meta map[string]any
		want string
	}{
		{
			name: "bash failed truncated",
			meta: map[string]any{"exit_code": 2, "duration": "1.25s", "truncated": true},
			want: "exit 2 · 1.25s · truncated",
		},
		{
			name: "bash ok",
			meta: map[string]any{"exit_code": 0, "duration": "42ms"},
			want: "42ms",
		},
		{
			name: "edit single",
			meta: map[string]any{"edits": 1, "path": "foo.go"},
			want: "1 edit",
		},
		{
			name: "edit multiple",
			meta: map[string]any{"edits": 3},
			want: "3 edits",
		},
		{
			name: "write lines and bytes",
			meta: map[string]any{"lines": 40, "bytes": 1024},
			want: "40 lines · 1.0KB",
		},
		{
			name: "read lines truncated",
			meta: map[string]any{"total_lines": 500, "file_size": int64(20480), "truncated": true},
			want: "500 lines · truncated",
		},
		{
			name: "empty",
			meta: nil,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatToolMeta(tc.meta); got != tc.want {
				t.Fatalf("formatToolMeta(%v) = %q, want %q", tc.meta, got, tc.want)
			}
		})
	}
}

func TestWebBatchAMetadataAndConstraints(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("alpha\nbeta\ngamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var callNum atomic.Int32
	fakeStream := func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		n := callNum.Add(1)
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			if n == 1 {
				// First model turn calls the read-only read tool.
				yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						Content: &genai.Content{
							Role: genai.RoleModel,
							Parts: []*genai.Part{
								{FunctionCall: &genai.FunctionCall{
									ID:   "read-1",
									Name: "read",
									Args: map[string]any{"path": "sample.txt"},
								}},
							},
						},
						FinishReason: genai.FinishReasonStop,
					}},
				}, nil)
				return
			}
			// Second model turn stops due to max output tokens ("length").
			yield(&genai.GenerateContentResponse{
				Candidates: []*genai.Candidate{{
					Content:      genai.NewContentFromText("partial response truncated by limit", genai.RoleModel),
					FinishReason: genai.FinishReasonMaxTokens,
				}},
			}, nil)
		}
	}

	store, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	u0ID, err := store.AppendContent(llm.UserContent("older turn"), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.AppendCompaction(session.CompactionRecord{
		Summary:      "Summary of earlier work.",
		FirstKeptID:  u0ID,
		TokensBefore: 12345,
		Reason:       "auto",
	})
	if err != nil {
		t.Fatal(err)
	}

	rt := agent.NewRuntime(agent.Config{
		Stream:     fakeStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      store,
		CWD:        dir,
		SessionDir: sessDir,
		Model:      "gemini-3-pro-preview",
	})

	const tok = "ba-tok"
	ts := httptest.NewUnstartedServer(nil)
	host := ts.Listener.Addr().String()
	srv := NewServer(rt, tok, host, nil)
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, closeStream := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream()

	// 1. Initial snapshot exposes model thinking metadata + persisted compaction reason & FirstKeptID.
	snapFrame := waitFrame(t, ch, 3*time.Second)
	var snap SnapshotDTO
	if err := json.Unmarshal([]byte(snapFrame.Data), &snap); err != nil {
		t.Fatal(err)
	}
	var sawPro, sawFlash bool
	for _, m := range snap.Models {
		if m.ID == "gemini-3-pro-preview" {
			sawPro = true
			if m.ThinkingStyle != "level" || m.AllowDisable {
				t.Fatalf("unexpected gemini-3-pro-preview constraints: %+v", m)
			}
		}
		if m.ID == "gemini-2.5-flash" {
			sawFlash = true
			if m.ThinkingStyle != "budget" || !m.AllowDisable {
				t.Fatalf("unexpected gemini-2.5-flash constraints: %+v", m)
			}
		}
	}
	if !sawPro || !sawFlash {
		t.Fatalf("expected curated Pro and Flash models in snapshot, got %+v", snap.Models)
	}
	if snap.Stats.ThinkingStyle != "level" || snap.Stats.AllowDisable || snap.Stats.ModelDescription == "" {
		t.Fatalf("expected model thinking metadata on StatsDTO, got %+v", snap.Stats)
	}
	foundComp := false
	for _, it := range snap.Items {
		if it.Kind == "compaction" {
			foundComp = true
			if it.CompactFirstKeptID != u0ID || it.CompactReason != "auto" {
				t.Fatalf("expected compaction firstKeptId=%q reason=auto, got %+v", u0ID, it)
			}
		}
	}
	if !foundComp {
		t.Fatalf("compaction item missing from initial snapshot: %+v", snap.Items)
	}

	// 2. Run a prompt that invokes read tool and ends with FinishReasonMaxTokens ("length").
	body, _ := json.Marshal(map[string]any{"text": "read sample.txt"})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/input", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Origin", "http://"+host)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/input, got %d", resp.StatusCode)
	}

	var liveSpan *session.Span
	var gotToolMeta string
	var gotToolReadOnly bool
	var gotStopReason string
	started := false
	idle := false
	deadline := time.After(5 * time.Second)
	for !(gotToolMeta != "" && gotStopReason == "length" && idle) {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for Batch A SSE events (meta=%q stopReason=%q idle=%v)", gotToolMeta, gotStopReason, idle)
		case f := <-ch:
			switch f.Event {
			case "tool_end":
				var te struct {
					Item ViewItem `json:"item"`
				}
				_ = json.Unmarshal([]byte(f.Data), &te)
				if te.Item.ToolName == "read" {
					liveSpan = te.Item.Span
					gotToolMeta = te.Item.ToolMeta
					gotToolReadOnly = te.Item.ToolReadOnly
				}
			case "assistant_end":
				var ae struct {
					StopReason string `json:"stopReason"`
				}
				_ = json.Unmarshal([]byte(f.Data), &ae)
				if ae.StopReason != "" {
					gotStopReason = ae.StopReason
				}
			case "run_state":
				var rs RunStateDTO
				_ = json.Unmarshal([]byte(f.Data), &rs)
				if rs.Running {
					started = true
				} else if started {
					idle = true
				}
			}
		}
	}
	if !gotToolReadOnly || !strings.Contains(gotToolMeta, "lines") {
		t.Fatalf("expected read tool meta with lines and readOnly=true, got readOnly=%v meta=%q", gotToolReadOnly, gotToolMeta)
	}

	// 3. Reconnecting SSE replays persisted StopReason=="length" in snapshot.
	ch2, closeStream2 := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream2()
	snap2Frame := waitFrame(t, ch2, 3*time.Second)
	var snap2 SnapshotDTO
	if err := json.Unmarshal([]byte(snap2Frame.Data), &snap2); err != nil {
		t.Fatal(err)
	}
	sawTruncReplay := false
	sawReadMetaReplay := false
	for _, it := range snap2.Items {
		if it.Kind == "assistant" && it.StopReason == "length" {
			sawTruncReplay = true
		}
		if it.Kind == "tool" && it.ToolName == "read" && strings.Contains(it.ToolMeta, "3 lines") {
			sawReadMetaReplay = true
		}
	}
	if !sawTruncReplay {
		t.Fatalf("expected StopReason=length in reconnected snapshot, got %+v", snap2.Items)
	}
	if !sawReadMetaReplay {
		t.Fatalf("expected persisted ToolMeta ('3 lines') replayed on read tool in snapshot, got %+v", snap2.Items)
	}

	// Rebuild from disk without using the live transcript or the SSE broker.
	if liveSpan == nil || liveSpan.Status != "done" || liveSpan.End < liveSpan.Start {
		t.Fatalf("missing read timing on tool_end: %+v", liveSpan)
	}
	reopened, err := session.Open(store.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	var replay webTranscript
	replay.loadFromStore(rt, reopened)
	var spans []*session.Span
	for _, rec := range replay.items {
		if rec.item.Span != nil {
			spans = append(spans, rec.item.Span)
		}
	}
	if len(spans) != 3 || spans[1].ID != liveSpan.ID || spans[1].End != liveSpan.End ||
		spans[1].ParentID != spans[0].ID || spans[1].RunID != spans[2].RunID ||
		len(spans[2].DependsOn) != 1 || spans[2].DependsOn[0] != spans[1].ID {
		t.Fatalf("trace lost on disk replay: %+v", replay.items)
	}

	// 4. GET /api/sessions exposes Model and CreatedAt on SessionSummaryDTO.
	sReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/sessions", nil)
	sReq.Header.Set("Authorization", "Bearer "+tok)
	sResp, err := http.DefaultClient.Do(sReq)
	if err != nil {
		t.Fatal(err)
	}
	var sBody struct {
		Sessions []SessionSummaryDTO `json:"sessions"`
	}
	_ = json.NewDecoder(sResp.Body).Decode(&sBody)
	sResp.Body.Close()
	if len(sBody.Sessions) == 0 || sBody.Sessions[0].Model != "gemini-3-pro-preview" || sBody.Sessions[0].CreatedAt == "" {
		t.Fatalf("expected Model and CreatedAt in /api/sessions, got %+v", sBody.Sessions)
	}
}

func TestWebStaticETagAndNotModified(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})
	const tok = "etag-tok"
	srv := NewServer(rt, tok, "", nil)
	defer srv.Stop()

	for _, path := range []string{
		"/static/app.js",
		"/static/state.js",
		"/static/markdown.js",
		"/static/diff.js",
		"/static/modal.js",
		"/static/cards.js",
		"/static/transcript.js",
		"/static/find.js",
		"/static/sidebar.js",
		"/static/composer.js",
		"/static/app.css",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d", path, rec.Code)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("GET %s: expected non-empty ETag header", path)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-cache" {
			t.Fatalf("GET %s: expected Cache-Control private, no-cache, got %q", path, cc)
		}

		// Exact ETag returns 304 with empty body.
		rec304 := httptest.NewRecorder()
		req304 := httptest.NewRequest(http.MethodGet, path, nil)
		req304.Header.Set("Authorization", "Bearer "+tok)
		req304.Header.Set("If-None-Match", etag)
		srv.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
			t.Fatalf("GET %s with matching ETag: expected 304 empty body, got code=%d len=%d", path, rec304.Code, rec304.Body.Len())
		}

		// Weak ETag prefix also matches per RFC 9110 weak comparison.
		recWeak := httptest.NewRecorder()
		reqWeak := httptest.NewRequest(http.MethodGet, path, nil)
		reqWeak.Header.Set("Authorization", "Bearer "+tok)
		reqWeak.Header.Set("If-None-Match", "W/"+etag)
		srv.ServeHTTP(recWeak, reqWeak)
		if recWeak.Code != http.StatusNotModified {
			t.Fatalf("GET %s with weak ETag: expected 304, got %d", path, recWeak.Code)
		}

		// Mismatched ETag returns 200 with full asset body.
		recMiss := httptest.NewRecorder()
		reqMiss := httptest.NewRequest(http.MethodGet, path, nil)
		reqMiss.Header.Set("Authorization", "Bearer "+tok)
		reqMiss.Header.Set("If-None-Match", `"stale-etag"`)
		srv.ServeHTTP(recMiss, reqMiss)
		if recMiss.Code != http.StatusOK || recMiss.Body.Len() == 0 {
			t.Fatalf("GET %s with stale ETag: expected 200 non-empty body, got code=%d len=%d", path, recMiss.Code, recMiss.Body.Len())
		}
	}
}

func TestWebAssistantDeltaCoalescingAndOrder(t *testing.T) {
	dir := t.TempDir()

	// Emit 24 rapid thought chunks followed by 24 rapid text chunks in one turn.
	var expectedThought, expectedText strings.Builder
	for i := 0; i < 24; i++ {
		expectedThought.WriteString("t")
		expectedText.WriteString("a")
	}

	burstStream := func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
		return func(yield func(*genai.GenerateContentResponse, error) bool) {
			for i := 0; i < 24; i++ {
				if !yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						Content: &genai.Content{
							Role:  genai.RoleModel,
							Parts: []*genai.Part{{Text: "t", Thought: true}},
						},
					}},
				}, nil) {
					return
				}
			}
			for i := 0; i < 24; i++ {
				fr := genai.FinishReasonUnspecified
				if i == 23 {
					fr = genai.FinishReasonStop
				}
				if !yield(&genai.GenerateContentResponse{
					Candidates: []*genai.Candidate{{
						Content: &genai.Content{
							Role:  genai.RoleModel,
							Parts: []*genai.Part{{Text: "a"}},
						},
						FinishReason: fr,
					}},
				}, nil) {
					return
				}
			}
		}
	}

	rt := agent.NewRuntime(agent.Config{
		Stream:    burstStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	const tok = "coal-tok"
	ts := httptest.NewUnstartedServer(nil)
	host := ts.Listener.Addr().String()
	srv := NewServer(rt, tok, host, nil)
	ts.Config.Handler = srv
	ts.Start()
	defer ts.Close()
	defer srv.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, closeStream := openSSE(t, ctx, ts.URL+"/api/events", tok)
	defer closeStream()
	_ = waitFrame(t, ch, 3*time.Second) // initial snapshot

	body, _ := json.Marshal(map[string]any{"text": "burst test"})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/input", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Origin", "http://"+host)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/input, got %d", resp.StatusCode)
	}

	var gotThought, gotText strings.Builder
	deltaFrames := 0
	sawEnd := false
	deadline := time.After(5 * time.Second)
	for !sawEnd {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for assistant_end (thought=%q text=%q frames=%d)", gotThought.String(), gotText.String(), deltaFrames)
		case f := <-ch:
			switch f.Event {
			case "assistant_delta":
				deltaFrames++
				var d struct {
					Kind  string `json:"kind"`
					Delta string `json:"delta"`
				}
				_ = json.Unmarshal([]byte(f.Data), &d)
				if d.Kind == "thought" {
					gotThought.WriteString(d.Delta)
				} else if d.Kind == "text" {
					gotText.WriteString(d.Delta)
				}
			case "assistant_end":
				sawEnd = true
			}
		}
	}

	if gotThought.String() != expectedThought.String() {
		t.Fatalf("thought mismatch: got %q (%d), want %q (%d)", gotThought.String(), gotThought.Len(), expectedThought.String(), expectedThought.Len())
	}
	if gotText.String() != expectedText.String() {
		t.Fatalf("text mismatch: got %q (%d), want %q (%d)", gotText.String(), gotText.Len(), expectedText.String(), expectedText.Len())
	}
	if deltaFrames >= 48 {
		t.Fatalf("expected 48 rapid deltas to coalesce into fewer SSE frames, got %d", deltaFrames)
	}
}

func TestWebExclusiveSessionOpSerializesConcurrentInput(t *testing.T) {
	dir := t.TempDir()
	rt := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     session.NewMemory(dir),
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})

	const tok = "excl-tok"
	srv := NewServer(rt, tok, "", nil)
	defer srv.Stop()

	opEntered := make(chan struct{})
	releaseOp := make(chan struct{})
	opDone := make(chan error, 1)

	go func() {
		_, err := srv.runExclusiveSessionOp("busy", func() (int, []sessionOpFollowup, error) {
			close(opEntered)
			<-releaseOp
			return http.StatusOK, nil, nil
		})
		opDone <- err
	}()

	<-opEntered

	// While exclusive op is active, /api/input must report busy (cannot race ahead of snapshot).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/input", strings.NewReader(`{"text":"hello"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 JSON busy response, got %d", rec.Code)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["status"] != "busy" {
		t.Fatalf("expected status=busy while exclusive session op is in progress, got %+v", out)
	}

	// Releasing op must broadcast snapshot, clear s.switching, and accept subsequent input cleanly.
	close(releaseOp)
	if err := <-opDone; err != nil {
		t.Fatalf("runExclusiveSessionOp failed: %v", err)
	}
	srv.mu.Lock()
	stillSwitching := srv.switching
	srv.mu.Unlock()
	if stillSwitching {
		t.Fatalf("expected s.switching to be false after runExclusiveSessionOp completes")
	}

	// Error path must also release s.switching via defer.
	code, err := srv.runExclusiveSessionOp("busy", func() (int, []sessionOpFollowup, error) {
		return http.StatusBadRequest, nil, errors.New("boom")
	})
	if code != http.StatusBadRequest || err == nil {
		t.Fatalf("expected 400 boom, got code=%d err=%v", code, err)
	}
	srv.mu.Lock()
	stillSwitching = srv.switching
	srv.mu.Unlock()
	if stillSwitching {
		t.Fatalf("expected s.switching to be released after failed op")
	}
}

func TestWebImageBlobEndpointAndSecurity(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")

	store, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	pngData := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
	}
	content := &genai.Content{
		Role: genai.RoleUser,
		Parts: []*genai.Part{
			genai.NewPartFromText("check this image"),
			genai.NewPartFromBytes(pngData, "image/png"),
		},
	}
	if _, err := store.AppendContent(content, "", "", nil); err != nil {
		t.Fatal(err)
	}
	reopened, err := session.Open(store.FilePath())
	if err != nil {
		t.Fatal(err)
	}

	rt := agent.NewRuntime(agent.Config{
		Stream:     noopStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      reopened,
		CWD:        dir,
		SessionDir: sessDir,
		Model:      "gemini-2.5-pro",
	})

	const tok = "blob-tok"
	srv := NewServer(rt, tok, "", nil)
	defer srv.Stop()

	// 1. Snapshot includes structured ImageRefs with authenticated /api/blobs/<sha256> URL.
	srv.mu.Lock()
	snap := srv.buildSnapshotLocked()
	srv.mu.Unlock()
	if len(snap.Items) != 1 || len(snap.Items[0].ImageRefs) != 1 {
		t.Fatalf("expected 1 user item with 1 imageRef, got %+v", snap.Items)
	}
	ref := snap.Items[0].ImageRefs[0]
	if !session.IsValidSHA256Hex(ref.SHA256) || ref.URL != "/api/blobs/"+ref.SHA256 {
		t.Fatalf("unexpected imageRef: %+v", ref)
	}

	// 2. Unauthenticated GET /api/blobs/<hash> is rejected with 401.
	rec401 := httptest.NewRecorder()
	srv.ServeHTTP(rec401, httptest.NewRequest(http.MethodGet, ref.URL, nil))
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec401.Code)
	}

	// 3. Authenticated GET /api/blobs/<hash> serves the PNG with strict security/cache headers.
	rec200 := httptest.NewRecorder()
	req200 := httptest.NewRequest(http.MethodGet, ref.URL, nil)
	req200.Header.Set("Authorization", "Bearer "+tok)
	srv.ServeHTTP(rec200, req200)
	if rec200.Code != http.StatusOK {
		t.Fatalf("expected 200 for persisted blob, got %d", rec200.Code)
	}
	if ct := rec200.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("expected Content-Type image/png, got %q", ct)
	}
	if csp := rec200.Header().Get("Content-Security-Policy"); csp != "default-src 'none'" {
		t.Fatalf("expected strict CSP on blob response, got %q", csp)
	}
	if !bytes.Equal(rec200.Body.Bytes(), pngData) {
		t.Fatalf("blob bytes mismatch")
	}

	// 4. Invalid hash returns 400; missing valid hash returns 404.
	rec400 := httptest.NewRecorder()
	req400 := httptest.NewRequest(http.MethodGet, "/api/blobs/not-a-valid-hash", nil)
	req400.Header.Set("Authorization", "Bearer "+tok)
	srv.ServeHTTP(rec400, req400)
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid blob hash, got %d", rec400.Code)
	}

	missingHash := strings.Repeat("a", 64)
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, "/api/blobs/"+missingHash, nil)
	req404.Header.Set("Authorization", "Bearer "+tok)
	srv.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown blob hash, got %d", rec404.Code)
	}

	// 5. Non-raster payloads (e.g. SVG/HTML placed in blobs dir) must be blocked with 415.
	svgHash := strings.Repeat("b", 64)
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	if err := os.WriteFile(filepath.Join(sessDir, "blobs", svgHash), svgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	rec415 := httptest.NewRecorder()
	req415 := httptest.NewRequest(http.MethodGet, "/api/blobs/"+svgHash, nil)
	req415.Header.Set("Authorization", "Bearer "+tok)
	srv.ServeHTTP(rec415, req415)
	if rec415.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for SVG payload, got %d", rec415.Code)
	}

	// 6. Ephemeral (--no-session) memory store still serves uploaded images via memory fallback.
	memStore := session.NewMemory(dir)
	_, _ = memStore.AppendContent(content, "", "", nil)
	memRT := agent.NewRuntime(agent.Config{
		Stream:    noopStream,
		Tools:     tool.DefaultRegistry(dir, ""),
		Store:     memStore,
		CWD:       dir,
		Model:     "gemini-2.5-pro",
		NoSession: true,
	})
	memSrv := NewServer(memRT, tok, "", nil)
	defer memSrv.Stop()
	recMem := httptest.NewRecorder()
	reqMem := httptest.NewRequest(http.MethodGet, ref.URL, nil)
	reqMem.Header.Set("Authorization", "Bearer "+tok)
	memSrv.ServeHTTP(recMem, reqMem)
	if recMem.Code != http.StatusOK || !bytes.Equal(recMem.Body.Bytes(), pngData) {
		t.Fatalf("expected 200 from ephemeral memory blob fallback, got code=%d", recMem.Code)
	}
}

func TestWebPingUnblockedDuringExclusiveOpAndCachedMetaSync(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	store, err := session.New(dir, sessDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendContent(llm.UserContent("hello"), "", "", nil); err != nil {
		t.Fatal(err)
	}

	rt := agent.NewRuntime(agent.Config{
		Stream:     noopStream,
		Tools:      tool.DefaultRegistry(dir, ""),
		Store:      store,
		CWD:        dir,
		SessionDir: sessDir,
		Model:      "gemini-2.5-pro",
	})

	const tok = "sync-tok"
	srv := NewServer(rt, tok, "", nil)
	defer srv.Stop()

	// 1. /api/ping must remain responsive while runExclusiveSessionOp is executing.
	opEntered := make(chan struct{})
	releaseOp := make(chan struct{})
	opDone := make(chan error, 1)
	go func() {
		_, opErr := srv.runExclusiveSessionOp("busy", func() (int, []sessionOpFollowup, error) {
			close(opEntered)
			<-releaseOp
			return http.StatusOK, nil, nil
		})
		opDone <- opErr
	}()
	<-opEntered

	pingDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		srv.ServeHTTP(rec, req)
		pingDone <- rec.Code
	}()
	select {
	case code := <-pingDone:
		if code != http.StatusOK {
			t.Fatalf("expected 200 from /api/ping during exclusive op, got %d", code)
		}
	case <-time.After(time.Second):
		close(releaseOp)
		t.Fatalf("/api/ping blocked during runExclusiveSessionOp")
	}
	close(releaseOp)
	if err := <-opDone; err != nil {
		t.Fatalf("runExclusiveSessionOp: %v", err)
	}

	// 2. PATCH /api/sessions/{id} updates cached activeMeta reflected in buildSnapshotLocked().
	patchRec := httptest.NewRecorder()
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/sessions/"+store.ID(), strings.NewReader(`{"title":"Cached Title","pinned":true}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("Authorization", "Bearer "+tok)
	srv.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH session failed: code=%d body=%s", patchRec.Code, patchRec.Body.String())
	}
	srv.mu.Lock()
	snap := srv.buildSnapshotLocked()
	srv.mu.Unlock()
	if snap.Stats.Title != "Cached Title" || !snap.Stats.Pinned {
		t.Fatalf("expected cached stats Title='Cached Title' Pinned=true, got %+v", snap.Stats)
	}

	// 3. /rename slash command also refreshes cached activeMeta.
	renameRec := httptest.NewRecorder()
	renameReq := httptest.NewRequest(http.MethodPost, "/api/input", strings.NewReader(`{"text":"/rename Slash Renamed"}`))
	renameReq.Header.Set("Content-Type", "application/json")
	renameReq.Header.Set("Authorization", "Bearer "+tok)
	srv.ServeHTTP(renameRec, renameReq)
	if renameRec.Code != http.StatusOK {
		t.Fatalf("/rename failed: code=%d body=%s", renameRec.Code, renameRec.Body.String())
	}
	srv.mu.Lock()
	snap2 := srv.buildSnapshotLocked()
	srv.mu.Unlock()
	if snap2.Stats.Title != "Slash Renamed" {
		t.Fatalf("expected cached stats Title='Slash Renamed' after /rename, got %+v", snap2.Stats)
	}
}
