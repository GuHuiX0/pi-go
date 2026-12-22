package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	"pi-go/internal/session"
)

const (
	// DefaultAddr binds exclusively to IPv4 loopback on an ephemeral port so multiple
	// `pi` instances in different directories never collide.
	DefaultAddr = "127.0.0.1:0"

	tokenCookiePrefix = "pi_token"
	maxInputBodyBytes = 36 << 20 // 36 MiB (handles raw multipart or base64 uploads up to 15 MiB)
	maxMemBlobBytes   = 32 << 20
	maxMemBlobs       = 24 // Bounded in-memory fallback for ephemeral/just-submitted images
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
	CWD              string   `json:"cwd"`
	Model            string   `json:"model"`
	ModelDescription string   `json:"modelDescription,omitempty"`
	ThinkingStyle    string   `json:"thinkingStyle,omitempty"`
	AllowDisable     bool     `json:"allowDisable"`
	ThinkingLevel    string   `json:"thinkingLevel"`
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
	Outcome       string `json:"outcome,omitempty"`
	Running       bool   `json:"running"`
	RunningPrompt bool   `json:"runningPrompt"`
	RunLabel      string `json:"runLabel"`
	StartedAtMs   int64  `json:"startedAtMs"`
	QueuedCount   int    `json:"queuedCount"`
	QueuedPreview string `json:"queuedPreview,omitempty"`
}

// SnapshotDTO is sent as the initial SSE frame so every tab and reload is atomically in sync.
type SnapshotDTO struct {
	Total          int                    `json:"total"`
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
	CWD          string `json:"cwd,omitempty"`
	Empty        bool   `json:"empty,omitempty"`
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

type memBlob struct {
	hash string
	data []byte
}

// Server serves the embedded WebUI, REST actions, and live SSE event stream over a shared agent.Runtime.
type Server struct {
	rt                 *agent.Runtime
	token              string
	allowedHosts       map[string]struct{}
	cookieName         string
	resolvedSessionDir string
	onQuit             func()

	fileCache *app.FileIndexCache
	mux       *http.ServeMux

	hub             *sessionHub
	mu              sync.Mutex
	historyGen      uint64
	transcript      webTranscript
	activeMetaID    string
	activeMeta      session.SessionMeta
	switching       bool
	retired         bool
	inflight        int
	outcome         string
	running         bool
	runningPrompt   bool
	runLabel        string
	runStartedAt    time.Time
	runErrorShown   bool
	cancelRun       context.CancelFunc
	runDone         chan struct{}
	submitting      preparedInput
	pending         int64
	queuedSteering  []preparedInput
	queuedFollowUps []preparedInput

	broker       *sseBroker
	memBlobs     map[string][]byte
	memBlobOrder []string
	memBlobBytes int
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
}

// NewServer constructs a configured HTTP handler for the WebUI backed by rt.
// allowedHost enforces Host/Origin validation against DNS rebinding and CSRF; when empty
// (e.g. in unit tests), Host/Origin checks still block cross-site requests and require auth.
func NewServer(rt *agent.Runtime, token, allowedHost string, onQuit func()) *Server {
	hub := newSessionHub(allowedHost)
	root := newWorker(rt, token, allowedHost, onQuit, hub)
	hub.root = root
	hub.workers[root] = true
	return root
}

func newWorker(rt *agent.Runtime, token, allowedHost string, onQuit func(), hub *sessionHub) *Server {
	allowedHosts, cookieName := buildHostPolicy(allowedHost)
	resolvedSessDir, _ := session.ResolveSessionDir(rt.CWD(), rt.SessionDir())
	s := &Server{
		hub:                hub,
		rt:                 rt,
		token:              token,
		allowedHosts:       allowedHosts,
		cookieName:         cookieName,
		resolvedSessionDir: resolvedSessDir,
		onQuit:             onQuit,
		broker:             newSSEBroker(),
		shutdownCh:         make(chan struct{}),
	}
	s.transcript.loadFromStore(rt, rt.Store())
	s.activeMetaID, s.activeMeta = s.loadActiveMeta()
	if note := rt.Store().RecoveryNotice(); note != "" {
		s.transcript.appendNotice(note, true)
	}
	for _, w := range hub.list() {
		if w.rt.CWD() == rt.CWD() {
			s.fileCache = w.fileCache
			break
		}
	}
	if s.fileCache == nil {
		s.fileCache = new(app.FileIndexCache)
	}
	s.fileCache.Warmup(rt.CWD())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /static/{file}", s.handleStatic)
	mux.HandleFunc("GET /api/ping", s.withAPIAuth(s.handlePing))
	mux.HandleFunc("GET /api/events", s.withAPIAuth(s.handleEvents))
	mux.HandleFunc("GET /api/history", s.withAPIAuth(s.handleHistory))
	mux.HandleFunc("GET /api/jobs", s.withAPIAuth(s.handleJobs))
	mux.HandleFunc("POST /api/activate", s.withAPIAuth(s.handleActivate))
	mux.HandleFunc("POST /api/input", s.withAPIAuth(s.handleInput))
	mux.HandleFunc("POST /api/cancel", s.withAPIAuth(s.handleCancel))
	mux.HandleFunc("GET /api/sessions", s.withAPIAuth(s.handleListSessions))
	mux.HandleFunc("GET /api/sessions/search", s.withAPIAuth(s.handleSearchSessions))
	mux.HandleFunc("POST /api/sessions/switch", s.withAPIAuth(s.handleSwitchSession))
	mux.HandleFunc("PATCH /api/sessions/{id}", s.withAPIAuth(s.handlePatchSession))
	mux.HandleFunc("DELETE /api/sessions/{id}", s.withAPIAuth(s.handleDeleteSession))
	mux.HandleFunc("GET /api/turns/tree", s.withAPIAuth(s.handleTree))
	mux.HandleFunc("POST /api/turns/select", s.withAPIAuth(s.handleSelectLeaf))
	mux.HandleFunc("POST /api/turns/rewind/preview", s.withAPIAuth(s.handleRewindPreview))
	mux.HandleFunc("POST /api/turns/rewind", s.withAPIAuth(s.handleRewind))
	mux.HandleFunc("POST /api/turns/branch", s.withAPIAuth(s.handleBranch))
	mux.HandleFunc("POST /api/config", s.withAPIAuth(s.handleConfig))
	mux.HandleFunc("GET /api/directories", s.withAPIAuth(s.handleDirectories))
	mux.HandleFunc("GET /api/files", s.withAPIAuth(s.handleFiles))
	mux.HandleFunc("GET /api/blobs/{sha256}", s.withAPIAuth(s.handleBlob))
	s.mux = mux
	return s
}

// CookieName returns the port-scoped auth cookie name used by this server instance.
func (s *Server) CookieName() string {
	return s.cookieName
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			fmt.Fprintf(os.Stderr, "pi web panic on %s %s: %v\n%s\n", r.Method, r.URL.Path, rec, debug.Stack())
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
		}
	}()
	if id := r.URL.Query().Get("sid"); id != "" && strings.HasPrefix(r.URL.Path, "/api/") {
		if !s.validateHost(r) || !s.validateSameOrigin(r) {
			writeJSONError(w, http.StatusForbidden, "invalid request")
			return
		}
		if !s.isAuthenticated(r) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized: open the tokenized URL printed by pi")
			return
		}
		worker := s.hub.find(id)
		if worker == nil {
			writeJSONError(w, http.StatusNotFound, "session no longer loaded")
			return
		}
		worker.mu.Lock()
		if worker.retired || worker.stoppedLocked() || worker.rt.Store().ID() != id {
			worker.mu.Unlock()
			writeJSONError(w, http.StatusConflict, "session changed")
			return
		}
		worker.inflight++
		worker.mu.Unlock()
		defer func() {
			worker.mu.Lock()
			worker.inflight--
			worker.mu.Unlock()
		}()
		s = worker
	}
	s.mux.ServeHTTP(w, r)
}

