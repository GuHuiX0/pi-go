package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"pi-go/internal/app"
	"pi-go/internal/session"
)

const maxResidentSessions = 16

// sessionHub manages up to maxResidentSessions in-process worker Servers so users can
// switch or start new sessions while other sessions keep running in the background.
// Never hold hub.mu during disk/network I/O or while locking individual workers.
type sessionHub struct {
	root        *Server
	allowedHost string
	admission   sync.Mutex
	mu          sync.RWMutex
	workers     map[*Server]bool
	closed      bool
	signalMu    sync.Mutex
	changed     chan struct{}
}

func newSessionHub(allowedHost string) *sessionHub {
	return &sessionHub{
		allowedHost: allowedHost,
		workers:     make(map[*Server]bool),
		changed:     make(chan struct{}),
	}
}

func (h *sessionHub) signal() {
	h.signalMu.Lock()
	close(h.changed)
	h.changed = make(chan struct{})
	h.signalMu.Unlock()
}

func (h *sessionHub) watch() <-chan struct{} {
	h.signalMu.Lock()
	defer h.signalMu.Unlock()
	return h.changed
}

func (h *sessionHub) list() []*Server {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]*Server, 0, len(h.workers))
	for w := range h.workers {
		out = append(out, w)
	}
	return out
}

func (h *sessionHub) find(id string) *Server {
	if id == "" {
		return nil
	}
	for _, w := range h.list() {
		if w.rt.Store().ID() == id {
			return w
		}
	}
	return nil
}

func (h *sessionHub) remove(w *Server) {
	h.mu.Lock()
	delete(h.workers, w)
	h.mu.Unlock()
	w.stopWorker()
	h.signal()
}

type jobDTO struct {
	CWD         string `json:"cwd"`
	Empty       bool   `json:"empty"`
	Preview     string `json:"preview,omitempty"`
	ID          string `json:"id"`
	Status      string `json:"status"`
	Title       string `json:"title,omitempty"`
	StartedAtMs int64  `json:"startedAtMs,omitempty"`
	RunLabel    string `json:"runLabel,omitempty"`
	Ephemeral   bool   `json:"ephemeral,omitempty"`
}

func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	workers := s.hub.list()
	out := make([]jobDTO, 0, len(workers))
	for _, v := range workers {
		v.mu.Lock()
		st := v.rt.Store()
		status := v.outcome
		var started int64
		if v.running {
			status = "Running"
			if !v.runStartedAt.IsZero() {
				started = v.runStartedAt.UnixMilli()
			}
		}
		preview, empty := v.transcript.sidebarPreview()
		out = append(out, jobDTO{
			CWD:         filepath.ToSlash(v.rt.CWD()),
			Empty:       empty && !v.running && !st.HasHistory(),
			Preview:     preview,
			ID:          st.ID(),
			Status:      status,
			Title:       v.activeMeta.Title,
			StartedAtMs: started,
			RunLabel:    v.runLabel,
			Ephemeral:   st.FilePath() == "",
		})
		v.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, out)
}

type activationRequest struct {
	CWD     string `json:"cwd"`
	Action  string `json:"action"`
	Ref     string `json:"ref"`
	EntryID string `json:"entryId"`
	Mode    string `json:"mode"`
}

func (s *Server) handleActivate(w http.ResponseWriter, r *http.Request) {
	var req activationRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req) != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid activation payload")
		return
	}
	s.activate(w, r, req)
}

func (s *Server) activate(w http.ResponseWriter, _ *http.Request, a activationRequest) {
	h := s.hub
	h.admission.Lock()
	defer h.admission.Unlock()

	target, draft, err := s.selectWorker(a)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"sessionId":    target.rt.Store().ID(),
		"restoredText": draft,
	})
}

