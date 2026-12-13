package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"pi-go/internal/agent"
	"pi-go/internal/app"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

const (
	// DefaultAddr binds exclusively to IPv4 loopback on an ephemeral port so multiple
	// `pi` instances in different directories never collide.
	DefaultAddr = "127.0.0.1:0"

	tokenCookiePrefix   = "pi_token"
	maxJSONRequestBytes = 32 << 20 // 32 MiB (accommodates base64-encoded images up to 15 MiB)
	sseSubscriberBuffer = 1024
	sseKeepalivePeriod  = 20 * time.Second
)

// Options configures the local WebUI server.
type Options struct {
	Addr          string // Loopback listen address (default: 127.0.0.1:0)
	InitialPrompt string // Optional prompt submitted immediately on startup
	NoOpen        bool   // When true, print the URL without opening the browser
	Token         string // Optional fixed auth token (random 256-bit hex if empty)
}

// --- Wire DTOs ---

// UsageDTO mirrors llm.Usage in camelCase for the WebUI.
type UsageDTO struct {
	InputTokens   int `json:"inputTokens"`
	OutputTokens  int `json:"outputTokens"`
	ThoughtTokens int `json:"thoughtTokens"`
	CachedTokens  int `json:"cachedTokens"`
	TotalTokens   int `json:"totalTokens"`
}

// StatsDTO mirrors agent.SessionStats for header/sidebar telemetry.
type StatsDTO struct {
	SessionID     string   `json:"sessionId"`
	SessionPath   string   `json:"sessionPath"`
	Ephemeral     bool     `json:"ephemeral,omitempty"`
	CWD           string   `json:"cwd"`
	Model         string   `json:"model"`
	ThinkingLevel string   `json:"thinkingLevel"`
	ContextTokens int      `json:"contextTokens"`
	ContextWindow int      `json:"contextWindow"`
	TotalUsage    UsageDTO `json:"totalUsage"`
	EntryCount    int      `json:"entryCount"`
}

// ModelDTO describes a curated Gemini model for the WebUI picker.
type ModelDTO struct {
	ID            string `json:"id"`
	Description   string `json:"description"`
	ContextWindow int    `json:"contextWindow"`
}

// RunStateDTO describes active generation/tool execution and steering queues.
type RunStateDTO struct {
	Running       bool   `json:"running"`
	RunningPrompt bool   `json:"runningPrompt"`
	RunLabel      string `json:"runLabel"`
	StartedAtMs   int64  `json:"startedAtMs"`
	QueuedCount   int    `json:"queuedCount"`
	QueuedPreview string `json:"queuedPreview,omitempty"`
}

// SnapshotDTO is sent as the initial SSE frame so every tab and reload is atomically in sync.
type SnapshotDTO struct {
	Items          []ViewItem             `json:"items"`
	Stats          StatsDTO               `json:"stats"`
	RunState       RunStateDTO            `json:"runState"`
	Models         []ModelDTO             `json:"models"`
	ThinkingLevels []string               `json:"thinkingLevels"`
	Commands       []app.SlashCommandInfo `json:"commands"`
	Tools          []string               `json:"tools"`
}

// SessionSummaryDTO describes a saved session for the WebUI sessions sidebar.
type SessionSummaryDTO struct {
	ID           string `json:"id"`
	Path         string `json:"path"`
	UpdatedAt    string `json:"updatedAt"`
	MessageCount int    `json:"messageCount"`
	FileSize     int64  `json:"fileSize"`
	Preview      string `json:"preview"`
	Current      bool   `json:"current"`
}

type queuedInput struct {
	Text    string
	Uploads []app.ImageUpload
}

type sseMessage struct {
	event string
	data  []byte
}

type subscriber struct {
	ch chan sseMessage
}

// Server serves the embedded WebUI, REST actions, and live SSE event stream over a shared agent.Runtime.
type Server struct {
	rt           *agent.Runtime
	token        string
	allowedHosts map[string]struct{}
	cookieName   string
	onQuit       func()

	fileCache app.FileIndexCache
	mux       *http.ServeMux

	mu              sync.Mutex
	transcript      webTranscript
	running         bool
	runningPrompt   bool
	runLabel        string
	runStartedAt    time.Time
	runErrorShown   bool
	cancelRun       context.CancelFunc
	runDone         chan struct{}
	queuedSteering  []queuedInput
	queuedFollowUps []queuedInput

	subs         map[*subscriber]struct{}
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
}

