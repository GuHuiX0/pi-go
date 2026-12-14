// Pure Markdown, fenced-code incremental streaming, and diff rendering helpers.
// Zero top-level DOM references so this module can be unit-tested directly in Node.

export function escHtml(s) {
  return String(s ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');
}

export function renderInlineMd(raw) {
  let s = escHtml(raw);
  const codeSpans = [];
  s = s.replace(/`([^`]+)`/g, (_, code) => {
    const idx = codeSpans.push(`<code class="inline">${code}</code>`) - 1;
    return `\x00C${idx}\x00`;
  });
  s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/(^|[^*])\*([^*\n]+)\*/g, '$1<em>$2</em>');
  s = s.replace(/\x00C(\d+)\x00/g, (_, i) => codeSpans[Number(i)]);
  return s;
}

export function matchOpenFence(line) {
  const m = line.match(/^(`{3,})([^\s`]*)\s*$/);
  if (!m) return null;
  return { len: m[1].length, lang: m[2] || 'text' };
}

export function isClosingFence(line, fenceLen) {
  const trimmed = line.replace(/\s+$/, '');
  if (trimmed.length < fenceLen) return false;
  for (let i = 0; i < trimmed.length; i++) {
    if (trimmed.charCodeAt(i) !== 96) return false;
  }
  return true;
}

export function isPotentialFencePrefix(partial) {
  return partial.length > 0 && /^`+$/.test(partial);
}

export function renderMarkdown(text) {
  if (!text) return '';
  const lines = String(text).replace(/\r\n/g, '\n').split('\n');
  const out = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    const fence = matchOpenFence(line);
    if (fence) {
      const lang = fence.lang;
      const codeLines = [];
      i++;
      while (i < lines.length && !isClosingFence(lines[i], fence.len)) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      out.push(
        `<div class="code-wrap"><div class="code-head"><span>${escHtml(lang)}</span>` +
        `<button type="button" class="copy-btn" data-copy>Copy</button></div>` +
        `<pre><code>${escHtml(codeLines.join('\n'))}</code></pre></div>`
      );
      continue;
    }

    if (line.trim() === '') { i++; continue; }
    if (/^---+$/.test(line.trim())) { out.push('<hr>'); i++; continue; }

    const h = line.match(/^(#{1,4})\s+(.+)$/);
    if (h) {
      out.push(`<h${h[1].length}>${renderInlineMd(h[2])}</h${h[1].length}>`);
      i++;
      continue;
    }

    if (/^>\s?/.test(line)) {
      const bq = [];
      while (i < lines.length && /^>\s?/.test(lines[i])) {
        bq.push(renderInlineMd(lines[i].replace(/^>\s?/, '')));
        i++;
      }
      out.push(`<blockquote>${bq.join('<br>')}</blockquote>`);
      continue;
    }

    if (/^\s*[-*]\s+/.test(line)) {
      const lis = [];
      while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) {
        lis.push(`<li>${renderInlineMd(lines[i].replace(/^\s*[-*]\s+/, ''))}</li>`);
        i++;
      }
      out.push(`<ul>${lis.join('')}</ul>`);
      continue;
    }

    if (/^\s*\d+\.\s+/.test(line)) {
      const lis = [];
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
        lis.push(`<li>${renderInlineMd(lines[i].replace(/^\s*\d+\.\s+/, ''))}</li>`);
        i++;
      }
      out.push(`<ol>${lis.join('')}</ol>`);
      continue;
    }

    if (/^\s*\|.+\|\s*$/.test(line) && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1])) {
      const splitRow = (r) => r.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map((c) => renderInlineMd(c.trim()));
      const headers = splitRow(line);
      i += 2;
      const rows = [];
      while (i < lines.length && /^\s*\|.+\|\s*$/.test(lines[i])) {
        rows.push(splitRow(lines[i]));
        i++;
      }
      const thead = `<thead><tr>${headers.map((hCell) => `<th>${hCell}</th>`).join('')}</tr></thead>`;
      const tbody = `<tbody>${rows.map((r) => `<tr>${r.map((c) => `<td>${c}</td>`).join('')}</tr>`).join('')}</tbody>`;
      out.push(`<div class="table-wrap"><table>${thead}${tbody}</table></div>`);
      continue;
    }

    const para = [];
    while (
      i < lines.length &&
      lines[i].trim() !== '' &&
      !matchOpenFence(lines[i]) &&
      !/^---+$/.test(lines[i].trim()) &&
      !/^#{1,4}\s+/.test(lines[i]) &&
      !/^>\s?/.test(lines[i]) &&
      !/^\s*[-*]\s+/.test(lines[i]) &&
      !/^\s*\d+\.\s+/.test(lines[i]) &&
      !(/^\s*\|.+\|\s*$/.test(lines[i]) && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1]))
    ) {
      para.push(renderInlineMd(lines[i]));
      i++;
    }
    out.push(`<p>${para.join('<br>')}</p>`);
  }
  return out.join('');
}

function resetLiveCode(refs) {
  refs.liveCodeEl = null;
  refs.liveCodeFenceLen = 0;
  refs.liveCodeScanPos = 0;
  refs.liveCodeRendered = 0;
}

