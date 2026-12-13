package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"pi-go/internal/fsutil"
)

const utf8BOM = "\xef\xbb\xbf"

// EditTool applies one or more exact (with fuzzy fallback) text replacements to a file.
type EditTool struct {
	cwd    string
	locker *fileLocker
}

// NewEditTool creates an EditTool anchored at cwd.
func NewEditTool(cwd string, locker *fileLocker) *EditTool {
	if locker == nil {
		locker = newFileLocker()
	}
	return &EditTool{cwd: cwd, locker: locker}
}

func (t *EditTool) Name() string { return "edit" }
func (t *EditTool) FileOps(args map[string]any) FileOp {
	if p, _ := args["path"].(string); p != "" {
		return FileOp{Modified: []string{p}}
	}
	return FileOp{}
}

func (t *EditTool) SummarizeArgs(args map[string]any) string {
	p, _ := args["path"].(string)
	return p
}
func (t *EditTool) PromptSnippet() string {
	return "Make precise file edits with exact text replacement, including multiple disjoint edits in one call"
}
func (t *EditTool) PromptGuidelines() []string {
	return []string{
		"Use edit for targeted changes. Batch multiple disjoint changes to one file in a single call.",
		"Each edits[].oldText must uniquely match the original file. Keep matches concise and non-overlapping.",
	}
}

func (t *EditTool) Description() string {
	return "Edit a file by replacing exact text. Supports one or more targeted, non-overlapping replacements matched against the original file. Each oldText must uniquely match the file."
}

func (t *EditTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to edit (relative or absolute)",
			},
			"edits": map[string]any{
				"type":        "array",
				"description": "One or more targeted replacements matched against the original file (non-overlapping).",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"oldText": map[string]any{
							"type":        "string",
							"description": "Exact text to find and replace (must uniquely match the file).",
						},
						"newText": map[string]any{
							"type":        "string",
							"description": "Replacement text.",
						},
					},
					"required": []string{"oldText", "newText"},
				},
			},
		},
		"required": []string{"path", "edits"},
	}
}

type textEdit struct {
	OldText string `json:"oldText"`
	NewText string `json:"newText"`
}

func parseEditArgs(raw json.RawMessage) (string, []textEdit, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", nil, fmt.Errorf("invalid edit arguments: %w", err)
	}

	var path string
	if rawPath, ok := obj["path"]; ok {
		if err := json.Unmarshal(rawPath, &path); err != nil {
			return "", nil, fmt.Errorf("invalid path: %w", err)
		}
	}
	if strings.TrimSpace(path) == "" {
		return "", nil, errors.New("path is required")
	}

	var edits []textEdit
	if rawEdits, ok := obj["edits"]; ok && len(rawEdits) > 0 && string(rawEdits) != "null" {
		if err := json.Unmarshal(rawEdits, &edits); err != nil {
			// Fallback 1: model sent a single edit object instead of array.
			var single textEdit
			if err2 := json.Unmarshal(rawEdits, &single); err2 == nil && single.OldText != "" {
				edits = []textEdit{single}
			} else {
				// Fallback 2: model sent edits as a JSON-encoded string.
				var asStr string
				if err3 := json.Unmarshal(rawEdits, &asStr); err3 == nil {
					if err4 := json.Unmarshal([]byte(asStr), &edits); err4 != nil {
						if err5 := json.Unmarshal([]byte(asStr), &single); err5 == nil {
							edits = []textEdit{single}
						}
					}
				}
			}
		}
	}

	// Fallback 3: legacy top-level oldText/newText.
	if len(edits) == 0 {
		if rawOld, ok := obj["oldText"]; ok {
			var oldText, newText string
			if err := json.Unmarshal(rawOld, &oldText); err == nil {
				if rawNew, ok2 := obj["newText"]; ok2 {
					_ = json.Unmarshal(rawNew, &newText)
				}
				edits = []textEdit{{OldText: oldText, NewText: newText}}
			}
		}
	}

	if len(edits) == 0 {
		return "", nil, errors.New("edits must contain at least one {oldText, newText} replacement")
	}
	return path, edits, nil
}