func (s *Server) selectWorker(a activationRequest) (*Server, string, error) {
	h := s.hub
	dir := s.effectiveSessionDir()
	cwd := s.rt.CWD()
	if a.CWD != "" {
		if a.Action != "new" {
			return nil, "", errors.New("a working directory can only be selected for a new session")
		}
		var err error
		cwd, err = resolveDirectory(cwd, a.CWD)
		if err != nil {
			return nil, "", err
		}
		// Only a CLI override is shared. Never reuse a previous worker's
		// resolved default (it contains that workspace's directory hash).
		dir = h.root.rt.SessionDir()
	}

	if a.Action == "open" {
		if existing := h.find(a.Ref); existing != nil {
			return existing, "", nil
		}
	}

	if len(h.list()) >= maxResidentSessions {
		var victim *Server
		for _, v := range h.list() {
			if v == s || v == h.root {
				continue
			}
			v.mu.Lock()
			idle := !v.running && !v.switching && v.inflight == 0 && len(v.broker.subs) == 0
			// A never-used worker has no history to lose. Reclaim it, too,
			// so repeated New clicks cannot exhaust all hidden slots.
			_, empty := v.transcript.sidebarPreview()
			if idle && (v.rt.Store().FilePath() != "" || (empty && !v.rt.Store().HasHistory())) {
				v.retired = true
				victim = v
			}
			v.mu.Unlock()
			if victim != nil {
				break
			}
		}
		if victim == nil {
			return nil, "", errors.New("all 16 session slots are in use; close an idle session first")
		}
		h.remove(victim)
	}

	var (
		store *session.Store
		draft string
		err   error
	)
	switch a.Action {
	case "open":
		path, rerr := app.ResolveResumeTarget(cwd, dir, a.Ref)
		if rerr != nil {
			return nil, "", rerr
		}
		store, err = session.Open(path)
	case "new":
		if s.rt.Store().FilePath() == "" {
			store = session.NewMemory(cwd)
		} else {
			store, err = session.New(cwd, dir)
		}
	case "fork":
		s.mu.Lock()
		busy := s.running || s.switching
		s.mu.Unlock()
		if busy {
			return nil, "", errors.New("cannot fork while a run or switch is active")
		}
		mode := session.CutAfter
		if a.EntryID != "" {
			mode, err = parseCutMode(a.Mode)
			if err != nil {
				return nil, "", err
			}
		}
		store, draft, err = s.rt.Store().ForkAt(a.EntryID, mode, dir)
	default:
		return nil, "", errors.New("unknown activation action")
	}
	if err != nil {
		return nil, "", err
	}

	if existing := h.find(store.ID()); existing != nil {
		return existing, draft, nil
	}

	child := newWorker(s.rt.Sibling(store, dir), s.token, h.allowedHost, s.onQuit, h)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		child.stopWorker()
		return nil, "", errors.New("server shutting down")
	}
	h.workers[child] = true
	h.mu.Unlock()
	h.signal()
	return child, draft, nil
}

func (s *Server) deleteWorker(w http.ResponseWriter, _ *http.Request, id string) {
	h := s.hub
	h.admission.Lock()
	defer h.admission.Unlock()

	target := h.find(id)
	if target != nil {
		target.mu.Lock()
		if target.running || target.switching {
			target.mu.Unlock()
			writeJSONError(w, http.StatusConflict, "session is busy")
			return
		}
		target.switching = true
		target.mu.Unlock()
		defer func() {
			target.mu.Lock()
			target.switching = false
			target.mu.Unlock()
		}()
	}

	needDiskDelete := target == nil
	if target != nil && target.rt.Store().FilePath() != "" {
		if _, err := os.Stat(target.rt.Store().FilePath()); err == nil {
			needDiskDelete = true
		}
	}
	if needDiskDelete {
		owner := s
		if target != nil {
			owner = target
		}
		if _, err := session.DeleteSession(owner.rt.CWD(), owner.effectiveSessionDir(), id); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
	}

	if target == h.root {
		if err := target.rt.NewSession(); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		target.mu.Lock()
		target.historyGen++
		target.transcript.reset()
		target.outcome = ""
		target.activeMetaID = target.rt.Store().ID()
		target.activeMeta = session.SessionMeta{}
		target.broker.closeAllLocked()
		target.mu.Unlock()
	} else if target != nil {
		h.remove(target)
	}

	h.root.mu.Lock()
	h.root.broadcastLocked("sessions_changed", map[string]any{"deletedId": id})
	h.root.mu.Unlock()
	h.signal()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"deletedId":      id,
		"defaultSession": h.root.rt.Store().ID(),
	})
}