function createLiveCodeNode(refs, lang, fenceLen, scanPos, codeStart) {
  refs.mdTail.innerHTML =
    `<div class="code-wrap"><div class="code-head"><span>${escHtml(lang)}</span>` +
    `<button type="button" class="copy-btn" data-copy>Copy</button></div>` +
    `<pre><code></code></pre></div>`;
  refs.liveCodeEl = refs.mdTail.querySelector('pre code');
  refs.liveCodeFenceLen = fenceLen;
  refs.liveCodeScanPos = scanPos;
  refs.liveCodeRendered = codeStart;
}

function appendLiveCodeDelta(text, refs, completeLineEnd) {
  const partial = text.slice(completeLineEnd);
  const appendEnd = isPotentialFencePrefix(partial) ? completeLineEnd : text.length;
  if (appendEnd > refs.liveCodeRendered) {
    refs.liveCodeEl.insertAdjacentText('beforeend', text.slice(refs.liveCodeRendered, appendEnd));
    refs.liveCodeRendered = appendEnd;
  }
}

// Scans only the uncommitted suffix of a streaming assistant message:
// - Commits completed fenced blocks and blank-line-delimited blocks into mdBlocks in O(1) amortized time.
// - Streams open fenced code blocks directly into a persistent <code> node without rebuilding DOM or losing selection.
export function flushIncrementalMarkdown(item, refs) {
  const text = item.text || '';
  if (!item.streaming) {
    resetLiveCode(refs);
    const rem = text.slice(refs.committedOffset);
    if (rem) {
      refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(rem));
      refs.committedOffset = text.length;
    }
    if (refs.mdTail.innerHTML !== '') refs.mdTail.innerHTML = '';
    return;
  }

  // Fast path: currently streaming inside an open fenced code block.
  if (refs.liveCodeEl) {
    let scanPos = refs.liveCodeScanPos;
    let closedAt = -1;
    while (scanPos < text.length) {
      const nl = text.indexOf('\n', scanPos);
      if (nl === -1) break;
      const line = text.slice(scanPos, nl);
      const nextPos = nl + 1;
      if (isClosingFence(line, refs.liveCodeFenceLen)) {
        closedAt = nextPos;
        break;
      }
      scanPos = nextPos;
    }
    if (closedAt === -1) {
      refs.liveCodeScanPos = scanPos;
      appendLiveCodeDelta(text, refs, scanPos);
      return;
    }
    const chunk = text.slice(refs.committedOffset, closedAt);
    refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(chunk));
    refs.committedOffset = closedAt;
    refs.mdTail.innerHTML = '';
    resetLiveCode(refs);
  }

  const baseOffset = refs.committedOffset;
  const slice = text.slice(baseOffset);
  let pos = 0;
  let blockStart = 0;
  let hasContent = false;
  let inFence = false;
  let fenceLen = 0;
  let fenceLang = 'text';
  let fenceCodeAbsStart = 0;
  let committedDelta = 0;

  while (pos < slice.length) {
    const nl = slice.indexOf('\n', pos);
    if (nl === -1) break;
    const line = slice.slice(pos, nl);
    const nextPos = nl + 1;

    if (!inFence) {
      const open = matchOpenFence(line);
      if (open) {
        if (hasContent && pos > blockStart) {
          const pre = slice.slice(blockStart, pos);
          refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(pre));
        }
        committedDelta = pos;
        blockStart = pos;
        hasContent = false;
        inFence = true;
        fenceLen = open.len;
        fenceLang = open.lang;
        fenceCodeAbsStart = baseOffset + nextPos;
      } else if (line.trim() === '') {
        if (hasContent) {
          const chunk = slice.slice(blockStart, pos);
          refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(chunk));
          committedDelta = nextPos;
          blockStart = nextPos;
          hasContent = false;
        } else {
          committedDelta = nextPos;
          blockStart = nextPos;
        }
      } else {
        hasContent = true;
      }
    } else if (isClosingFence(line, fenceLen)) {
      const chunk = slice.slice(blockStart, nextPos);
      refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(chunk));
      committedDelta = nextPos;
      blockStart = nextPos;
      inFence = false;
      fenceLen = 0;
      hasContent = false;
    }
    pos = nextPos;
  }

  if (committedDelta > 0) {
    refs.committedOffset = baseOffset + committedDelta;
  }

  if (inFence) {
    createLiveCodeNode(refs, fenceLang, fenceLen, baseOffset + pos, fenceCodeAbsStart);
    appendLiveCodeDelta(text, refs, baseOffset + pos);
    return;
  }

  const tail = text.slice(refs.committedOffset);
  refs.mdTail.innerHTML = tail ? renderMarkdown(tail) : '';
}

export function renderDiffHtml(diff) {
  return String(diff).replace(/\n$/, '').split('\n').map((line) => {
    let cls = 'diff-ctx';
    if (line.startsWith('+')) cls = 'diff-add';
    else if (line.startsWith('-')) cls = 'diff-del';
    return `<div class="diff-line ${cls}">${escHtml(line)}</div>`;
  }).join('');
}