func (t *EditTool) Execute(ctx context.Context, rawArgs json.RawMessage, _ func(string)) (Result, error) {
	path, edits, err := parseEditArgs(rawArgs)
	if err != nil {
		return Result{}, err
	}

	absPath := ResolvePath(t.cwd, path)
	unlock := t.locker.Lock(absPath)
	defer unlock()

	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}

	targetPath, err := fsutil.ResolveWriteTarget(absPath)
	if err != nil {
		return Result{}, err
	}
	perm := os.FileMode(0o644)
	if info, statErr := os.Stat(targetPath); statErr == nil {
		perm = info.Mode().Perm()
	}
	rawBytes, err := os.ReadFile(targetPath)
	if err != nil {
		return Result{}, err
	}

	rawStr := string(rawBytes)
	hasBOM := strings.HasPrefix(rawStr, utf8BOM)
	body := strings.TrimPrefix(rawStr, utf8BOM)

	normalized := normalizeToLF(body)
	newNormalized, replacements, err := applyEditsToNormalized(normalized, edits, path)
	if err != nil {
		return Result{}, err
	}

	finalBody := applyReplacementsToOriginal(body, replacements)
	if hasBOM {
		finalBody = utf8BOM + finalBody
	}

	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if err := fsutil.AtomicWriteFile(targetPath, []byte(finalBody), perm); err != nil {
		return Result{}, err
	}

	diffText := generateDisplayDiff(normalized, newNormalized, 3)
	return Result{
		Output: fmt.Sprintf("Successfully edited %s (%d edit(s) applied).", path, len(edits)),
		Diff:   diffText,
		Meta:   map[string]any{"path": path, "edits": len(edits)},
	}, nil
}

type textReplacement struct {
	editIndex   int
	matchIndex  int
	matchLength int
	newText     string
}

func normalizeToLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func normalizeFuzzyRune(r rune) (byte, bool) {
	switch r {
	case '\u2018', '\u2019', '\u201A', '\u201B':
		return '\'', true
	case '\u201C', '\u201D', '\u201E', '\u201F':
		return '"', true
	case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
		return '-', true
	case '\u00A0', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2007',
		'\u2008', '\u2009', '\u200A', '\u202F', '\u205F', '\u3000':
		return ' ', true
	default:
		return 0, false
	}
}

type fuzzyIndex struct {
	text      string
	origStart []int // byte start in original LF content for each byte of text
	origEnd   []int // byte end in original LF content for each byte of text
}

// buildFuzzyIndex builds a fuzzy-normalized view of original alongside a byte-accurate map back
// to original LF offsets so fuzzy matches never rewrite untouched bytes outside the matched span.
func buildFuzzyIndex(original string) fuzzyIndex {
	var b strings.Builder
	b.Grow(len(original))
	origStart := make([]int, 0, len(original))
	origEnd := make([]int, 0, len(original))

	pos := 0
	for pos < len(original) {
		rel := strings.IndexByte(original[pos:], '\n')
		hasNL := rel != -1
		lineEnd := len(original)
		if hasNL {
			lineEnd = pos + rel
		}

		// Strip trailing horizontal whitespace per line.
		trimmedEnd := lineEnd
		for trimmedEnd > pos && (original[trimmedEnd-1] == ' ' || original[trimmedEnd-1] == '\t') {
			trimmedEnd--
		}

		for i := pos; i < trimmedEnd; {
			r, size := utf8.DecodeRuneInString(original[i:trimmedEnd])
			if repl, ok := normalizeFuzzyRune(r); ok {
				b.WriteByte(repl)
				origStart = append(origStart, i)
				origEnd = append(origEnd, i+size)
			} else {
				for k := 0; k < size; k++ {
					b.WriteByte(original[i+k])
					origStart = append(origStart, i+k)
					origEnd = append(origEnd, i+k+1)
				}
			}
			i += size
		}

		if hasNL {
			b.WriteByte('\n')
			origStart = append(origStart, lineEnd)
			origEnd = append(origEnd, lineEnd+1)
			pos = lineEnd + 1
		} else {
			pos = lineEnd
		}
	}

	return fuzzyIndex{
		text:      b.String(),
		origStart: origStart,
		origEnd:   origEnd,
	}
}

func normalizeForFuzzy(s string) string {
	return buildFuzzyIndex(s).text
}

// mapSpan maps a matched byte span [fStart, fEnd) in f.text back to exact bytes [oStart, oEnd)
// in original without touching surrounding characters on the same line.
func (f fuzzyIndex) mapSpan(original string, fStart, fEnd int, rawOldText string) (int, int) {
	oStart := f.origStart[fStart]
	oEnd := f.origEnd[fEnd-1]

	// If rawOldText began with a whitespace-only line whose spaces were stripped before '\n',
	// include those leading spaces on that line in the replacement span.
	if f.text[fStart] == '\n' && startsWithWhitespaceLine(rawOldText) {
		for oStart > 0 && (original[oStart-1] == ' ' || original[oStart-1] == '\t') {
			oStart--
		}
	}
	// If rawOldText ended with trailing horizontal whitespace at the end of a fuzzy line,
	// consume the original line's trailing horizontal whitespace too.
	if endsWithHorizontalSpace(rawOldText) && (fEnd == len(f.text) || f.text[fEnd] == '\n') {
		for oEnd < len(original) && (original[oEnd] == ' ' || original[oEnd] == '\t') {
			oEnd++
		}
	}
	return oStart, oEnd
}

