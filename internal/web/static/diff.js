// Parse and show diffs: standard unified ones and pi's compact numbered format.
import { escHtml, highlightLines } from './markdown.js';

const HUNK = /^@@\s+-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s+@@/;
const NUMBERED = /^([+\- ])\s*(\d+) (.*)$/;

// Count every line, but build rows only up to the limit. Zero just counts.
// Each row has one number: the old line for a deletion, the new one otherwise.
function parseDiff(source, limit = Infinity) {
  const rows = [];
  let added = 0, removed = 0, total = 0;
  let unified = false, oldLine = 0, newLine = 0;

  for (let start = 0, end; start < source.length; start = end + 1) {
    end = source.indexOf('\n', start);
    if (end === -1) end = source.length;
    const prefix = source[start];
    const header = source.startsWith('+++ ', start) || source.startsWith('--- ', start);
    // Context keeps its old number in the compact format. This shift makes it new.
    const shift = added - removed;
    if (!header && prefix === '+') added++;
    if (!header && prefix === '-') removed++;
    if (++total > limit) continue;

    const line = source.slice(start, source[end - 1] === '\r' ? end - 1 : end);
    if (header || line.startsWith('diff --git ') || line.startsWith('index ')) {
      unified = false;
      rows.push({ kind: 'file', text: line });
      continue;
    }
    const hunk = line.match(HUNK);
    if (hunk) {
      unified = true;
      oldLine = Number(hunk[1]);
      newLine = Number(hunk[2]);
      rows.push({ kind: 'gap', text: line });
      continue;
    }
    if (unified ? prefix === '\\' : /^\s*\.\.\.\s*$/.test(line)) {
      rows.push({ kind: 'gap', text: unified ? line : '' });
      continue;
    }

    const kind = prefix === '+' ? 'add' : prefix === '-' ? 'del' : 'ctx';
    if (unified) {
      const number = kind === 'del' ? oldLine : newLine;
      if (kind !== 'add') oldLine++;
      if (kind !== 'del') newLine++;
      rows.push({ kind, number, text: '+- '.includes(prefix) ? line.slice(1) : line });
    } else {
      const [, , number, text] = line.match(NUMBERED) || [];
      rows.push({
        kind,
        number: number === undefined ? '' : Number(number) + (kind === 'ctx' ? shift : 0),
        text: text ?? (kind === 'ctx' ? line : line.slice(1)),
      });
    }
  }
  return { rows, added, removed, total };
}

export function countDiffStats(source) {
  const { added, removed } = parseDiff(source, 0);
  return { added, removed };
}

export function moreButton(label, reveal) {
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'more';
  button.dataset.more = '';
  button.textContent = label;
  button.addEventListener('click', () => {
    // Focus stays in place when the button that had it goes away.
    if (document.activeElement === button) button.closest('[tabindex]')?.focus({ preventScroll: true });
    button.remove();
    reveal();
  });
  return button;
}

export const moreLines = (count) => `Show ${count.toLocaleString('en-US')} more ${count === 1 ? 'line' : 'lines'}`;

const isCode = (row) => row.kind !== 'file' && row.kind !== 'gap';

function render(rows) {
  const root = document.createElement('div');
  root.className = 'diff-rows';
  const widest = rows.reduce((max, row) => Math.max(max, row.number || 0), 0);
  root.style.setProperty('--digits', String(widest).length);
  // The sign is generated in CSS, so a selection copies only code.
  root.innerHTML = rows.map((row) => isCode(row)
    ? `<div class="diff-row ${row.kind}"><span class="diff-number">${row.number}</span><span class="diff-code">${escHtml(row.text)}</span></div>`
    : `<div class="diff-row ${row.kind}">${escHtml(row.text)}</div>`).join('');
  return root;
}

// Highlight each side of the change as a whole, so strings and comments that
// span lines keep their colour. The text is already on screen by then.
async function colour(root, rows, language) {
  for (const side of ['del', 'add']) {
    const lines = rows.map((row, i) => ({ ...row, i })).filter((row) => row.kind === 'ctx' || row.kind === side);
    const markup = await highlightLines(lines.map((row) => row.text).join('\n'), language);
    if (!markup || !root.isConnected) return;
    lines.forEach(({ kind, i }, n) => {
      if (kind === side || side === 'add') root.children[i].lastChild.innerHTML = markup[n];
    });
  }
  document.dispatchEvent(new Event('markdown-upgraded'));
}

const FIRST = 20, SLACK = 6;

// Show the start of a long diff. A box that scrolls inside the transcript would
// catch the wheel, so the rest unfolds in place.
export function mountDiff(parent, source, path = '', limit = FIRST) {
  const language = path.match(/\.(\w+)(?::\d+)?$/)?.[1];
  const show = (max) => {
    const { rows, total } = parseDiff(source, max);
    const root = render(rows);
    if (language) colour(root, rows, language);
    return { root, hidden: total - rows.length };
  };
  const { total } = parseDiff(source, 0);
  const { root, hidden } = show(total > limit + SLACK ? limit : Infinity);
  parent.append(root);
  if (hidden) parent.append(moreButton(moreLines(hidden), () => root.replaceWith(show(Infinity).root)));
}
