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

func normalizeForFuzzy(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	out := strings.Join(lines, "\n")
	replacer := strings.NewReplacer(
		"\u2018", "'", "\u2019", "'", "\u201A", "'", "\u201B", "'",
		"\u201C", "\"", "\u201D", "\"", "\u201E", "\"", "\u201F", "\"",
		"\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2014", "-", "\u2015", "-", "\u2212", "-",
		"\u00A0", " ", "\u2002", " ", "\u2003", " ", "\u2004", " ", "\u2005", " ", "\u2006", " ", "\u2007", " ",
		"\u2008", " ", "\u2009", " ", "\u200A", " ", "\u202F", " ", "\u205F", " ", "\u3000", " ",
	)
	return replacer.Replace(out)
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

	// Determine whether any edit requires fuzzy fallback.
	useFuzzy := false
	for _, e := range normEdits {
		if !strings.Contains(content, e.OldText) {
			useFuzzy = true
			break
		}
	}

	base := content
	if useFuzzy {
		base = normalizeForFuzzy(content)
	}

	matched := make([]textReplacement, 0, len(normEdits))
	for i, e := range normEdits {
		needle := e.OldText
		if useFuzzy {
			needle = normalizeForFuzzy(needle)
		}
		idx := strings.Index(base, needle)
		if idx == -1 {
			if len(normEdits) == 1 {
				return "", nil, fmt.Errorf("could not find oldText in %s; verify exact content and whitespace", path)
			}
			return "", nil, fmt.Errorf("could not find edits[%d].oldText in %s", i, path)
		}
		if count := strings.Count(base, needle); count > 1 {
			if len(normEdits) == 1 {
				return "", nil, fmt.Errorf("found %d occurrences of oldText in %s; provide more surrounding context to make it unique", count, path)
			}
			return "", nil, fmt.Errorf("found %d occurrences of edits[%d].oldText in %s; each oldText must be unique", count, i, path)
		}
		matched = append(matched, textReplacement{
			editIndex:   i,
			matchIndex:  idx,
			matchLength: len(needle),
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

	replacements := matched
	if useFuzzy {
		var err error
		replacements, err = widenToOriginalLines(content, base, matched)
		if err != nil {
			return "", nil, err
		}
	}

	updated := applyReplacements(content, replacements, 0)
	if updated == content {
		return "", nil, fmt.Errorf("no changes made to %s: replacement produced identical content", path)
	}
	return updated, replacements, nil
}

type lineSpan struct {
	start int
	end   int
}

func getLineSpans(s string) []lineSpan {
	if s == "" {
		return nil
	}
	var spans []lineSpan
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			spans = append(spans, lineSpan{start: start, end: i + 1})
			start = i + 1
		}
	}
	if start < len(s) {
		spans = append(spans, lineSpan{start: start, end: len(s)})
	}
	return spans
}

// widenToOriginalLines maps fuzzy-space replacements back to whole-line slices of the original
// LF content so untouched lines preserve their exact bytes.
func widenToOriginalLines(original, fuzzy string, reps []textReplacement) ([]textReplacement, error) {
	origSpans := getLineSpans(original)
	fuzzySpans := getLineSpans(fuzzy)
	if len(origSpans) != len(fuzzySpans) {
		return nil, errors.New("fuzzy normalization altered line count")
	}

	type group struct {
		startLine int
		endLine   int // exclusive
		reps      []textReplacement
	}
	var groups []group

	for _, r := range reps {
		rStart := r.matchIndex
		rEnd := r.matchIndex + r.matchLength
		sLine := -1
		for i, sp := range fuzzySpans {
			if rStart >= sp.start && rStart < sp.end {
				sLine = i
				break
			}
		}
		if sLine == -1 {
			return nil, errors.New("replacement outside file bounds")
		}
		eLine := sLine
		for eLine < len(fuzzySpans) && fuzzySpans[eLine].end < rEnd {
			eLine++
		}
		if eLine >= len(fuzzySpans) {
			return nil, errors.New("replacement end outside file bounds")
		}
		eLine++ // exclusive

		if n := len(groups); n > 0 && sLine < groups[n-1].endLine {
			if eLine > groups[n-1].endLine {
				groups[n-1].endLine = eLine
			}
			groups[n-1].reps = append(groups[n-1].reps, r)
		} else {
			groups = append(groups, group{startLine: sLine, endLine: eLine, reps: []textReplacement{r}})
		}
	}

	out := make([]textReplacement, 0, len(groups))
	for _, g := range groups {
		fStart := fuzzySpans[g.startLine].start
		fEnd := fuzzySpans[g.endLine-1].end
		oStart := origSpans[g.startLine].start
		oEnd := origSpans[g.endLine-1].end
		out = append(out, textReplacement{
			matchIndex:  oStart,
			matchLength: oEnd - oStart,
			newText:     applyReplacements(fuzzy[fStart:fEnd], g.reps, fStart),
		})
	}
	return out, nil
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