// NewServer constructs a configured HTTP handler for the WebUI backed by rt.
// allowedHost enforces Host/Origin validation against DNS rebinding and CSRF; when empty
// (e.g. in unit tests), Host/Origin checks still block cross-site requests and require auth.
func NewServer(rt *agent.Runtime, token, allowedHost string, onQuit func()) *Server {
	allowedHosts, cookieName := buildHostPolicy(allowedHost)
	s := &Server{
		rt:           rt,
		token:        token,
		allowedHosts: allowedHosts,
		cookieName:   cookieName,
		onQuit:       onQuit,
		subs:         make(map[*subscriber]struct{}),
		shutdownCh:   make(chan struct{}),
	}
	s.transcript.loadEntries(rt, rt.Store().Entries())
	s.fileCache.Warmup(rt.CWD())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /api/ping", s.withAPIAuth(s.handlePing))
	mux.HandleFunc("GET /api/events", s.withAPIAuth(s.handleEvents))
	mux.HandleFunc("POST /api/input", s.withAPIAuth(s.handleInput))
	mux.HandleFunc("POST /api/cancel", s.withAPIAuth(s.handleCancel))
	mux.HandleFunc("GET /api/sessions", s.withAPIAuth(s.handleListSessions))
	mux.HandleFunc("POST /api/sessions/switch", s.withAPIAuth(s.handleSwitchSession))
	mux.HandleFunc("POST /api/config", s.withAPIAuth(s.handleConfig))
	mux.HandleFunc("GET /api/files", s.withAPIAuth(s.handleFiles))
	s.mux = mux
	return s
}

// buildHostPolicy derives the allowed Host headers (exact bound host:port plus localhost:<port>)
// and a per-port cookie name so multiple concurrent `pi` instances on 127.0.0.1 never overwrite
// each other's session cookies (RFC 6265 cookies are scoped by host, not port).
func buildHostPolicy(allowedHost string) (map[string]struct{}, string) {
	allowedHost = strings.TrimSpace(allowedHost)
	if allowedHost == "" {
		return nil, tokenCookiePrefix
	}
	hosts := map[string]struct{}{
		strings.ToLower(allowedHost): {},
	}
	cookie := tokenCookiePrefix
	if _, port, err := net.SplitHostPort(allowedHost); err == nil && port != "" {
		hosts["localhost:"+port] = struct{}{}
		cookie = tokenCookiePrefix + "_" + port
	}
	return hosts, cookie
}

// CookieName returns the port-scoped auth cookie name used by this server instance.
func (s *Server) CookieName() string {
	return s.cookieName
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			fmt.Fprintf(os.Stderr, "pi-go web panic on %s %s: %v\n%s\n", r.Method, r.URL.Path, rec, debug.Stack())
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
		}
	}()
	s.mux.ServeHTTP(w, r)
}

// Stop cancels any active agent run, waits briefly for cleanup, and closes all SSE streams.
func (s *Server) Stop() {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
	})

	s.mu.Lock()
	cancel := s.cancelRun
	done := s.runDone
	for sub := range s.subs {
		close(sub.ch)
		delete(s.subs, sub)
	}
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

// SubmitInitial queues an initial CLI prompt through the exact same input pipeline as the WebUI.
func (s *Server) SubmitInitial(raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.submitLocked(raw, nil)
}

// Run binds a loopback HTTP listener, prints the tokenized URL, optionally opens the browser,
// and serves until ctx is cancelled or /quit is triggered from the WebUI.
func Run(ctx context.Context, rt *agent.Runtime, opts Options) error {
	addr := strings.TrimSpace(opts.Addr)
	if addr == "" {
		addr = DefaultAddr
	}
	if err := validateLoopbackAddr(addr); err != nil {
		return err
	}

	token := strings.TrimSpace(opts.Token)
	if token == "" {
		var err error
		token, err = generateToken()
		if err != nil {
			return fmt.Errorf("generate auth token: %w", err)
		}
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	boundHost := ln.Addr().String()

	runCtx, cancelRunCtx := context.WithCancel(ctx)
	defer cancelRunCtx()

	srv := NewServer(rt, token, boundHost, cancelRunCtx)
	defer srv.Stop()

	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout is intentionally 0 so long-lived SSE streams are never severed.
	}

	url := fmt.Sprintf("http://%s/?token=%s", boundHost, token)
	fmt.Printf("pi-go listening on http://%s\n", boundHost)
	fmt.Printf("Open: %s\n", url)
	fmt.Printf("Workspace: %s  (session: %s)\n", filepath.ToSlash(rt.CWD()), rt.Store().ID())
	fmt.Println("Press Ctrl+C to stop.")

	if !opts.NoOpen {
		go openBrowser(url)
	}
	if strings.TrimSpace(opts.InitialPrompt) != "" {
		srv.SubmitInitial(opts.InitialPrompt)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-runCtx.Done():
		srv.Stop()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutCtx)
		return <-errCh
	}
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid --addr %q (expected host:port, e.g. 127.0.0.1:0): %w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("refusing --addr %q: must bind to a loopback address (127.0.0.1, ::1, or localhost)", addr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing non-loopback --addr %q: pi-go grants shell/file access and must bind locally (127.0.0.1 or ::1)", addr)
	}
	return nil
}

func generateToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// --- Auth & Security Middleware ---

func (s *Server) validToken(candidate string) bool {
	if s.token == "" || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		if s.validToken(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))) {
			return true
		}
	}
	if c, err := r.Cookie(s.cookieName); err == nil && s.validToken(c.Value) {
		return true
	}
	return false
}

func (s *Server) validateHost(r *http.Request) bool {
	if len(s.allowedHosts) == 0 {
		return true
	}
	_, ok := s.allowedHosts[strings.ToLower(strings.TrimSpace(r.Host))]
	return ok
}

func (s *Server) validateSameOrigin(r *http.Request) bool {
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if len(s.allowedHosts) == 0 {
			return false
		}
		lower := strings.ToLower(origin)
		if !strings.HasPrefix(lower, "http://") {
			return false
		}
		originHost := strings.TrimPrefix(lower, "http://")
		if _, ok := s.allowedHosts[originHost]; !ok {
			return false
		}
	}
	return true
}

func (s *Server) withAPIAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if !s.validateHost(r) {
			writeJSONError(w, http.StatusForbidden, "invalid Host header")
			return
		}
		if !s.validateSameOrigin(r) {
			writeJSONError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		if !s.isAuthenticated(r) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized: open the tokenized URL printed by pi")
			return
		}
		if r.Method == http.MethodPost {
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			if ct != "" && !strings.HasPrefix(ct, "application/json") {
				writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
				return
			}
		}
		next(w, r)
	}
}

