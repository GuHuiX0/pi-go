package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"pi-go/internal/app"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

const maxTextBytes = 4 << 20

var preparing = make(chan struct{}, 4)

type inputRequest struct {
	Text   string `json:"text"`
	Images []struct {
		Name       string `json:"name"`
		MIMEType   string `json:"mimeType"`
		DataBase64 string `json:"dataBase64"`
	} `json:"images"`
}

func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	select {
	case preparing <- struct{}{}:
		defer func() { <-preparing }()
	default:
		writeJSONError(w, http.StatusTooManyRequests, "busy preparing prompts, please retry")
		return
	}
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
	if len(text) > maxTextBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "prompt exceeds 4 MiB")
		return
	}
	if strings.TrimSpace(text) == "" && len(uploads) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty input")
		return
	}

	// Resolve @image files, SHA-256 digests, and blob metadata OUTSIDE s.mu so slow/large file
	// reads and hashing never block SSE or /api/cancel.
	prep := prepareInput(s.rt.CWD(), text, uploads)
	if prep.parsed.Kind == app.InputPrompt && prep.content == nil {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "attachment budget exceeded (32 MiB total)")
		return
	}
	if r.URL.Query().Get("sid") != "" && prep.parsed.Kind == app.InputSlash {
		switch prep.parsed.Command {
		case "clear", "new":
			s.activate(w, r, activationRequest{Action: "new"})
			return
		case "resume":
			if prep.parsed.Args != "" {
				s.activate(w, r, activationRequest{Action: "open", Ref: prep.parsed.Args})
				return
			}
		case "fork":
			s.activate(w, r, activationRequest{Action: "fork"})
			return
		}
	}
	quit, status := s.submitPrepared(prep)
	if status == "full" {
		writeJSONError(w, http.StatusTooManyRequests, "queue full, keep this draft and retry later")
		return
	}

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
			b, rerr := io.ReadAll(io.LimitReader(part, maxTextBytes+1))
			_ = part.Close()
			if rerr != nil {
				return "", nil, fmt.Errorf("read text field: %w", rerr)
			}
			if len(b) > maxTextBytes {
				return "", nil, errors.New("prompt exceeds 4 MiB")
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
		CWD:          filepath.ToSlash(item.CWD),
		Empty:        item.Empty,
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
	list, err := session.ListSessions(s.rt.CWD(), s.effectiveSessionDir())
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
	hits, err := session.SearchSessions(r.Context(), s.rt.CWD(), s.effectiveSessionDir(), q, limit)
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
	if (s.rt.Store().FilePath() == "" && id == s.rt.Store().ID()) ||
		func() bool { t := s.hub.find(id); return t != nil && t.rt.Store().FilePath() == "" }() {
		writeJSONError(w, http.StatusBadRequest, "cannot rename or pin an ephemeral (--no-session) session")
		return
	}

	owner := s
	if target := s.hub.find(id); target != nil {
		owner = target
	}
	meta, err := session.UpdateSessionMeta(owner.rt.CWD(), owner.effectiveSessionDir(), id, req.Title, req.Pinned)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if target := s.hub.find(id); target != nil {
		target.mu.Lock()
		if id == target.rt.Store().ID() {
			target.activeMetaID = id
			target.activeMeta = meta
			target.broadcastLocked("stats", target.statsDTOLocked())
		}
		target.mu.Unlock()
	}
	s.mu.Lock()
	s.broadcastLocked("sessions_changed", map[string]any{"id": id})
	s.mu.Unlock()
	s.hub.signal()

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
	baseSeq := s.transcript.seq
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

	s.commitReloadedTranscript(&released, baseSeq, followups)
	return http.StatusOK, nil
}

