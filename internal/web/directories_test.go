package web

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"pi-go/internal/agent"
	"pi-go/internal/session"
)

func TestDirectoryPicker(t *testing.T) {
	base := t.TempDir()
	name := "项目 with spaces"
	sub := filepath.Join(base, name)
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	s := NewServer(agent.NewRuntime(agent.Config{
		CWD: base, Store: session.NewMemory(base), NoSession: true,
	}), "test", "", nil)
	defer s.Stop()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/directories?path=.", nil)
	req.Header.Set("Authorization", "Bearer test")
	s.ServeHTTP(rec, req)
	var result struct {
		Path        string
		Directories []string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 ||
		result.Path != filepath.ToSlash(base) || len(result.Directories) != 1 || result.Directories[0] != name {
		t.Fatalf("directory listing: %d %s", rec.Code, rec.Body)
	}

	for _, request := range []activationRequest{
		{Action: "new", CWD: "file"}, {Action: "new", CWD: "missing"}, {Action: "fork", CWD: sub},
	} {
		if _, _, err := s.selectWorker(request); err == nil || len(s.hub.list()) != 1 {
			t.Fatalf("invalid activation accepted: %+v", request)
		}
	}
	if _, err := resolveDirectory(base, "missing"); err == nil || err.Error() != filepath.Join(base, "missing")+" does not exist" {
		t.Fatalf("a missing folder should be named in plain words: %v", err)
	}
	child, _, err := s.selectWorker(activationRequest{Action: "new", CWD: name})
	if err != nil {
		t.Fatal(err)
	}
	if child.rt.CWD() != sub || child.rt.Store().FilePath() != "" || s.rt.CWD() != base || child.fileCache == s.fileCache {
		t.Fatal("expected a separate ephemeral workspace without changing the original")
	}
}

func TestDirectorySessionStorage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	base := t.TempDir()
	for _, override := range []string{"", t.TempDir()} {
		store, err := session.New(base, override)
		if err != nil {
			t.Fatal(err)
		}
		s := NewServer(agent.NewRuntime(agent.Config{
			CWD: base, SessionDir: override, Store: store,
		}), "test", "", nil)
		defer s.Stop()
		child, _, err := s.selectWorker(activationRequest{Action: "new", CWD: "~"})
		if err != nil {
			t.Fatal(err)
		}
		next, _, err := child.selectWorker(activationRequest{Action: "new"})
		if err != nil {
			t.Fatal(err)
		}
		want, err := session.ResolveSessionDir(home, override)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []*Server{child, next} {
			if v.rt.CWD() != home || filepath.Dir(v.rt.Store().FilePath()) != want || v.effectiveSessionDir() != want {
				t.Errorf("cwd=%q session=%q, expected directory %q", v.rt.CWD(), v.rt.Store().FilePath(), want)
			}
		}
	}
}
