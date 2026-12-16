// Structured diff parser and capped incremental DOM diff viewer.
// Supports both standard unified diffs (---/+++/@@) and pi-go numbered compact diffs.

import { escHtml } from './markdown.js';

export const DIFF_INITIAL_MAX_LINES = 250;

const HUNK_RE = /^@@\s+-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s+@@(.*)$/;
const NUMBERED_DIFF_RE = /^([+\- ])\s*(\d+) (.*)$/;

// Scan the source for totals, but never allocate split strings or row objects
// for lines hidden by the preview cap. A zero limit is a stats-only scan.
export function parseDiff(diffText, limit = Infinity) {
  const source = String(diffText || '');
  const rows = [];
  let added = 0;
  let removed = 0;
  let total = 0;
  let inUnifiedHunk = false;
  let oldLine = 0;
  let newLine = 0;

  for (let start = 0, end; start < source.length; start = end + 1) {
    end = source.indexOf('\n', start);
    if (end === -1) end = source.length;
    const prefix = source[start];
    const header = source.startsWith('+++ ', start) || source.startsWith('--- ', start);
    if (!header && prefix === '+') added++;
    if (!header && prefix === '-') removed++;
    if (++total > limit) continue;

    const line = source.slice(start, source[end - 1] === '\r' ? end - 1 : end);
    if (header || line.startsWith('diff --git ') || line.startsWith('index ')) {
      inUnifiedHunk = false;
      rows.push({ kind: 'file', text: line });
      continue;
    }

    const hm = line.match(HUNK_RE);
    if (hm) {
      inUnifiedHunk = true;
      oldLine = Number(hm[1]);
      newLine = Number(hm[2]);
      rows.push({ kind: 'hunk', text: line });
      continue;
    }

    if (!inUnifiedHunk && /^\s*\.\.\.\s*$/.test(line)) {
      rows.push({ kind: 'hunk', text: '···' });
      continue;
    }
    if (inUnifiedHunk && prefix === '\\') {
      rows.push({ kind: 'hunk', text: line });
      continue;
    }

    const sign = prefix === '+' || prefix === '-' ? prefix : ' ';
    const kind = sign === '+' ? 'add' : sign === '-' ? 'del' : 'ctx';
    if (inUnifiedHunk) {
      rows.push({
        kind, sign,
        oldNum: sign === '+' ? '' : String(oldLine++),
        newNum: sign === '-' ? '' : String(newLine++),
        text: prefix === sign ? line.slice(1) : line,
      });
    } else {
      const numbered = line.match(NUMBERED_DIFF_RE);
      const num = numbered ? numbered[2] : '';
      rows.push({
        kind, sign,
        oldNum: sign === '+' ? '' : num,
        newNum: sign === '+' ? num : '',
        text: numbered ? numbered[3] : sign === ' ' ? line : line.slice(1),
      });
    }
  }

  return { rows, added, removed, total };
}

export function countDiffStats(diffText) {
  const { added, removed } = parseDiff(diffText, 0);
  return { added, removed };
}

export function renderDiffRowsHtml(rows, startIdx = 0, endIdx = rows.length) {
  const parts = [];
  for (let i = startIdx; i < endIdx && i < rows.length; i++) {
    const r = rows[i];
    if (r.kind === 'file') {
      parts.push(`<div class="diff-file">${escHtml(r.text)}</div>`);
    } else if (r.kind === 'hunk') {
      parts.push(`<div class="diff-hunk">${escHtml(r.text)}</div>`);
    } else {
      parts.push(
        `<div class="diff-row diff-${r.kind}">` +
        `<span class="diff-ln">${r.oldNum}</span>` +
        `<span class="diff-ln">${r.newNum}</span>` +
        `<span class="diff-sign">${r.sign}</span>` +
        `<span class="diff-code">${escHtml(r.text)}</span>` +
        `</div>`
      );
    }
  }
  return parts.join('');
}

export function mountDiffViewer(container, diffText, maxInitial = DIFF_INITIAL_MAX_LINES) {
  const { rows, total } = parseDiff(diffText, maxInitial);
  container.innerHTML = renderDiffRowsHtml(rows);
  const remaining = total - rows.length;
  if (!remaining) return;

  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'diff-more-btn';
  btn.dataset.diffMore = '1';
  btn.textContent = `Show remaining ${remaining} ${remaining === 1 ? 'line' : 'lines'}`;
  btn.addEventListener('click', () => {
    if (document.activeElement === btn) container.closest('.box-body')?.focus({ preventScroll: true });
    btn.remove();
    container.insertAdjacentHTML('beforeend', renderDiffRowsHtml(parseDiff(diffText).rows, maxInitial));
  });
  container.appendChild(btn);
}