// commitReloadedTranscript rebuilds the transcript view, refreshes active session metadata,
// and marshals the snapshot OUTSIDE s.mu before atomically broadcasting and clearing s.switching.
func (s *Server) commitReloadedTranscript(released *bool, baseSeq uint64, followups []sessionOpFollowup) {
	var next webTranscript
	next.seq = baseSeq
	next.loadFromStore(s.rt, s.rt.Store())
	metaID, meta := s.loadActiveMeta()

	s.mu.Lock()
	s.historyGen++
	s.transcript = next
	s.outcome = ""
	s.hub.signal()
	s.activeMetaID = metaID
	s.activeMeta = meta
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
	*released = true
	s.mu.Unlock()
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing session id")
		return
	}
	if r.URL.Query().Get("sid") != "" {
		s.deleteWorker(w, r, id)
		return
	}

	s.mu.Lock()
	deletingCurrent := id == s.rt.Store().ID()
	cwd := s.rt.CWD()
	sessDir := s.effectiveSessionDir()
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

func (s *Server) handleTree(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.rt.Store().History())
}

func (s *Server) handleSelectLeaf(w http.ResponseWriter, r *http.Request) {
	// Empty strings identify the root. Omitted IDs must never move the cursor.
	var req struct {
		EntryID *string `json:"entryId"`
		FromID  *string `json:"fromId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || req.EntryID == nil || req.FromID == nil {
		writeJSONError(w, http.StatusBadRequest, "entryId and fromId are required")
		return
	}
	code, err := s.runExclusiveSessionOp("cannot switch paths while a run or switch is active", func() (int, []sessionOpFollowup, error) {
		if err := s.rt.SelectLeaf(*req.EntryID, *req.FromID); err != nil {
			return http.StatusConflict, nil, err
		}
		return http.StatusOK, []sessionOpFollowup{
			{event: "sessions_changed", payload: map[string]any{"id": s.rt.Store().ID()}},
		}, nil
	})
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type turnCutRequest struct {
	FromID  *string `json:"fromId"`
	EntryID string  `json:"entryId"`
	Mode    string  `json:"mode"` // "before" or "after"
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
		"fromId":         res.FromID,
		"leafId":         res.LeafID,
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
		// Other runs and session changes are excluded until the snapshot is queued.
		if req.FromID != nil && *req.FromID != s.rt.Store().LeafID() {
			return http.StatusConflict, nil, errors.New("conversation changed, preview the rewind again")
		}
		var rewindErr error
		res, rewindErr = s.rt.RewindTo(req.EntryID, mode)
		if rewindErr != nil {
			return http.StatusBadRequest, nil, rewindErr
		}
		followups := []sessionOpFollowup{
			{event: "sessions_changed", payload: map[string]any{"id": s.rt.Store().ID()}},
		}
		if res.RemovedEntries > 0 {
			msg := "Rewound. The previous path is available in History."
			if res.HadSideEffects {
				msg = "Rewound. File changes remain on disk. Resume the previous path in History."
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
		"fromId":         res.FromID,
		"leafId":         res.LeafID,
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
	if r.URL.Query().Get("sid") != "" {
		s.activate(w, r, activationRequest{Action: "fork", EntryID: req.EntryID, Mode: req.Mode})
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
	if r.URL.Query().Get("sid") != "" {
		s.activate(w, r, activationRequest{Action: "open", Ref: ref})
		return
	}

	cwd := s.rt.CWD()
	sessDir := s.effectiveSessionDir()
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

	modelID := strings.TrimSpace(req.Model)
	var (
		wantThinking bool
		thinkingLvl  llm.ThinkingLevel
	)
	if t := strings.TrimSpace(req.Thinking); t != "" {
		lvl, ok := llm.ParseThinkingLevel(t)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid thinking level %q", t))
			return
		}
		wantThinking = true
		thinkingLvl = lvl
	}

	s.mu.Lock()
	if s.running || s.switching {
		s.mu.Unlock()
		writeJSONError(w, http.StatusConflict, "cannot change model or thinking level while a run is active")
		return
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

	if wantThinking || modelID != "" {
		if err := s.rt.Configure(modelID, thinkingLvl); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	s.mu.Lock()
	st := s.statsDTOLocked()
	s.broadcastLocked("stats", st)
	s.switching = false
	released = true
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stats": st})
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	files := s.fileCache.Match(s.rt.CWD(), q, 24)
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}