// --- HTTP Handlers ---

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'")

	if !s.validateHost(r) {
		http.Error(w, "invalid Host header", http.StatusForbidden)
		return
	}

	if qTok := r.URL.Query().Get("token"); qTok != "" {
		if !s.validToken(qTok) {
			http.Error(w, "invalid token — open the URL printed in your terminal", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     s.cookieName,
			Value:    s.token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	if !s.isAuthenticated(r) {
		http.Error(w, "unauthorized — open the tokenized URL printed by pi", http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sub := &subscriber{ch: make(chan sseMessage, sseSubscriberBuffer)}

	// Register subscriber and build the initial snapshot atomically under s.mu so
	// no live event can be missed or duplicated between snapshot and stream.
	s.mu.Lock()
	select {
	case <-s.shutdownCh:
		s.mu.Unlock()
		return
	default:
	}
	s.subs[sub] = struct{}{}
	snapBytes, _ := json.Marshal(s.buildSnapshotLocked())
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if _, exists := s.subs[sub]; exists {
			delete(s.subs, sub)
			close(sub.ch)
		}
		s.mu.Unlock()
	}()

	if _, err := fmt.Fprint(w, "retry: 1000\n\n"); err != nil {
		return
	}
	if !writeSSEFrame(w, flusher, "snapshot", snapBytes) {
		return
	}

	ticker := time.NewTicker(sseKeepalivePeriod)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case msg, ok := <-sub.ch:
			if !ok {
				return
			}
			if !writeSSEFrame(w, flusher, msg.event, msg.data) {
				return
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, event string, data []byte) bool {
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

type inputRequest struct {
	Text   string `json:"text"`
	Images []struct {
		Name       string `json:"name"`
		MIMEType   string `json:"mimeType"`
		DataBase64 string `json:"dataBase64"`
	} `json:"images"`
}

func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONRequestBytes)
	var req inputRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}

	uploads := make([]app.ImageUpload, 0, len(req.Images))
	for _, img := range req.Images {
		rawB64 := strings.TrimSpace(img.DataBase64)
		if idx := strings.Index(rawB64, ","); strings.HasPrefix(rawB64, "data:") && idx >= 0 {
			rawB64 = rawB64[idx+1:]
		}
		data, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid base64 image %q", img.Name))
			return
		}
		uploads = append(uploads, app.ImageUpload{
			Name:     img.Name,
			MIMEType: img.MIMEType,
			Data:     data,
		})
	}

	if strings.TrimSpace(req.Text) == "" && len(uploads) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty input")
		return
	}

	s.mu.Lock()
	quit, status := s.submitLocked(req.Text, uploads)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": status,
		"quit":   quit,
	})
	if quit && s.onQuit != nil {
		go s.onQuit()
	}
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cancel := s.cancelRun
	wasRunning := s.running
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"cancelled": wasRunning,
	})
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	list, err := session.ListSessions(s.rt.CWD(), s.rt.SessionDir())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	curID := s.rt.Store().ID()
	out := make([]SessionSummaryDTO, 0, len(list))
	for _, item := range list {
		out = append(out, SessionSummaryDTO{
			ID:           item.ID,
			Path:         item.Path,
			UpdatedAt:    item.UpdatedAt.Local().Format("2006-01-02 15:04"),
			MessageCount: item.MessageCount,
			FileSize:     item.FileSize,
			Preview:      item.Preview,
			Current:      item.ID == curID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

type switchSessionRequest struct {
	Ref string `json:"ref"`
}

func (s *Server) handleSwitchSession(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req switchSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		writeJSONError(w, http.StatusBadRequest, "missing session ref")
		return
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		writeJSONError(w, http.StatusConflict, "cannot switch sessions while a run is active")
		return
	}
	path, err := app.ResolveResumeTarget(s.rt.CWD(), s.rt.SessionDir(), ref)
	if err != nil {
		s.mu.Unlock()
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.rt.SwitchSession(path); err != nil {
		s.mu.Unlock()
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.transcript.loadEntries(s.rt, s.rt.Store().Entries())
	s.broadcastLocked("snapshot", s.buildSnapshotLocked())
	s.broadcastLocked("toast", map[string]any{
		"message": fmt.Sprintf("Resumed session %s (%s · %s)", s.rt.Store().ID(), s.rt.Model(), s.rt.ThinkingLevel()),
	})
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type configRequest struct {
	Model    string `json:"model"`
	Thinking string `json:"thinking"`
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req configRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		writeJSONError(w, http.StatusConflict, "cannot change model or thinking level while a run is active")
		return
	}
	if m := strings.TrimSpace(req.Model); m != "" {
		if err := s.rt.SetModel(m); err != nil {
			s.mu.Unlock()
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if t := strings.TrimSpace(req.Thinking); t != "" {
		lvl, ok := llm.ParseThinkingLevel(t)
		if !ok {
			s.mu.Unlock()
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid thinking level %q", t))
			return
		}
		if err := s.rt.SetThinking(lvl); err != nil {
			s.mu.Unlock()
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	st := statsDTOFromRuntime(s.rt)
	s.broadcastLocked("stats", st)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stats": st})
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	files := s.fileCache.Match(s.rt.CWD(), q, 24)
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

// --- Run Orchestration & Event Broadcast ---

func (s *Server) submitLocked(raw string, uploads []app.ImageUpload) (quit bool, status string) {
	parsed := app.ParseInput(raw)
	if len(uploads) > 0 && parsed.Kind != app.InputPrompt {
		// Treat inputs carrying explicit image uploads as prompts rather than commands.
		parsed = app.ParsedInput{Kind: app.InputPrompt, Raw: strings.TrimSpace(raw)}
	}

	if s.running {
		if parsed.Kind != app.InputPrompt {
			s.broadcastLocked("toast", map[string]any{
				"message": "Wait for the active run to finish (or press Esc) before running /commands or !bash.",
			})
			return false, "busy"
		}
		if s.runningPrompt {
			content, _, warnings := app.BuildUserContentWithImages(s.rt.CWD(), parsed.Raw, uploads...)
			for _, w := range warnings {
				if item := s.transcript.appendNotice(w, true); item != nil {
					s.broadcastLocked("item_add", map[string]any{"item": *item})
				}
			}
			s.rt.EnqueueSteering(content)
			s.queuedSteering = append(s.queuedSteering, queuedInput{Text: parsed.Raw, Uploads: uploads})
			s.broadcastLocked("run_state", s.buildRunStateLocked())
			return false, "steered"
		}
		s.queuedFollowUps = append(s.queuedFollowUps, queuedInput{Text: parsed.Raw, Uploads: uploads})
		s.broadcastLocked("run_state", s.buildRunStateLocked())
		return false, "queued"
	}

	switch parsed.Kind {
	case app.InputSlash:
		outcome := app.HandleSlashCommand(s.rt, parsed.Command, parsed.Args)
		switch outcome.Action {
		case app.ActionQuit:
			s.broadcastLocked("shutdown", map[string]any{"reason": "Session closed via /quit."})
			return true, "quit"
		case app.ActionCompact:
			s.startAsyncRunLocked("Compacting context...", false, func(ctx context.Context, emit func(agent.Event)) error {
				_, err := s.rt.Compact(ctx, outcome.ArgText, emit)
				return err
			})
			return false, "compacting"
		case app.ActionReloadHistory:
			s.transcript.loadEntries(s.rt, s.rt.Store().Entries())
			s.broadcastLocked("snapshot", s.buildSnapshotLocked())
			if outcome.Notice != "" {
				s.broadcastLocked("toast", map[string]any{"message": outcome.Notice})
			}
			return false, "reloaded"
		default:
			if outcome.Err != nil {
				if item := s.transcript.appendNotice(outcome.Err.Error(), true); item != nil {
					s.broadcastLocked("item_add", map[string]any{"item": *item})
				}
			} else if outcome.Notice != "" {
				if item := s.transcript.appendNotice(outcome.Notice, false); item != nil {
					s.broadcastLocked("item_add", map[string]any{"item": *item})
				}
			}
			s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))
			return false, "command"
		}

	case app.InputBashContext:
		s.startAsyncRunLocked("Running shell command...", false, func(ctx context.Context, emit func(agent.Event)) error {
			_, err := s.rt.ExecBash(ctx, parsed.Command, false, emit)
			return err
		})
		return false, "bash"

	case app.InputBashExcluded:
		s.startAsyncRunLocked("Running shell command...", false, func(ctx context.Context, emit func(agent.Event)) error {
			_, err := s.rt.ExecBash(ctx, parsed.Command, true, emit)
			return err
		})
		return false, "bash"

	default:
		s.startPromptLocked(parsed.Raw, uploads)
		return false, "started"
	}
}

func (s *Server) startPromptLocked(prompt string, uploads []app.ImageUpload) {
	content, imgLabels, warnings := app.BuildUserContentWithImages(s.rt.CWD(), prompt, uploads...)
	for _, w := range warnings {
		if item := s.transcript.appendNotice(w, true); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}
	}
	if item := s.transcript.appendUser(prompt, imgLabels); item != nil {
		s.broadcastLocked("item_add", map[string]any{"item": *item})
	}
	s.startAsyncRunLocked("Thinking...", true, func(ctx context.Context, emit func(agent.Event)) error {
		return s.rt.PromptContent(ctx, content, emit)
	})
}

func (s *Server) startAsyncRunLocked(label string, isPrompt bool, fn func(ctx context.Context, emit func(agent.Event)) error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	s.running = true
	s.runningPrompt = isPrompt
	s.runLabel = label
	s.runStartedAt = time.Now()
	s.runErrorShown = false
	s.cancelRun = cancel
	s.runDone = done
	s.broadcastLocked("run_state", s.buildRunStateLocked())

	go func() {
		defer close(done)
		err := fn(ctx, func(ev agent.Event) {
			s.mu.Lock()
			s.applyAgentEventLocked(ev)
			s.mu.Unlock()
		})
		s.mu.Lock()
		s.finishRunLocked(err)
		s.mu.Unlock()
	}()
}

func (s *Server) applyAgentEventLocked(ev agent.Event) {
	switch ev.Kind {
	case agent.EventThoughtDelta:
		prevLabel := s.runLabel
		s.runLabel = "Thinking..."
		li, created := s.transcript.ensureStreamingAssistant()
		if created {
			s.broadcastLocked("item_add", map[string]any{"item": li.materialize()})
		}
		li.appendThought(ev.Delta)
		s.broadcastLocked("assistant_delta", map[string]any{
			"id":    li.item.ID,
			"kind":  "thought",
			"delta": ev.Delta,
		})
		if prevLabel != s.runLabel {
			s.broadcastLocked("run_state", s.buildRunStateLocked())
		}

	case agent.EventTextDelta:
		prevLabel := s.runLabel
		s.runLabel = "Responding..."
		li, created := s.transcript.ensureStreamingAssistant()
		if created {
			s.broadcastLocked("item_add", map[string]any{"item": li.materialize()})
		}
		li.appendText(ev.Delta)
		s.broadcastLocked("assistant_delta", map[string]any{
			"id":    li.item.ID,
			"kind":  "text",
			"delta": ev.Delta,
		})
		if prevLabel != s.runLabel {
			s.broadcastLocked("run_state", s.buildRunStateLocked())
		}

	case agent.EventAssistantEnd:
		if id := s.transcript.finishStreamingAssistant(); id != "" {
			s.broadcastLocked("assistant_end", map[string]any{"id": id})
		}
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))

	case agent.EventToolStart:
		if ev.FunctionCall != nil {
			if item := s.transcript.startTool(s.rt, ev.CallKey, ev.FunctionCall, false); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
			s.runLabel = s.transcript.activeToolsSummary(ev.FunctionCall.Name)
			s.broadcastLocked("run_state", s.buildRunStateLocked())
		}

	case agent.EventToolUpdate:
		if id, ok := s.transcript.updateTool(ev.CallKey, ev.Output); ok {
			s.broadcastLocked("tool_update", map[string]any{"id": id, "output": ev.Output})
		}

	case agent.EventToolEnd:
		var output, diff string
		if ev.ToolResult != nil {
			output = ev.ToolResult.Output
			diff = ev.ToolResult.Diff
		}
		if item := s.transcript.finishTool(ev.CallKey, output, diff, ev.Err); item != nil {
			s.broadcastLocked("tool_end", map[string]any{"item": *item})
		}
		s.runLabel = s.transcript.activeToolsSummary("")
		s.broadcastLocked("run_state", s.buildRunStateLocked())

	case agent.EventBashStart:
		if item := s.transcript.startBash(ev.Command, ev.ExcludeFromContext); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}

	case agent.EventBashUpdate:
		if id, ok := s.transcript.updateBash(ev.Output); ok {
			s.broadcastLocked("bash_update", map[string]any{"id": id, "output": ev.Output})
		}

	case agent.EventBashEnd:
		if item := s.transcript.finishBash(ev.Bash, ev.Err); item != nil {
			s.broadcastLocked("bash_end", map[string]any{"item": *item})
		}
		if ev.Err != nil {
			s.runErrorShown = true
		}
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))

	case agent.EventCompactionStart:
		s.runLabel = fmt.Sprintf("Compacting context (%s)...", ev.Reason)
		s.broadcastLocked("run_state", s.buildRunStateLocked())

	case agent.EventCompactionEnd:
		if ev.Err != nil {
			s.runErrorShown = true
			if item := s.transcript.appendNotice("Compaction failed: "+ev.Err.Error(), true); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		} else if item := s.transcript.appendCompaction(ev.Compaction); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))

	case agent.EventSteeringInjected:
		if len(s.queuedSteering) > 0 {
			s.queuedSteering = s.queuedSteering[1:]
		}
		if item := s.transcript.appendUser(llm.ContentText(ev.Content), app.InlineImageLabelsFromContent(ev.Content)); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}
		s.broadcastLocked("run_state", s.buildRunStateLocked())

	case agent.EventUsage:
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))

	case agent.EventError:
		if ev.Err != nil {
			s.runErrorShown = true
			if item := s.transcript.appendNotice(ev.Err.Error(), true); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		}
	}
}

