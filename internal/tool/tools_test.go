package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestReadWriteEditTools(t *testing.T) {
	dir := t.TempDir()
	reg := DefaultRegistry(dir, "")

	// 1. Write file in nested directory.
	res, err := reg.Execute(context.Background(), "write", json.RawMessage(`{"path":"sub/hello.txt","content":"line 1\r\nline 2\r\nline 3\r\n"}`), nil)
	if err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if !strings.Contains(res.Output, "sub/hello.txt") {
		t.Fatalf("unexpected write output: %q", res.Output)
	}

	// 2. Read with offset & limit.
	res, err = reg.Execute(context.Background(), "read", json.RawMessage(`{"path":"sub/hello.txt","offset":2,"limit":1}`), nil)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !strings.HasPrefix(res.Output, "line 2") || !strings.Contains(res.Output, "offset=3") {
		t.Fatalf("unexpected read output: %q", res.Output)
	}

	// 3. Edit with multiple disjoint replacements preserving CRLF.
	res, err = reg.Execute(context.Background(), "edit", json.RawMessage(`{
		"path": "sub/hello.txt",
		"edits": [
			{"oldText": "line 1", "newText": "LINE ONE"},
			{"oldText": "line 3", "newText": "LINE THREE"}
		]
	}`), nil)
	if err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if res.Diff == "" || !strings.Contains(res.Diff, "-1 line 1") || !strings.Contains(res.Diff, "+1 LINE ONE") {
		t.Fatalf("unexpected diff:\n%s", res.Diff)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "sub", "hello.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	expected := "LINE ONE\r\nline 2\r\nLINE THREE\r\n"
	if string(raw) != expected {
		t.Fatalf("expected %q, got %q", expected, string(raw))
	}

	// 4. Edit fuzzy fallback (trailing whitespace mismatch on multiline match + smart quotes)
	// while keeping untouched lines byte-identical.
	if err := os.WriteFile(filepath.Join(dir, "fuzzy.txt"), []byte("alpha   \nbeta\ngamma   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = reg.Execute(context.Background(), "edit", json.RawMessage(`{"path":"fuzzy.txt","edits":[{"oldText":"alpha\nbeta","newText":"ALPHA\nbeta"}]}`), nil)
	if err != nil {
		t.Fatalf("fuzzy edit failed: %v", err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "fuzzy.txt"))
	if string(raw) != "ALPHA\nbeta\ngamma   \n" {
		t.Fatalf("unexpected fuzzy result: %q", string(raw))
	}

	// 5. Atomic writes and edits must leave no leftover .pi-tmp-* files behind.
	for _, checkDir := range []string{dir, filepath.Join(dir, "sub")} {
		entries, err := os.ReadDir(checkDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".pi-tmp-") {
				t.Fatalf("leftover temp file in %s: %s", checkDir, e.Name())
			}
		}
	}
}

func TestBashTool(t *testing.T) {
	dir := t.TempDir()
	reg := DefaultRegistry(dir, "")

	res, err := reg.Execute(context.Background(), "bash", json.RawMessage(`{"command":"printf 'hello\\nworld\\n'"}`), nil)
	if err != nil {
		t.Fatalf("bash failed: %v", err)
	}
	if strings.TrimSpace(res.Output) != "hello\nworld" {
		t.Fatalf("unexpected bash output: %q", res.Output)
	}
}

func TestTruncateTail(t *testing.T) {
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = "line"
	}
	res := TruncateTail(strings.Join(lines, "\n"), 10, DefaultMaxBytes)
	if !res.Truncated || res.OutputLines != 10 || res.TruncatedBy != "lines" {
		t.Fatalf("unexpected truncation: %+v", res)
	}
}

func TestBashStreamingBufferLargeOutputKeepsTrueTail(t *testing.T) {
	buf := newStreamingBuffer(DefaultMaxLines, DefaultMaxBytes, bashTailBufferBytes, nil)

	const totalTarget = 12 * 1024 * 1024 // 12MB (> old 10MB cap)
	head := []byte("START_HEADER_LINE\n")
	if _, err := buf.Write(head); err != nil {
		t.Fatal(err)
	}

	chunk := bytes.Repeat([]byte("0123456789abcdef中文\n"), 4096) // ~94KB per write with multi-byte UTF-8
	written := len(head)
	for written < totalTarget {
		if _, err := buf.Write(chunk); err != nil {
			t.Fatal(err)
		}
		written += len(chunk)
	}

	marker := []byte("FINAL_ERROR_MARKER_AT_12MB\n")
	if _, err := buf.Write(marker); err != nil {
		t.Fatal(err)
	}
	written += len(marker)

	tail, spillPath := buf.Finish()
	if spillPath == "" {
		t.Fatalf("expected spill file for 12MB output")
	}
	t.Cleanup(func() { _ = os.Remove(spillPath) })

	if len(tail) > bashTailBufferBytes {
		t.Fatalf("tail buffer exceeded cap: %d > %d", len(tail), bashTailBufferBytes)
	}
	if !utf8.ValidString(tail) {
		t.Fatalf("rolling tail buffer broke UTF-8 boundary")
	}

	trunc := TruncateTail(tail, DefaultMaxLines, DefaultMaxBytes)
	if !trunc.Truncated {
		t.Fatalf("expected TruncateTail to report Truncated=true")
	}
	if !strings.HasSuffix(trunc.Content, "FINAL_ERROR_MARKER_AT_12MB") {
		t.Fatalf("expected true ending marker in truncated tail, got suffix %q", trunc.Content[max(0, len(trunc.Content)-60):])
	}

	info, err := os.Stat(spillPath)
	if err != nil {
		t.Fatalf("stat spill file: %v", err)
	}
	if int(info.Size()) != written {
		t.Fatalf("spill file size = %d, want full %d bytes", info.Size(), written)
	}
	f, err := os.Open(spillPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	gotHead := make([]byte, len(head))
	if _, err := f.ReadAt(gotHead, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotHead, head) {
		t.Fatalf("spill file head mismatch: %q", gotHead)
	}
	gotEnd := make([]byte, len(marker))
	if _, err := f.ReadAt(gotEnd, int64(written-len(marker))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotEnd, marker) {
		t.Fatalf("spill file tail mismatch: %q", gotEnd)
	}
}

func TestBashBackgroundProcessDoesNotHang(t *testing.T) {
	dir := t.TempDir()
	origDelay := bashWaitDelay
	bashWaitDelay = 300 * time.Millisecond
	defer func() { bashWaitDelay = origDelay }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	start := time.Now()
	out, err := RunBash(ctx, dir, "", "sleep 3 & echo launched", 0, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RunBash failed: %v", err)
	}
	if elapsed >= 2500*time.Millisecond {
		t.Fatalf("RunBash hung waiting on background process (%s)", elapsed)
	}
	if out.TimedOut || out.Cancelled {
		t.Fatalf("expected normal exit, got timedOut=%v cancelled=%v", out.TimedOut, out.Cancelled)
	}
	if out.ExitCode != 0 {
		t.Fatalf("expected exit code 0 when shell exited cleanly, got %d", out.ExitCode)
	}
	if !strings.Contains(out.Output, "launched") {
		t.Fatalf("expected stdout before background wait delay, got %q", out.Output)
	}
}

func TestBashTimeoutAndCancel(t *testing.T) {
	dir := t.TempDir()

	// 1. Timeout
	out, err := RunBash(context.Background(), dir, "", "sleep 5", 300*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("RunBash timeout returned error: %v", err)
	}
	if !out.TimedOut || out.Cancelled {
		t.Fatalf("expected TimedOut=true Cancelled=false, got %+v", out)
	}

	// 2. Context cancellation
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	out, err = RunBash(ctx, dir, "", "sleep 5", 0, nil)
	if err != nil {
		t.Fatalf("RunBash cancel returned error: %v", err)
	}
	if !out.Cancelled || out.TimedOut {
		t.Fatalf("expected Cancelled=true TimedOut=false, got %+v", out)
	}
}

func TestAtomicWriteAndEditPreserveSymlinksAndLockAliases(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(realDir, "Target.txt")
	if err := os.WriteFile(realFile, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case-insensitive OS lock key normalization.
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		upper := filepath.Join(realDir, "TARGET.TXT")
		if canonicalLockKey(realFile) != canonicalLockKey(upper) {
			t.Fatalf("expected identical lock keys for case aliases: %q vs %q", canonicalLockKey(realFile), canonicalLockKey(upper))
		}
	}

	linkPath := filepath.Join(dir, "link.txt")
	if err := os.Symlink(realFile, linkPath); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("os.Symlink requires elevated privileges or Developer Mode on Windows: %v", err)
		}
		t.Fatal(err)
	}

	if canonicalLockKey(realFile) != canonicalLockKey(linkPath) {
		t.Fatalf("expected symlink and target to share lock key: %q vs %q", canonicalLockKey(realFile), canonicalLockKey(linkPath))
	}

	reg := DefaultRegistry(dir, "")

	// Edit through symlink must update target while keeping linkPath a symlink.
	if _, err := reg.Execute(context.Background(), "edit", json.RawMessage(`{"path":"link.txt","edits":[{"oldText":"world","newText":"symlink"}]}`), nil); err != nil {
		t.Fatalf("edit via symlink: %v", err)
	}
	info, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("edit replaced symlink with regular file")
	}
	got, err := os.ReadFile(realFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello symlink\n" {
		t.Fatalf("target file not updated: %q", string(got))
	}

	// Write through symlink must also preserve symlink.
	if _, err := reg.Execute(context.Background(), "write", json.RawMessage(`{"path":"link.txt","content":"rewritten\n"}`), nil); err != nil {
		t.Fatalf("write via symlink: %v", err)
	}
	info, err = os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("write replaced symlink with regular file")
	}
	got, err = os.ReadFile(realFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "rewritten\n" {
		t.Fatalf("target file not rewritten: %q", string(got))
	}
}