func startsWithWhitespaceLine(s string) bool {
	nl := strings.IndexByte(s, '\n')
	if nl <= 0 {
		return false
	}
	for i := 0; i < nl; i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func endsWithHorizontalSpace(s string) bool {
	if s == "" {
		return false
	}
	last := s[len(s)-1]
	return last == ' ' || last == '\t'
}

func applyEditsToNormalized(content string, edits []textEdit, path string) (string, []textReplacement, error) {
	normEdits := make([]textEdit, len(edits))
	for i, e := range edits {
		normEdits[i] = textEdit{
			OldText: normalizeToLF(e.OldText),
			NewText: normalizeToLF(e.NewText),
		}
		if normEdits[i].OldText == "" {
			return "", nil, fmt.Errorf("edits[%d].oldText must not be empty in %s", i, path)
		}
	}

	var (
		fIdx     fuzzyIndex
		hasFuzzy bool
	)

	matched := make([]textReplacement, 0, len(normEdits))
	for i, e := range normEdits {
		// Try exact matching per edit first so one fuzzy edit never weakens other edits in the batch.
		if idx := strings.Index(content, e.OldText); idx != -1 {
			if count := strings.Count(content, e.OldText); count > 1 {
				if len(normEdits) == 1 {
					return "", nil, fmt.Errorf("found %d occurrences of oldText in %s; provide more surrounding context to make it unique", count, path)
				}
				return "", nil, fmt.Errorf("found %d occurrences of edits[%d].oldText in %s; each oldText must be unique", count, i, path)
			}
			matched = append(matched, textReplacement{
				editIndex:   i,
				matchIndex:  idx,
				matchLength: len(e.OldText),
				newText:     e.NewText,
			})
			continue
		}

		// Per-edit fuzzy fallback mapped back to exact original byte bounds.
		if !hasFuzzy {
			fIdx = buildFuzzyIndex(content)
			hasFuzzy = true
		}
		needle := normalizeForFuzzy(e.OldText)
		if needle == "" {
			if len(normEdits) == 1 {
				return "", nil, fmt.Errorf("could not find oldText in %s; verify exact content and whitespace", path)
			}
			return "", nil, fmt.Errorf("could not find edits[%d].oldText in %s", i, path)
		}
		idx := strings.Index(fIdx.text, needle)
		if idx == -1 {
			if len(normEdits) == 1 {
				return "", nil, fmt.Errorf("could not find oldText in %s; verify exact content and whitespace", path)
			}
			return "", nil, fmt.Errorf("could not find edits[%d].oldText in %s", i, path)
		}
		if count := strings.Count(fIdx.text, needle); count > 1 {
			if len(normEdits) == 1 {
				return "", nil, fmt.Errorf("found %d occurrences of oldText in %s; provide more surrounding context to make it unique", count, path)
			}
			return "", nil, fmt.Errorf("found %d occurrences of edits[%d].oldText in %s; each oldText must be unique", count, i, path)
		}
		oStart, oEnd := fIdx.mapSpan(content, idx, idx+len(needle), e.OldText)
		matched = append(matched, textReplacement{
			editIndex:   i,
			matchIndex:  oStart,
			matchLength: oEnd - oStart,
			newText:     e.NewText,
		})
	}

	sort.Slice(matched, func(i, j int) bool {
		return matched[i].matchIndex < matched[j].matchIndex
	})

	for i := 1; i < len(matched); i++ {
		prev, cur := matched[i-1], matched[i]
		if prev.matchIndex+prev.matchLength > cur.matchIndex {
			return "", nil, fmt.Errorf("edits[%d] and edits[%d] overlap in %s; merge them into one edit", prev.editIndex, cur.editIndex, path)
		}
	}

	updated := applyReplacements(content, matched, 0)
	if updated == content {
		return "", nil, fmt.Errorf("no changes made to %s: replacement produced identical content", path)
	}
	return updated, matched, nil
}

func applyReplacements(s string, reps []textReplacement, baseOffset int) string {
	var b strings.Builder
	pos := 0
	for _, r := range reps {
		start := r.matchIndex - baseOffset
		b.WriteString(s[pos:start])
		b.WriteString(r.newText)
		pos = start + r.matchLength
	}
	b.WriteString(s[pos:])
	return b.String()
}

// applyReplacementsToOriginal applies LF-space replacements directly onto the original content,
// preserving untouched CRLF/LF bytes and matching the line ending at each replacement site.
func applyReplacementsToOriginal(original string, reps []textReplacement) string {
	crlfBefore := 0
	nextCRLF := strings.Index(original, "\r\n")
	toOriginal := func(offset int) int {
		for nextCRLF != -1 && nextCRLF-crlfBefore < offset {
			crlfBefore++
			rest := original[nextCRLF+2:]
			if idx := strings.Index(rest, "\r\n"); idx != -1 {
				nextCRLF = nextCRLF + 2 + idx
			} else {
				nextCRLF = -1
			}
		}
		return offset + crlfBefore
	}

	var b strings.Builder
	pos := 0
	for _, r := range reps {
		start := toOriginal(r.matchIndex)
		end := toOriginal(r.matchIndex + r.matchLength)
		b.WriteString(original[pos:start])
		ending := detectLineEndingAt(original, start)
		if ending == "\n" {
			b.WriteString(r.newText)
		} else {
			b.WriteString(strings.ReplaceAll(r.newText, "\n", ending))
		}
		pos = end
	}
	b.WriteString(original[pos:])
	return b.String()
}

func detectLineEndingAt(content string, offset int) string {
	idx := -1
	if offset < len(content) {
		if rel := strings.IndexByte(content[offset:], '\n'); rel != -1 {
			idx = offset + rel
		}
	}
	if idx == -1 {
		idx = strings.LastIndexByte(content[:min(offset, len(content))], '\n')
	}
	if idx > 0 && content[idx-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

// --- Clean line-level diff formatter (zero external dependencies) ---

type diffOpKind int

const (
	diffEqual diffOpKind = iota
	diffDelete
	diffInsert
)

type diffLine struct {
	kind   diffOpKind
	oldNum int
	newNum int
	text   string
}

func generateDisplayDiff(oldContent, newContent string, contextLines int) string {
	oldLines := splitLinesForCounting(oldContent)
	newLines := splitLinesForCounting(newContent)

	// Trim identical prefix & suffix to keep DP matrix tiny even on large files.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd := len(oldLines)
	newEnd := len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}

	var ops []diffLine
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffLine{kind: diffEqual, oldNum: i + 1, newNum: i + 1, text: oldLines[i]})
	}

	midOld := oldLines[prefix:oldEnd]
	midNew := newLines[prefix:newEnd]
	// Fall back to direct delete+insert if middle section is huge (>2000x2000) to stay O(1) memory.
	if len(midOld)*len(midNew) > 4_000_000 {
		for i, l := range midOld {
			ops = append(ops, diffLine{kind: diffDelete, oldNum: prefix + i + 1, text: l})
		}
		for i, l := range midNew {
			ops = append(ops, diffLine{kind: diffInsert, newNum: prefix + i + 1, text: l})
		}
	} else {
		ops = append(ops, lcsDiff(midOld, midNew, prefix+1, prefix+1)...)
	}

	for i := 0; i < len(oldLines)-oldEnd; i++ {
		ops = append(ops, diffLine{
			kind:   diffEqual,
			oldNum: oldEnd + i + 1,
			newNum: newEnd + i + 1,
			text:   oldLines[oldEnd+i],
		})
	}

	return formatDiffWithContext(ops, max(len(oldLines), len(newLines)), contextLines)
}