func (s *Server) finishRunLocked(err error) {
	s.running = false
	s.runningPrompt = false
	s.runLabel = ""
	s.cancelRun = nil
	s.runDone = nil
	errShown := s.runErrorShown
	s.runErrorShown = false

	if id := s.transcript.finishStreamingAssistant(); id != "" {
		s.broadcastLocked("assistant_end", map[string]any{"id": id})
	}
	s.rt.ClearSteering()

	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			if item := s.transcript.appendNotice("Cancelled.", false); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		case errors.Is(err, agent.ErrMaxTurnsReached):
			msg := fmt.Sprintf("%s. Send \"continue\" to keep going, or adjust with --max-turns.", err.Error())
			if item := s.transcript.appendNotice(msg, false); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		case !errShown:
			if item := s.transcript.appendNotice(err.Error(), true); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		}

		// Return any unconsumed steering/follow-ups to the composer so nothing is lost.
		var leftover []string
		for _, q := range s.queuedSteering {
			if strings.TrimSpace(q.Text) != "" {
				leftover = append(leftover, q.Text)
			}
		}
		for _, q := range s.queuedFollowUps {
			if strings.TrimSpace(q.Text) != "" {
				leftover = append(leftover, q.Text)
			}
		}
		s.queuedSteering = nil
		s.queuedFollowUps = nil
		if len(leftover) > 0 {
			s.broadcastLocked("restore_draft", map[string]any{"text": strings.Join(leftover, "\n")})
		}
	} else if len(s.queuedSteering) > 0 {
		// Steering submitted after the agent's last check before finish: promote to follow-ups.
		s.queuedFollowUps = append(s.queuedSteering, s.queuedFollowUps...)
		s.queuedSteering = nil
	}

	s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))
	s.broadcastLocked("run_state", s.buildRunStateLocked())

	if err == nil && len(s.queuedFollowUps) > 0 {
		next := s.queuedFollowUps[0]
		s.queuedFollowUps = s.queuedFollowUps[1:]
		s.startPromptLocked(next.Text, next.Uploads)
	}
}