func TestReadToolOffsetValidationAndLargeFileEarlyStop(t *testing.T) {
	dir := t.TempDir()
	reg := DefaultRegistry(dir, "")

	var sb strings.Builder
	for i := 1; i <= 500; i++ {
		sb.WriteString("payload-line-for-read-early-stop-test-0123456789\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "big.log"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. offset <= 0 must be rejected explicitly.
	for _, raw := range []string{`{"path":"big.log","offset":0}`, `{"path":"big.log","offset":-3}`} {
		if _, err := reg.Execute(context.Background(), "read", json.RawMessage(raw), nil); err == nil {
			t.Fatalf("expected error for %s, got nil", raw)
		}
	}

	// 2. Normal file size reports exact total lines.
	res, err := reg.Execute(context.Background(), "read", json.RawMessage(`{"path":"big.log","offset":1,"limit":3}`), nil)
	if err != nil {
		t.Fatalf("read exact failed: %v", err)
	}
	if !strings.Contains(res.Output, "497 more lines in file. Use offset=4 to continue.") {
		t.Fatalf("expected exact remaining count, got:\n%s", res.Output)
	}
	if res.Meta["total_lines"] != 500 {
		t.Fatalf("expected Meta total_lines=500, got %+v", res.Meta)
	}

	// 3. Large file (> readExactCountMaxFileBytes) skips scanning the remainder.
	origCap := readExactCountMaxFileBytes
	readExactCountMaxFileBytes = 1024
	defer func() { readExactCountMaxFileBytes = origCap }()

	res, err = reg.Execute(context.Background(), "read", json.RawMessage(`{"path":"big.log","offset":2,"limit":2}`), nil)
	if err != nil {
		t.Fatalf("read large file failed: %v", err)
	}
	if !strings.Contains(res.Output, "More lines remain in large file") || !strings.Contains(res.Output, "offset=4") {
		t.Fatalf("expected large-file continuation hint, got:\n%s", res.Output)
	}
	if _, hasTotal := res.Meta["total_lines"]; hasTotal {
		t.Fatalf("large file early stop should not claim exact total_lines: %+v", res.Meta)
	}
	if _, hasSize := res.Meta["file_size"]; !hasSize {
		t.Fatalf("expected file_size metadata on large file: %+v", res.Meta)
	}

	// 4. Reading through the end of a large file still completes cleanly without false "more lines".
	res, err = reg.Execute(context.Background(), "read", json.RawMessage(`{"path":"big.log","offset":499,"limit":5}`), nil)
	if err != nil {
		t.Fatalf("read tail of large file failed: %v", err)
	}
	if strings.Contains(res.Output, "More lines remain") {
		t.Fatalf("unexpected continuation hint at EOF:\n%s", res.Output)
	}
}

func TestProbeShellEnvCachesResult(t *testing.T) {
	dir := t.TempDir()
	env1 := ProbeShellEnv(dir, "")
	if !env1.Probed || env1.ShellPath == "" {
		t.Fatalf("expected ProbeShellEnv to probe shell, got %+v", env1)
	}
	start := time.Now()
	env2 := ProbeShellEnv(dir, "")
	if env1 != env2 {
		t.Fatalf("cached ShellEnv mismatch: %+v vs %+v", env1, env2)
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("expected cached ProbeShellEnv to return immediately, took %s", elapsed)
	}
}

func TestEditFuzzyPerEditPreservesUntouchedLineBytes(t *testing.T) {
	dir := t.TempDir()
	reg := DefaultRegistry(dir, "")

	// Line 1 has smart quotes, NBSP (\u00A0), and trailing spaces OUTSIDE the targeted substring.
	// Line 2 has exact text alongside smart quotes & trailing spaces that should be matched EXACTLY
	// even though edit 1 uses fuzzy matching in the same batch.
	orig := "prefix \u201ckeep\u201d\u00A0and \u201ctarget\u201d   \n" +
		"exact_hit with \u201csmart\u201d   \n"
	if err := os.WriteFile(filepath.Join(dir, "preserve.txt"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := reg.Execute(context.Background(), "edit", json.RawMessage(`{
		"path": "preserve.txt",
		"edits": [
			{"oldText": "\"target\"", "newText": "\"REPLACED\""},
			{"oldText": "exact_hit", "newText": "EXACT_OK"}
		]
	}`), nil)
	if err != nil {
		t.Fatalf("mixed exact+fuzzy edit failed: %v", err)
	}

	gotBytes, err := os.ReadFile(filepath.Join(dir, "preserve.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "prefix \u201ckeep\u201d\u00A0and \"REPLACED\"   \n" +
		"EXACT_OK with \u201csmart\u201d   \n"
	if string(gotBytes) != want {
		t.Fatalf("fuzzy edit altered untouched characters:\ngot:  %q\nwant: %q", string(gotBytes), want)
	}

	// Whitespace-only unmatched oldText must fail instead of matching index 0 after fuzzy trim.
	if _, err := reg.Execute(context.Background(), "edit", json.RawMessage(`{
		"path": "preserve.txt",
		"edits": [{"oldText": "\t\t\t", "newText": "x"}]
	}`), nil); err == nil {
		t.Fatalf("expected error for unmatched whitespace-only oldText")
	}

	// Mixed batch: an exact edit that uniquely matches exact text must NOT fail as ambiguous
	// just because another edit in the batch needs fuzzy matching and normalizes a lookalike line.
	mixed := "say \"hi\"\nsay \u201chi\u201d\nreplace \u201cthis\u201d\n"
	if err := os.WriteFile(filepath.Join(dir, "mixed.txt"), []byte(mixed), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = reg.Execute(context.Background(), "edit", json.RawMessage(`{
		"path": "mixed.txt",
		"edits": [
			{"oldText": "say \"hi\"", "newText": "say \"HI\""},
			{"oldText": "replace \"this\"", "newText": "replace \"THAT\""}
		]
	}`), nil)
	if err != nil {
		t.Fatalf("exact edit should stay exact in mixed batch: %v", err)
	}
	gotMixed, _ := os.ReadFile(filepath.Join(dir, "mixed.txt"))
	wantMixed := "say \"HI\"\nsay \u201chi\u201d\nreplace \"THAT\"\n"
	if string(gotMixed) != wantMixed {
		t.Fatalf("unexpected mixed batch output:\ngot:  %q\nwant: %q", string(gotMixed), wantMixed)
	}
}

func TestAnchoredDiffLargeFileDisjointEditsAndByteTruncateTail(t *testing.T) {
	// 1. Anchored diff on a 2,000-line file with disjoint edits near top and bottom
	// must produce exact line numbers and a separator without quadratic DP work.
	var sb strings.Builder
	for i := 1; i <= 2000; i++ {
		sb.WriteString("line-" + string(rune('0'+(i/1000)%10)) + string(rune('0'+(i/100)%10)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10)) + "\n")
	}
	content := sb.String()
	_, reps, err := applyEditsToNormalized(content, []textEdit{
		{OldText: "line-0050", NewText: "FIFTY-A\nFIFTY-B"},
		{OldText: "line-1950", NewText: "NINETEEN-FIFTY"},
	}, "big.txt")
	if err != nil {
		t.Fatalf("applyEditsToNormalized: %v", err)
	}
	diff := generateDisplayDiffForReplacements(content, reps, 3)
	for _, want := range []string{"-  50 line-0050", "+  50 FIFTY-A", "+  51 FIFTY-B", " ...", "-1950 line-1950", "+1951 NINETEEN-FIFTY"} {
		if !strings.Contains(diff, want) {
			t.Fatalf("expected %q in anchored diff:\n%s", want, diff)
		}
	}

	// 2. TruncateTail reverse-scan matches exact UTF-8 byte truncation and single oversized line behavior.
	res := TruncateTail("first\nsecond\nthird\n", 2, 100)
	if !res.Truncated || res.Content != "second\nthird" || res.TotalLines != 3 || res.OutputLines != 2 {
		t.Fatalf("unexpected TruncateTail lines result: %+v", res)
	}
	bigLine := strings.Repeat("中文", 20) // 120 bytes
	resBytes := TruncateTail(bigLine, 10, 10)
	if !resBytes.Truncated || !resBytes.LastLinePartial || !utf8.ValidString(resBytes.Content) || len(resBytes.Content) > 10 {
		t.Fatalf("unexpected TruncateTail single oversized line: %+v", resBytes)
	}
}

func TestWriteToolOverwriteDiff(t *testing.T) {
	dir := t.TempDir()
	reg := DefaultRegistry(dir, "")

	// 1. New file produces no diff.
	res, err := reg.Execute(context.Background(), "write", json.RawMessage(`{"path":"note.txt","content":"alpha\nbeta\n"}`), nil)
	if err != nil {
		t.Fatalf("initial write failed: %v", err)
	}
	if res.Diff != "" {
		t.Fatalf("expected empty diff for new file, got:\n%s", res.Diff)
	}

	// 2. Identical overwrite produces no diff.
	res, err = reg.Execute(context.Background(), "write", json.RawMessage(`{"path":"note.txt","content":"alpha\nbeta\n"}`), nil)
	if err != nil {
		t.Fatalf("identical write failed: %v", err)
	}
	if res.Diff != "" {
		t.Fatalf("expected empty diff for identical overwrite, got:\n%s", res.Diff)
	}

	// 3. Overwriting an existing text file produces a compact diff.
	res, err = reg.Execute(context.Background(), "write", json.RawMessage(`{"path":"note.txt","content":"alpha\nBETA\ngamma\n"}`), nil)
	if err != nil {
		t.Fatalf("overwrite failed: %v", err)
	}
	if !strings.Contains(res.Diff, "-2 beta") || !strings.Contains(res.Diff, "+2 BETA") || !strings.Contains(res.Diff, "+3 gamma") {
		t.Fatalf("unexpected write overwrite diff:\n%s", res.Diff)
	}

	// 4. Overwriting a binary file skips diff generation cleanly.
	if err := os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = reg.Execute(context.Background(), "write", json.RawMessage(`{"path":"bin.dat","content":"now text\n"}`), nil)
	if err != nil {
		t.Fatalf("binary overwrite failed: %v", err)
	}
	if res.Diff != "" {
		t.Fatalf("expected empty diff when overwriting binary file, got:\n%s", res.Diff)
	}

	// 5. Files exceeding writeDiffMaxFileBytes skip diff generation.
	big := strings.Repeat("x", writeDiffMaxFileBytes+16)
	if err := os.WriteFile(filepath.Join(dir, "huge.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	rawHuge, _ := json.Marshal(map[string]string{"path": "huge.txt", "content": "small\n"})
	res, err = reg.Execute(context.Background(), "write", rawHuge, nil)
	if err != nil {
		t.Fatalf("huge overwrite failed: %v", err)
	}
	if res.Diff != "" {
		t.Fatalf("expected empty diff for oversized file > %d bytes, got %d bytes", writeDiffMaxFileBytes, len(res.Diff))
	}
}