// Stop cancels all active worker runs, waits briefly for cleanup, and closes all SSE streams.
func (s *Server) Stop() {
	s.hub.mu.Lock()
	s.hub.closed = true
	s.hub.mu.Unlock()

	var wg sync.WaitGroup
	for _, worker := range s.hub.list() {
		wg.Add(1)
		go func(w *Server) {
			defer wg.Done()
			w.stopWorker()
		}(worker)
	}
	wg.Wait()
}

func (s *Server) stopWorker() {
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
	fmt.Printf("pi listening on http://%s\n", boundHost)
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

// --- Core HTTP Handlers ---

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
	changes := s.hub.watch()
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
		case <-changes:
			changes = s.hub.watch()
			if !writeSSEFrame(w, flusher, "jobs", []byte("{}")) {
				return
			}
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case <-sub.dropped:
			return
		case msg, ok := <-sub.ch:
			if !ok {
				return
			}
			sub.bytes.Add(-int64(len(msg.data)))
			if !writeSSEFrame(w, flusher, msg.event, msg.data) {
				return
			}
		case <-ticker.C:
			setFrameDeadline(w)
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// --- Blob Cache & Endpoint ---

func extractBlobsWithRefs(c *genai.Content, refs []app.ImageAttachmentRef) []memBlob {
	if c == nil {
		return nil
	}
	var out []memBlob
	imgIdx := 0
	for _, p := range c.Parts {
		if p == nil || p.InlineData == nil || len(p.InlineData.Data) == 0 {
			continue
		}
		if _, ok := app.NormalizeImageMIME(p.InlineData.MIMEType); !ok {
			imgIdx++
			continue
		}
		var hash string
		if imgIdx < len(refs) && session.IsValidSHA256Hex(refs[imgIdx].SHA256) {
			hash = refs[imgIdx].SHA256
		} else {
			sum := sha256.Sum256(p.InlineData.Data)
			hash = hex.EncodeToString(sum[:])
		}
		out = append(out, memBlob{hash: hash, data: p.InlineData.Data})
		imgIdx++
	}
	return out
}

func (s *Server) putMemBlobsLocked(blobs []memBlob) {
	if len(blobs) == 0 {
		return
	}
	if s.memBlobs == nil {
		s.memBlobs = make(map[string][]byte)
	}
	for _, b := range blobs {
		if b.hash == "" || len(b.data) == 0 {
			continue
		}
		if _, exists := s.memBlobs[b.hash]; exists {
			continue
		}
		if len(b.data) > maxMemBlobBytes {
			continue
		}
		for len(s.memBlobOrder) >= maxMemBlobs || s.memBlobBytes+len(b.data) > maxMemBlobBytes {
			evict := s.memBlobOrder[0]
			s.memBlobOrder = s.memBlobOrder[1:]
			s.memBlobBytes -= len(s.memBlobs[evict])
			delete(s.memBlobs, evict)
		}
		s.memBlobBytes += len(b.data)
		s.memBlobs[b.hash] = b.data
		s.memBlobOrder = append(s.memBlobOrder, b.hash)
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
	if path := s.rt.Store().FilePath(); path != "" {
		if diskData, err := session.ReadBlob(s.rt.CWD(), filepath.Dir(path), hash); err == nil {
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