func (s *Server) broadcastLocked(event string, payload any) {
	if len(s.subs) == 0 {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	msg := sseMessage{event: event, data: data}
	for sub := range s.subs {
		select {
		case sub.ch <- msg:
		default:
			// Slow subscriber: drop cleanly so agent execution is never blocked;
			// EventSource will reconnect and receive a fresh atomic snapshot.
			close(sub.ch)
			delete(s.subs, sub)
		}
	}
}

func (s *Server) buildRunStateLocked() RunStateDTO {
	rs := RunStateDTO{
		Running:       s.running,
		RunningPrompt: s.runningPrompt,
		RunLabel:      s.runLabel,
		QueuedCount:   len(s.queuedSteering) + len(s.queuedFollowUps),
	}
	if s.running && !s.runStartedAt.IsZero() {
		rs.StartedAtMs = s.runStartedAt.UnixMilli()
	}
	if len(s.queuedSteering) > 0 {
		rs.QueuedPreview = s.queuedSteering[0].Text
	} else if len(s.queuedFollowUps) > 0 {
		rs.QueuedPreview = s.queuedFollowUps[0].Text
	}
	return rs
}

func (s *Server) buildSnapshotLocked() SnapshotDTO {
	models := make([]ModelDTO, len(llm.DefaultGeminiModels))
	for i, m := range llm.DefaultGeminiModels {
		models[i] = ModelDTO{
			ID:            m.ID,
			Description:   m.Description,
			ContextWindow: m.ContextWindow,
		}
	}
	levels := make([]string, len(llm.ValidThinkingLevels))
	for i, l := range llm.ValidThinkingLevels {
		levels[i] = string(l)
	}
	return SnapshotDTO{
		Items:          s.transcript.snapshot(),
		Stats:          statsDTOFromRuntime(s.rt),
		RunState:       s.buildRunStateLocked(),
		Models:         models,
		ThinkingLevels: levels,
		Commands:       app.BuiltinCommands,
		Tools:          s.rt.ToolNames(),
	}
}

func statsDTOFromRuntime(rt *agent.Runtime) StatsDTO {
	st := rt.Stats()
	return StatsDTO{
		SessionID:     st.SessionID,
		SessionPath:   st.SessionPath,
		Ephemeral:     st.SessionPath == "",
		CWD:           filepath.ToSlash(st.CWD),
		Model:         st.Model,
		ThinkingLevel: string(st.ThinkingLevel),
		ContextTokens: st.ContextTokens,
		ContextWindow: st.ContextWindow,
		TotalUsage: UsageDTO{
			InputTokens:   st.TotalUsage.InputTokens,
			OutputTokens:  st.TotalUsage.OutputTokens,
			ThoughtTokens: st.TotalUsage.ThoughtTokens,
			CachedTokens:  st.TotalUsage.CachedTokens,
			TotalTokens:   st.TotalUsage.TotalTokens,
		},
		EntryCount: st.EntryCount,
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
