package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/app"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

const (
	// DefaultAddr binds exclusively to IPv4 loopback on an ephemeral port so multiple
	// `pi` instances in different directories never collide.
	DefaultAddr = "127.0.0.1:0"

	tokenCookiePrefix = "pi_token"
	maxInputBodyBytes = 36 << 20 // 36 MiB (handles raw multipart or base64 uploads up to 15 MiB)
	maxMemBlobs       = 24       // Bounded in-memory fallback for ephemeral/just-submitted images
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
	Title         string   `json:"title,omitempty"`
	Pinned        bool     `json:"pinned,omitempty"`
	ParentID      string   `json:"parentId,omitempty"`
	BranchFromID  string   `json:"branchFromId,omitempty"`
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
	ThinkingStyle string `json:"thinkingStyle,omitempty"`
	AllowDisable  bool   `json:"allowDisable"`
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
	Title        string `json:"title,omitempty"`
	Pinned       bool   `json:"pinned,omitempty"`
	ParentID     string `json:"parentId,omitempty"`
	BranchFromID string `json:"branchFromId,omitempty"`
	Model        string `json:"model,omitempty"`
	CreatedAt    string `json:"createdAt,omitempty"`
	UpdatedAt    string `json:"updatedAt"`
	MessageCount int    `json:"messageCount"`
	FileSize     int64  `json:"fileSize"`
	Preview      string `json:"preview"`
	Current      bool   `json:"current"`
}