func lcsDiff(a, b []string, oldStart, newStart int) []diffLine {
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var out []diffLine
	i, j := 0, 0
	for i < m || j < n {
		switch {
		case i < m && j < n && a[i] == b[j]:
			out = append(out, diffLine{kind: diffEqual, oldNum: oldStart + i, newNum: newStart + j, text: a[i]})
			i++
			j++
		case i < m && (j == n || dp[i+1][j] >= dp[i][j+1]):
			out = append(out, diffLine{kind: diffDelete, oldNum: oldStart + i, text: a[i]})
			i++
		default:
			out = append(out, diffLine{kind: diffInsert, newNum: newStart + j, text: b[j]})
			j++
		}
	}
	return out
}

func formatDiffWithContext(ops []diffLine, maxLineNum, ctxLines int) string {
	keep := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind != diffEqual {
			lo := max(0, i-ctxLines)
			hi := min(len(ops)-1, i+ctxLines)
			for k := lo; k <= hi; k++ {
				keep[k] = true
			}
		}
	}

	width := len(strconv.Itoa(max(1, maxLineNum)))
	var lines []string
	skipping := false
	seenAny := false

	for i, op := range ops {
		if !keep[i] {
			if seenAny && !skipping {
				skipping = true
			}
			continue
		}
		if skipping {
			lines = append(lines, fmt.Sprintf(" %*s ...", width, ""))
			skipping = false
		}
		seenAny = true
		switch op.kind {
		case diffEqual:
			lines = append(lines, fmt.Sprintf(" %*d %s", width, op.oldNum, op.text))
		case diffDelete:
			lines = append(lines, fmt.Sprintf("-%*d %s", width, op.oldNum, op.text))
		case diffInsert:
			lines = append(lines, fmt.Sprintf("+%*d %s", width, op.newNum, op.text))
		}
	}
	return strings.Join(lines, "\n")
}
