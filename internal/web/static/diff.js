// Structured diff parser and capped incremental DOM diff viewer.
// Supports both standard unified diffs (---/+++/@@) and pi-go numbered compact diffs.

import { escHtml } from './markdown.js';

export const DIFF_INITIAL_MAX_LINES = 250;

const HUNK_RE = /^@@\s+-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s+@@(.*)$/;
const NUMBERED_DIFF_RE = /^([+\- ])\s*(\d+) (.*)$/;

export function parseDiff(diffText) {
  if (!diffText) return { rows: [], added: 0, removed: 0 };
  const rawLines = String(diffText).replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n');
  const rows = [];
  let added = 0;
  let removed = 0;
  let inUnifiedHunk = false;
  let oldLine = 0;
  let newLine = 0;

  for (const line of rawLines) {
    if (
      line.startsWith('diff --git ') ||
      line.startsWith('index ') ||
      line.startsWith('--- ') ||
      line.startsWith('+++ ')
    ) {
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

    if (/^\s*\.\.\.\s*$/.test(line)) {
      rows.push({ kind: 'hunk', text: '···' });
      continue;
    }

    if (inUnifiedHunk) {
      if (line.startsWith('+')) {
        added++;
        rows.push({ kind: 'add', oldNum: '', newNum: String(newLine++), sign: '+', text: line.slice(1) });
      } else if (line.startsWith('-')) {
        removed++;
        rows.push({ kind: 'del', oldNum: String(oldLine++), newNum: '', sign: '-', text: line.slice(1) });
      } else if (line.startsWith('\\')) {
        rows.push({ kind: 'hunk', text: line });
      } else {
        const body = line.startsWith(' ') ? line.slice(1) : line;
        rows.push({ kind: 'ctx', oldNum: String(oldLine++), newNum: String(newLine++), sign: ' ', text: body });
      }
      continue;
    }

    const nm = line.match(NUMBERED_DIFF_RE);
    if (nm) {
      const sign = nm[1];
      const num = nm[2];
      const body = nm[3];
      if (sign === '+') {
        added++;
        rows.push({ kind: 'add', oldNum: '', newNum: num, sign: '+', text: body });
      } else if (sign === '-') {
        removed++;
        rows.push({ kind: 'del', oldNum: num, newNum: '', sign: '-', text: body });
      } else {
        rows.push({ kind: 'ctx', oldNum: num, newNum: '', sign: ' ', text: body });
      }
      continue;
    }

    if (line.startsWith('+')) {
      added++;
      rows.push({ kind: 'add', oldNum: '', newNum: '', sign: '+', text: line.slice(1) });
    } else if (line.startsWith('-')) {
      removed++;
      rows.push({ kind: 'del', oldNum: '', newNum: '', sign: '-', text: line.slice(1) });
    } else {
      rows.push({ kind: 'ctx', oldNum: '', newNum: '', sign: ' ', text: line });
    }
  }

  return { rows, added, removed };
}

export function countDiffStats(diffText) {
  if (!diffText) return { added: 0, removed: 0 };
  const rawLines = String(diffText).replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n');
  let added = 0;
  let removed = 0;
  for (const line of rawLines) {
    if (line.startsWith('+++ ') || line.startsWith('--- ') || line.startsWith('@@ ')) continue;
    if (line.startsWith('+')) added++;
    else if (line.startsWith('-')) removed++;
  }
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
  const { rows } = parseDiff(diffText);
  if (rows.length <= maxInitial) {
    container.innerHTML = renderDiffRowsHtml(rows, 0, rows.length);
    return;
  }

  container.innerHTML = renderDiffRowsHtml(rows, 0, maxInitial);
  const remaining = rows.length - maxInitial;
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'diff-more-btn';
  btn.dataset.diffMore = '1';
  btn.textContent = `Show remaining ${remaining} lines`;
  btn.addEventListener('click', () => {
    btn.remove();
    container.insertAdjacentHTML('beforeend', renderDiffRowsHtml(rows, maxInitial, rows.length));
  });
  container.appendChild(btn);
}