// SessionSearchResultDTO pairs a matched session summary with full-text snippets.
type SessionSearchResultDTO struct {
	Session  SessionSummaryDTO       `json:"session"`
	Matches  []session.SearchSnippet `json:"matches"`
	HitCount int                     `json:"hitCount"`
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
	switching       bool
	running         bool
	runningPrompt   bool
	runLabel        string
	runStartedAt    time.Time
	runErrorShown   bool
	cancelRun       context.CancelFunc
	runDone         chan struct{}
	queuedSteering  []preparedInput
	queuedFollowUps []preparedInput

	broker       *sseBroker
	memBlobs     map[string][]byte
	memBlobOrder []string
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
		broker:       newSSEBroker(),
		shutdownCh:   make(chan struct{}),
	}
	s.transcript.loadFromStore(rt, rt.Store())
	s.fileCache.Warmup(rt.CWD())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /static/{file}", s.handleStatic)
	mux.HandleFunc("GET /api/ping", s.withAPIAuth(s.handlePing))
	mux.HandleFunc("GET /api/events", s.withAPIAuth(s.handleEvents))
	mux.HandleFunc("POST /api/input", s.withAPIAuth(s.handleInput))
	mux.HandleFunc("POST /api/cancel", s.withAPIAuth(s.handleCancel))
	mux.HandleFunc("GET /api/sessions", s.withAPIAuth(s.handleListSessions))
	mux.HandleFunc("GET /api/sessions/search", s.withAPIAuth(s.handleSearchSessions))
	mux.HandleFunc("POST /api/sessions/switch", s.withAPIAuth(s.handleSwitchSession))
	mux.HandleFunc("PATCH /api/sessions/{id}", s.withAPIAuth(s.handlePatchSession))
	mux.HandleFunc("DELETE /api/sessions/{id}", s.withAPIAuth(s.handleDeleteSession))
	mux.HandleFunc("POST /api/turns/rewind/preview", s.withAPIAuth(s.handleRewindPreview))
	mux.HandleFunc("POST /api/turns/rewind", s.withAPIAuth(s.handleRewind))
	mux.HandleFunc("POST /api/turns/branch", s.withAPIAuth(s.handleBranch))
	mux.HandleFunc("POST /api/config", s.withAPIAuth(s.handleConfig))
	mux.HandleFunc("GET /api/files", s.withAPIAuth(s.handleFiles))
	mux.HandleFunc("GET /api/blobs/{sha256}", s.withAPIAuth(s.handleBlob))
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
	s.broker.closeAllLocked()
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
		if r.Method == http.MethodPost || r.Method == http.MethodPatch {
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			allowMultipart := r.URL.Path == "/api/input" && strings.HasPrefix(ct, "multipart/form-data")
			if ct != "" && !strings.HasPrefix(ct, "application/json") && !allowMultipart {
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
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'")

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

	data, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "missing index.html", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if !s.validateHost(r) {
		http.Error(w, "invalid Host header", http.StatusForbidden)
		return
	}
	if !s.isAuthenticated(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	name := r.PathValue("file")
	asset, ok := loadStaticAssets()[name]
	if !ok {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", asset.etag)
	if etagMatches(r.Header.Get("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", asset.contentType)
	_, _ = w.Write(asset.data)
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

	// Register subscriber (flushing any pending coalesced deltas first) and capture a detached
	// snapshot atomically under s.mu, then marshal outside the lock so big histories don't stall live runs.
	s.mu.Lock()
	select {
	case <-s.shutdownCh:
		s.mu.Unlock()
		return
	default:
	}
	sub := s.broker.registerLocked()
	snap := s.buildSnapshotLocked()
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.broker.unregisterLocked(sub)
		s.mu.Unlock()
	}()

	snapBytes, err := json.Marshal(snap)
	if err != nil {
		return
	}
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

type inputRequest struct {
	Text   string `json:"text"`
	Images []struct {
		Name       string `json:"name"`
		MIMEType   string `json:"mimeType"`
		DataBase64 string `json:"dataBase64"`
	} `json:"images"`
}

func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxInputBodyBytes)

	var (
		text    string
		uploads []app.ImageUpload
		err     error
	)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		text, uploads, err = parseMultipartInput(r)
	} else {
		text, uploads, err = parseJSONInput(r)
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(text) == "" && len(uploads) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty input")
		return
	}

	// Resolve @image files on disk OUTSIDE s.mu so slow/large file reads never block SSE or /api/cancel.
	prep := prepareInput(s.rt.CWD(), text, uploads)

	s.mu.Lock()
	quit, status := s.submitPreparedLocked(prep)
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

func parseJSONInput(r *http.Request) (string, []app.ImageUpload, error) {
	var req inputRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return "", nil, fmt.Errorf("invalid JSON payload: %w", err)
	}
	uploads := make([]app.ImageUpload, 0, len(req.Images))
	for _, img := range req.Images {
		rawB64 := strings.TrimSpace(img.DataBase64)
		if idx := strings.Index(rawB64, ","); strings.HasPrefix(rawB64, "data:") && idx >= 0 {
			rawB64 = rawB64[idx+1:]
		}
		data, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			return "", nil, fmt.Errorf("invalid base64 image %q", img.Name)
		}
		uploads = append(uploads, app.ImageUpload{
			Name:     img.Name,
			MIMEType: img.MIMEType,
			Data:     data,
		})
	}
	return req.Text, uploads, nil
}

func parseMultipartInput(r *http.Request) (string, []app.ImageUpload, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return "", nil, fmt.Errorf("invalid multipart payload: %w", err)
	}
	var (
		text    string
		uploads []app.ImageUpload
	)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, fmt.Errorf("read multipart payload: %w", err)
		}
		switch part.FormName() {
		case "text":
			b, rerr := io.ReadAll(io.LimitReader(part, 4<<20))
			_ = part.Close()
			if rerr != nil {
				return "", nil, fmt.Errorf("read text field: %w", rerr)
			}
			text = string(b)
		case "images":
			data, rerr := io.ReadAll(io.LimitReader(part, app.MaxInlineImageBytes+1))
			_ = part.Close()
			if rerr != nil {
				return "", nil, fmt.Errorf("read image %q: %w", part.FileName(), rerr)
			}
			mimeType := strings.TrimSpace(part.Header.Get("Content-Type"))
			if mimeType == "" || mimeType == "application/octet-stream" {
				mimeType = http.DetectContentType(data)
			}
			uploads = append(uploads, app.ImageUpload{
				Name:     part.FileName(),
				MIMEType: mimeType,
				Data:     data,
			})
		default:
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
		}
	}
	return text, uploads, nil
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

