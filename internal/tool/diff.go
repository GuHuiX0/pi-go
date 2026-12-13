package tool

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type diffOpKind int

const (
	diffEqual diffOpKind = iota
	diffDelete
	diffInsert
	diffSeparator
)

type diffLine struct {
	kind   diffOpKind
	oldNum int
	newNum int
	text   string
}

type byteSpan struct {
	start int
	end   int
}

func lineByteSpans(s string) []byteSpan {
	if s == "" {
		return nil
	}
	var spans []byteSpan
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			spans = append(spans, byteSpan{start: start, end: i + 1})
			start = i + 1
		}
	}
	if start < len(s) {
		spans = append(spans, byteSpan{start: start, end: len(s)})
	}
	return spans
}

func findLineIndex(spans []byteSpan, offset int) int {
	if len(spans) == 0 {
		return 0
	}
	idx := sort.Search(len(spans), func(i int) bool {
		return spans[i].end > offset
	})
	if idx >= len(spans) {
		return len(spans) - 1
	}
	return idx
}

// generateDisplayDiffForReplacements builds a contextual unified-style diff anchored directly
// to the known disjoint textReplacement byte spans, avoiding O(N^2) LCS across untouched middle lines.
func generateDisplayDiffForReplacements(oldContent string, reps []textReplacement, contextLines int) string {
	if len(reps) == 0 {
		return ""
	}
	spans := lineByteSpans(oldContent)
	if len(spans) == 0 {
		newContent := applyReplacements(oldContent, reps, 0)
		return generateDisplayDiff(oldContent, newContent, contextLines)
	}

	type editGroup struct {
		startLine int
		endLine   int // exclusive
		reps      []textReplacement
	}
	groups := make([]editGroup, 0, len(reps))
	for _, r := range reps {
		sLine := findLineIndex(spans, r.matchIndex)
		var eLine int
		if r.matchLength == 0 {
			eLine = sLine + 1
		} else {
			rEnd := r.matchIndex + r.matchLength
			eLine = findLineIndex(spans, rEnd-1) + 1
			// If a replacement removes or alters the newline ending eLine-1, the following line merges into it.
			if rEnd == spans[eLine-1].end && oldContent[rEnd-1] == '\n' && !strings.HasSuffix(r.newText, "\n") && eLine < len(spans) {
				eLine++
			}
		}
		if eLine > len(spans) {
			eLine = len(spans)
		}
		if n := len(groups); n > 0 && sLine <= groups[n-1].endLine {
			if eLine > groups[n-1].endLine {
				groups[n-1].endLine = eLine
			}
			groups[n-1].reps = append(groups[n-1].reps, r)
		} else {
			groups = append(groups, editGroup{
				startLine: sLine,
				endLine:   eLine,
				reps:      []textReplacement{r},
			})
		}
	}

	lineText := func(idx int) string {
		s := oldContent[spans[idx].start:spans[idx].end]
		return strings.TrimSuffix(s, "\n")
	}

	var ops []diffLine
	oldCur := 0
	newCur := 0

	emitEqualRange := func(from, to int) {
		for i := from; i < to; i++ {
			delta := i - oldCur
			ops = append(ops, diffLine{
				kind:   diffEqual,
				oldNum: i + 1,
				newNum: newCur + delta + 1,
				text:   lineText(i),
			})
		}
	}

	for gIdx, g := range groups {
		gap := g.startLine - oldCur
		if gap > 0 {
			if gIdx == 0 {
				emitEqualRange(max(oldCur, g.startLine-contextLines), g.startLine)
			} else if gap <= 2*contextLines {
				emitEqualRange(oldCur, g.startLine)
			} else {
				emitEqualRange(oldCur, oldCur+contextLines)
				ops = append(ops, diffLine{kind: diffSeparator})
				emitEqualRange(g.startLine-contextLines, g.startLine)
			}
			oldCur = g.startLine
			newCur += gap
		}

		chunkStart := spans[g.startLine].start
		chunkEnd := spans[g.endLine-1].end
		oldChunk := oldContent[chunkStart:chunkEnd]
		newChunk := applyReplacements(oldChunk, g.reps, chunkStart)

		oldLines := splitLinesForCounting(oldChunk)
		newLines := splitLinesForCounting(newChunk)
		ops = append(ops, diffLineSlice(oldLines, newLines, oldCur+1, newCur+1)...)

		oldCur += len(oldLines)
		newCur += len(newLines)
	}

	if rem := len(spans) - oldCur; rem > 0 {
		emitEqualRange(oldCur, min(len(spans), oldCur+contextLines))
	}

	totalNewLines := newCur + (len(spans) - oldCur)
	return formatDiffWithContext(ops, max(len(spans), totalNewLines), contextLines)
}