func summaryToDTO(item session.SessionSummary, currentID string) SessionSummaryDTO {
	createdAt := ""
	if !item.CreatedAt.IsZero() {
		createdAt = item.CreatedAt.Local().Format("2006-01-02 15:04")
	}
	return SessionSummaryDTO{
		ID:           item.ID,
		Path:         item.Path,
		Title:        item.Title,
		Pinned:       item.Pinned,
		ParentID:     item.ParentID,
		BranchFromID: item.BranchFromID,
		Model:        item.Model,
		CreatedAt:    createdAt,
		UpdatedAt:    item.UpdatedAt.Local().Format("2006-01-02 15:04"),
		MessageCount: item.MessageCount,
		FileSize:     item.FileSize,
		Preview:      item.Preview,
		Current:      item.ID == currentID,
	}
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
		out = append(out, summaryToDTO(item, curID))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (s *Server) handleSearchSessions(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, map[string]any{"results": []SessionSearchResultDTO{}})
		return
	}
	limit := 30
	if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	hits, err := session.SearchSessions(r.Context(), s.rt.CWD(), s.rt.SessionDir(), q, limit)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	curID := s.rt.Store().ID()
	out := make([]SessionSearchResultDTO, 0, len(hits))
	for _, h := range hits {
		out = append(out, SessionSearchResultDTO{
			Session:  summaryToDTO(h.Summary, curID),
			Matches:  h.Matches,
			HitCount: h.HitCount,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

type patchSessionRequest struct {
	Title  *string `json:"title"`
	Pinned *bool   `json:"pinned"`
}

func (s *Server) handlePatchSession(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing session id")
		return
	}
	var req patchSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if req.Title == nil && req.Pinned == nil {
		writeJSONError(w, http.StatusBadRequest, "nothing to update")
		return
	}
	if s.rt.Store().FilePath() == "" && id == s.rt.Store().ID() {
		writeJSONError(w, http.StatusBadRequest, "cannot rename or pin an ephemeral (--no-session) session")
		return
	}

	meta, err := session.UpdateSessionMeta(s.rt.CWD(), s.rt.SessionDir(), id, req.Title, req.Pinned)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.mu.Lock()
	if id == s.rt.Store().ID() {
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))
	}
	s.broadcastLocked("sessions_changed", map[string]any{"id": id})
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "meta": meta})
}

type sessionOpFollowup struct {
	event   string
	payload any
}

// runExclusiveSessionOp serializes session-mutating operations against active runs and other
// switches, keeping s.switching held until the post-mutation snapshot is marshaled and queued
// to SSE subscribers so concurrent /api/input turns cannot race ahead of the snapshot frame.
func (s *Server) runExclusiveSessionOp(
	busyMsg string,
	op func() (errStatus int, followups []sessionOpFollowup, err error),
) (int, error) {
	s.mu.Lock()
	if s.running || s.switching {
		s.mu.Unlock()
		return http.StatusConflict, errors.New(busyMsg)
	}
	s.switching = true
	s.mu.Unlock()

	released := false
	defer func() {
		if !released {
			s.mu.Lock()
			s.switching = false
			s.mu.Unlock()
		}
	}()

	errStatus, followups, err := op()
	if err != nil {
		if errStatus == 0 {
			errStatus = http.StatusInternalServerError
		}
		return errStatus, err
	}

	s.mu.Lock()
	s.transcript.loadFromStore(s.rt, s.rt.Store())
	snap := s.buildSnapshotLocked()
	s.mu.Unlock()

	snapBytes, marshalErr := json.Marshal(snap)

	s.mu.Lock()
	if marshalErr == nil {
		s.broker.flushDeltaLocked()
		s.broker.broadcastRawLocked("snapshot", snapBytes)
		for _, f := range followups {
			s.broker.broadcastLocked(f.event, f.payload)
		}
	}
	s.switching = false
	released = true
	s.mu.Unlock()
	return http.StatusOK, nil
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing session id")
		return
	}

	s.mu.Lock()
	deletingCurrent := id == s.rt.Store().ID()
	cwd := s.rt.CWD()
	sessDir := s.rt.SessionDir()
	s.mu.Unlock()

	if deletingCurrent {
		var deletedID string
		var switched bool
		code, err := s.runExclusiveSessionOp("cannot delete the active session while a run is in progress", func() (int, []sessionOpFollowup, error) {
			var delErr error
			deletedID, delErr = session.DeleteSession(cwd, sessDir, id)
			if delErr != nil {
				return http.StatusNotFound, nil, delErr
			}
			if s.rt.Store().ID() == deletedID {
				if newErr := s.rt.NewSession(); newErr != nil {
					return http.StatusInternalServerError, nil, newErr
				}
				switched = true
			}
			return http.StatusOK, []sessionOpFollowup{
				{event: "sessions_changed", payload: map[string]any{"deletedId": deletedID}},
				{event: "toast", payload: map[string]any{"message": fmt.Sprintf("Deleted session %s.", deletedID)}},
			}, nil
		})
		if err != nil {
			writeJSONError(w, code, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deletedId": deletedID, "switched": switched})
		return
	}

	deletedID, delErr := session.DeleteSession(cwd, sessDir, id)
	if delErr != nil {
		writeJSONError(w, http.StatusNotFound, delErr.Error())
		return
	}

	s.mu.Lock()
	s.broadcastLocked("sessions_changed", map[string]any{"deletedId": deletedID})
	s.broadcastLocked("toast", map[string]any{"message": fmt.Sprintf("Deleted session %s.", deletedID)})
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deletedId": deletedID})
}

type turnCutRequest struct {
	EntryID string `json:"entryId"`
	Mode    string `json:"mode"` // "before" or "after"
}

func parseCutMode(raw string) (session.CutMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(session.CutBefore):
		return session.CutBefore, nil
	case string(session.CutAfter):
		return session.CutAfter, nil
	default:
		return "", fmt.Errorf("invalid mode %q (expected before or after)", raw)
	}
}

func (s *Server) handleRewindPreview(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req turnCutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	mode, err := parseCutMode(req.Mode)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.rt.InspectRewind(req.EntryID, mode)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"removedEntries": res.RemovedEntries,
		"hadSideEffects": res.HadSideEffects,
		"restoredText":   res.RestoredText,
	})
}

func (s *Server) handleRewind(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req turnCutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	mode, err := parseCutMode(req.Mode)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var res session.RewindResult
	code, opErr := s.runExclusiveSessionOp("cannot rewind while a run or switch is active", func() (int, []sessionOpFollowup, error) {
		var rewindErr error
		res, rewindErr = s.rt.RewindTo(req.EntryID, mode)
		if rewindErr != nil {
			return http.StatusBadRequest, nil, rewindErr
		}
		followups := []sessionOpFollowup{
			{event: "sessions_changed", payload: map[string]any{"id": s.rt.Store().ID()}},
		}
		if res.RemovedEntries > 0 {
			msg := fmt.Sprintf("Rewound %d entries.", res.RemovedEntries)
			if res.HadSideEffects {
				msg = fmt.Sprintf("Rewound %d entries (file edits/shell actions on disk are not reverted).", res.RemovedEntries)
			}
			followups = append(followups, sessionOpFollowup{event: "toast", payload: map[string]any{"message": msg}})
		}
		return http.StatusOK, followups, nil
	})
	if opErr != nil {
		writeJSONError(w, code, opErr.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"removedEntries": res.RemovedEntries,
		"hadSideEffects": res.HadSideEffects,
		"restoredText":   res.RestoredText,
	})
}