func generateDisplayDiff(oldContent, newContent string, contextLines int) string {
	oldLines := splitLinesForCounting(oldContent)
	newLines := splitLinesForCounting(newContent)
	ops := diffLineSlice(oldLines, newLines, 1, 1)
	return formatDiffWithContext(ops, max(len(oldLines), len(newLines)), contextLines)
}

func diffLineSlice(oldLines, newLines []string, oldStart, newStart int) []diffLine {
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

	ops := make([]diffLine, 0, max(len(oldLines), len(newLines)))
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffLine{kind: diffEqual, oldNum: oldStart + i, newNum: newStart + i, text: oldLines[i]})
	}

	midOld := oldLines[prefix:oldEnd]
	midNew := newLines[prefix:newEnd]
	if len(midOld)*len(midNew) > 4_000_000 {
		for i, l := range midOld {
			ops = append(ops, diffLine{kind: diffDelete, oldNum: oldStart + prefix + i, text: l})
		}
		for i, l := range midNew {
			ops = append(ops, diffLine{kind: diffInsert, newNum: newStart + prefix + i, text: l})
		}
	} else {
		ops = append(ops, lcsDiff(midOld, midNew, oldStart+prefix, newStart+prefix)...)
	}

	for i := 0; i < len(oldLines)-oldEnd; i++ {
		ops = append(ops, diffLine{
			kind:   diffEqual,
			oldNum: oldStart + oldEnd + i,
			newNum: newStart + newEnd + i,
			text:   oldLines[oldEnd+i],
		})
	}
	return ops
}

// lcsDiff computes line-level LCS using a single flattened 1D DP slice.
func lcsDiff(a, b []string, oldStart, newStart int) []diffLine {
	m, n := len(a), len(b)
	stride := n + 1
	dp := make([]int, (m+1)*stride)
	for i := m - 1; i >= 0; i-- {
		row := i * stride
		nextRow := (i + 1) * stride
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[row+j] = dp[nextRow+j+1] + 1
			} else if dp[nextRow+j] >= dp[row+j+1] {
				dp[row+j] = dp[nextRow+j]
			} else {
				dp[row+j] = dp[row+j+1]
			}
		}
	}

	out := make([]diffLine, 0, m+n)
	i, j := 0, 0
	for i < m || j < n {
		switch {
		case i < m && j < n && a[i] == b[j]:
			out = append(out, diffLine{kind: diffEqual, oldNum: oldStart + i, newNum: newStart + j, text: a[i]})
			i++
			j++
		case i < m && (j == n || dp[(i+1)*stride+j] >= dp[i*stride+j+1]):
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
		if op.kind == diffDelete || op.kind == diffInsert {
			lo := max(0, i-ctxLines)
			for k := i - 1; k >= lo; k-- {
				if ops[k].kind == diffSeparator {
					break
				}
				keep[k] = true
			}
			keep[i] = true
			hi := min(len(ops)-1, i+ctxLines)
			for k := i + 1; k <= hi; k++ {
				if ops[k].kind == diffSeparator {
					break
				}
				keep[k] = true
			}
		}
	}

	width := len(strconv.Itoa(max(1, maxLineNum)))
	var lines []string
	skipping := false
	seenAny := false

	for i, op := range ops {
		if op.kind == diffSeparator || !keep[i] {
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