func (s *Server) handleBranch(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req turnCutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	mode, err := parseCutMode(req.Mode)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var oldID, newID, restoredText string
	code, opErr := s.runExclusiveSessionOp("cannot branch while a run or switch is active", func() (int, []sessionOpFollowup, error) {
		var forkErr error
		oldID, newID, restoredText, forkErr = s.rt.ForkAt(req.EntryID, mode)
		if forkErr != nil {
			return http.StatusBadRequest, nil, forkErr
		}
		return http.StatusOK, []sessionOpFollowup{
			{event: "sessions_changed", payload: map[string]any{"id": newID}},
			{event: "toast", payload: map[string]any{"message": fmt.Sprintf("Branched session %s -> %s", oldID, newID)}},
		}, nil
	})
	if opErr != nil {
		writeJSONError(w, code, opErr.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"oldSessionId": oldID,
		"newSessionId": newID,
		"restoredText": restoredText,
	})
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

	cwd := s.rt.CWD()
	sessDir := s.rt.SessionDir()
	code, opErr := s.runExclusiveSessionOp("cannot switch sessions while a run or switch is active", func() (int, []sessionOpFollowup, error) {
		// Perform directory lookup & JSONL replay outside s.mu so SSE and /api/ping stay responsive.
		path, resolveErr := app.ResolveResumeTarget(cwd, sessDir, ref)
		if resolveErr != nil {
			return http.StatusNotFound, nil, resolveErr
		}
		if switchErr := s.rt.SwitchSession(path); switchErr != nil {
			return http.StatusInternalServerError, nil, switchErr
		}
		toastMsg := fmt.Sprintf("Resumed session %s (%s · %s)", s.rt.Store().ID(), s.rt.Model(), s.rt.ThinkingLevel())
		return http.StatusOK, []sessionOpFollowup{
			{event: "toast", payload: map[string]any{"message": toastMsg}},
		}, nil
	})
	if opErr != nil {
		writeJSONError(w, code, opErr.Error())
		return
	}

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
	if s.running || s.switching {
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

func (s *Server) cacheContentBlobsLocked(c *genai.Content) {
	if c == nil {
		return
	}
	for _, p := range c.Parts {
		if p == nil || p.InlineData == nil || len(p.InlineData.Data) == 0 {
			continue
		}
		if _, ok := app.NormalizeImageMIME(p.InlineData.MIMEType); !ok {
			continue
		}
		sum := sha256.Sum256(p.InlineData.Data)
		hash := hex.EncodeToString(sum[:])
		if s.memBlobs == nil {
			s.memBlobs = make(map[string][]byte)
		}
		if _, exists := s.memBlobs[hash]; exists {
			continue
		}
		if len(s.memBlobOrder) >= maxMemBlobs {
			evict := s.memBlobOrder[0]
			s.memBlobOrder = s.memBlobOrder[1:]
			delete(s.memBlobs, evict)
		}
		s.memBlobs[hash] = p.InlineData.Data
		s.memBlobOrder = append(s.memBlobOrder, hash)
	}
}

func (s *Server) lookupMemBlob(hash string) []byte {
	s.mu.Lock()
	if data, ok := s.memBlobs[hash]; ok {
		s.mu.Unlock()
		return data
	}
	store := s.rt.Store()
	s.mu.Unlock()

	if store == nil {
		return nil
	}
	var found []byte
	store.ForEachEntry(func(e session.Entry) bool {
		if e.Content == nil {
			return true
		}
		for _, p := range e.Content.Parts {
			if p == nil || p.InlineData == nil || len(p.InlineData.Data) == 0 {
				continue
			}
			sum := sha256.Sum256(p.InlineData.Data)
			if hex.EncodeToString(sum[:]) == hash {
				found = p.InlineData.Data
				return false
			}
		}
		return true
	})
	return found
}

func detectSafeImageMIME(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	detected := http.DetectContentType(data)
	return app.NormalizeImageMIME(detected)
}

func (s *Server) handleBlob(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PathValue("sha256"))
	if !session.IsValidSHA256Hex(hash) {
		http.Error(w, "invalid blob hash", http.StatusBadRequest)
		return
	}

	var data []byte
	if s.rt.Store().FilePath() != "" {
		if diskData, err := session.ReadBlob(s.rt.CWD(), s.rt.SessionDir(), hash); err == nil {
			data = diskData
		}
	}
	if len(data) == 0 {
		data = s.lookupMemBlob(hash)
	}
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}

	mimeType, ok := detectSafeImageMIME(data)
	if !ok {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}

	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
