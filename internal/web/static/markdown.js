// Markdown and fenced-code incremental streaming helpers.

// Keep both optional libraries off the startup path. On their first use, show
// escaped source immediately, then upgrade only the placeholders still mounted.
// Later renders are synchronous and don't need placeholders or DOM scans.
function renderer(load, selector, enhance) {
  let library, loading;
  function start() {
    return loading ??= load().then(({ default: module }) => {
      library = module;
      if (typeof document !== 'undefined') {
        const nodes = document.querySelectorAll(selector);
        for (const node of nodes) node.outerHTML = enhance(node);
        if (nodes.length) document.dispatchEvent(new Event('markdown-upgraded'));
      }
    });
  }
  return {
    start,
    get value() {
      if (!loading) start().catch(() => {}); // Plain source remains usable offline.
      return library;
    },
  };
}

const syntax = renderer(() => import('./highlight.min.js'), '[data-highlight]',
  (node) => highlight(node.textContent, node.dataset.highlight));
const math = renderer(() => import('./katex.min.js'), '[data-math]', (node) => {
  const raw = node.textContent;
  const n = Number(node.dataset.math); // Delimiter length, zero for a math fence.
  return renderMath(n ? raw.slice(n, -n) : raw, node.hasAttribute('data-display'), raw);
});

// Non-DOM consumers need finished HTML since it cannot be upgraded in place.
if (typeof document === 'undefined') await Promise.all([syntax.start(), math.start()]);

export function escHtml(s) {
  return String(s ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');
}

// Replaces [label](https://...) markdown links while supporting balanced parentheses inside URLs
// (e.g. Wikipedia links like Go_(programming_language)) without eating trailing prose parens.
function replaceMarkdownLinks(s) {
  let out = '';
  let i = 0;
  while (i < s.length) {
    const lb = s.indexOf('[', i);
    if (lb === -1) {
      out += s.slice(i);
      break;
    }
    const rb = s.indexOf(']', lb + 1);
    if (rb === -1 || s[rb + 1] !== '(') {
      out += s.slice(i, lb + 1);
      i = lb + 1;
      continue;
    }
    const urlStart = rb + 2;
    const prefix = s.slice(urlStart, urlStart + 8);
    if (!prefix.startsWith('https://') && !prefix.startsWith('http://')) {
      out += s.slice(i, lb + 1);
      i = lb + 1;
      continue;
    }
    let j = urlStart;
    let depth = 0;
    let valid = false;
    while (j < s.length) {
      const ch = s[j];
      if (ch === '\x00' || ch === ' ' || ch === '\t' || ch === '\n') break;
      if (ch === '(') {
        depth++;
      } else if (ch === ')') {
        if (depth === 0) {
          valid = true;
          break;
        }
        depth--;
      }
      j++;
    }
    if (!valid || j === urlStart) {
      out += s.slice(i, lb + 1);
      i = lb + 1;
      continue;
    }
    const label = s.slice(lb + 1, rb);
    const url = s.slice(urlStart, j);
    out += s.slice(i, lb);
    out += `<a href="${url}" target="_blank" rel="noopener noreferrer">${label}</a>`;
    i = j + 1;
  }
  return out;
}

// MathML keeps the layout native and works under the existing self-only CSP.
function renderMath(source, display, fallback) {
  if (!source.trim() || source.length > 16384) return escHtml(fallback);
  const katex = math.value;
  if (!katex) {
    const n = (fallback.length - source.length) / 2;
    return `<span class="katex" data-math="${n}"${display ? ' data-display' : ''}>${escHtml(fallback)}</span>`;
  }
  try {
    return katex.renderToString(source, {
      output: 'mathml', displayMode: display, trust: false, throwOnError: true,
      strict: 'ignore', maxExpand: 500, maxSize: 20,
    });
  } catch {
    return escHtml(fallback);
  }
}

// Match literals first. Math and code must never pass through emphasis/link
// processing, nor can they be substituted into an href. Leave prices intact.
const INLINE = /`([^`]+)`|\\\$|\\\((.+?)\\\)|\\\[(.+?)\\\]|\$\$(.+?)\$\$|\$(?![\s$])((?:\\.|[^\\$\n])+?)(?<!\s)\$(?![\d$])/g;

export function renderInlineMd(raw) {
  const spans = [];
  const marked = String(raw ?? '').replace(/\x00/g, '\uFFFD').replace(INLINE,
    (whole, code, parens, brackets, dollars, single) => {
      if (whole === '\\$') return '$';
      const html = code !== undefined
        ? `<code class="inline">${escHtml(code)}</code>`
        : renderMath(parens ?? brackets ?? dollars ?? single, !!(brackets || dollars), whole);
      return `\x00C${spans.push(html) - 1}\x00`;
    });
  let s = replaceMarkdownLinks(escHtml(marked));
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/(^|[^*])\*([^*\n]+)\*/g, '$1<em>$2</em>');
  return s.replace(/\x00C(\d+)\x00/g, (_, i) => spans[Number(i)]);
}

// Display blocks may span paragraphs. Keep them together during streaming.
function displayEnd(line) {
  const trimmed = line.trimStart();
  const end = trimmed.startsWith('$$') ? '$$' : trimmed.startsWith('\\[') ? '\\]' : '';
  return end && !trimmed.includes(end, 2) ? end : '';
}

function highlight(code, lang) {
  if (!code || code.length > (lang ? 96 * 1024 : 8192) || /^(?:plain|plaintext|text|txt)$/i.test(lang)) {
    return escHtml(code);
  }
  const hljs = syntax.value;
  if (!hljs) return `<span data-highlight="${escHtml(lang)}">${escHtml(code)}</span>`;
  const language = lang.toLowerCase();
  try {
    if (!language) {
      return hljs.highlightAuto(code, ['go', 'python', 'javascript', 'bash', 'json', 'sql', 'rust']).value;
    }
    if (hljs.getLanguage(language)) {
      return hljs.highlight(code, { language, ignoreIllegals: true }).value;
    }
  } catch {
    // A language grammar failure must not prevent loading the transcript.
  }
  return escHtml(code);
}

function codeBlock(code, lang) {
  if (lang === 'math' && code) {
    return `<div class="math-block">${renderMath(code, true, code)}</div>`;
  }
  return `<div class="code-wrap"><div class="code-head">` +
    `<button type="button" class="code-fold" data-fold aria-expanded="true" title="Toggle code">${escHtml(lang || 'text')}</button>` +
    `<button type="button" class="copy-btn" data-copy>Copy</button></div>` +
    `<pre><code>${highlight(code, lang)}</code></pre></div>`;
}

export function matchOpenFence(line) {
  const m = line.match(/^[ \t]*(`{3,}|~{3,})[ \t]*([^\s`]*)/);
  if (!m || line.includes('`', m[0].length)) return null;
  return { marker: m[1][0], len: m[1].length, lang: m[2] };
}

export function isClosingFence(line, fenceLen, marker = '`') {
  const trimmed = line.trim();
  return trimmed.length >= fenceLen && trimmed[0] === marker && /^(`+|~+)$/.test(trimmed);
}

export function isPotentialFencePrefix(partial) {
  return partial.length > 0 && /^[ \t]*(`+|~+)[ \t]*$/.test(partial);
}

const LIST_ITEM_RE = /^([ \t]*)([-*]|\d+\.)\s+(.*)$/;
const HEADING_RE = /^(#{1,4})\s+(.+)$/;

function listIndentWidth(ws) {
  let n = 0;
  for (let i = 0; i < ws.length; i++) {
    n += ws[i] === '\t' ? 2 : 1;
  }
  return n;
}

function parseListBlock(lines, startIdx) {
  const stack = []; // { indent, tag, liOpen }
  let html = '';
  let i = startIdx;

  while (i < lines.length) {
    const m = lines[i].match(LIST_ITEM_RE);
    if (!m) break;
    const indent = listIndentWidth(m[1]);
    const tag = /^\d+\.$/.test(m[2]) ? 'ol' : 'ul';
    const content = renderInlineMd(m[3]);

    if (stack.length === 0) {
      html += `<${tag}><li>${content}`;
      stack.push({ indent, tag, liOpen: true });
    } else if (indent > stack[stack.length - 1].indent) {
      html += `<${tag}><li>${content}`;
      stack.push({ indent, tag, liOpen: true });
    } else {
      while (stack.length > 1 && indent < stack[stack.length - 1].indent) {
        const top = stack.pop();
        if (top.liOpen) html += '</li>';
        html += `</${top.tag}>`;
      }
      const top = stack[stack.length - 1];
      if (top.tag !== tag) {
        if (top.liOpen) html += '</li>';
        html += `</${top.tag}>`;
        stack.pop();
        html += `<${tag}><li>${content}`;
        stack.push({ indent, tag, liOpen: true });
      } else {
        if (top.liOpen) html += '</li>';
        html += `<li>${content}`;
        top.liOpen = true;
      }
    }
    i++;
  }

  while (stack.length > 0) {
    const top = stack.pop();
    if (top.liOpen) html += '</li>';
    html += `</${top.tag}>`;
  }
  return { html, nextIdx: i };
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
      while (i < lines.length && !isClosingFence(lines[i], fence.len, fence.marker)) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      out.push(codeBlock(codeLines.join('\n'), lang));
      continue;
    }

    const end = displayEnd(line);
    if (end) {
      let j = i + 1;
      while (j < lines.length && !lines[j].trimEnd().endsWith(end) && !matchOpenFence(lines[j])) j++;
      if (j < lines.length && lines[j].trimEnd().endsWith(end)) {
        const raw = lines.slice(i, j + 1).join('\n').trim();
        out.push(`<div class="math-block">${renderMath(raw.slice(2, -2), true, raw)}</div>`);
        i = j + 1;
        continue;
      }
    }

    if (line.trim() === '') { i++; continue; }
    if (/^---+$/.test(line.trim())) { out.push('<hr>'); i++; continue; }

    const h = line.match(HEADING_RE);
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

    if (LIST_ITEM_RE.test(line)) {
      const { html, nextIdx } = parseListBlock(lines, i);
      out.push(html);
      i = nextIdx;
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
      (!para.length || !displayEnd(lines[i])) &&
      !/^---+$/.test(lines[i].trim()) &&
      !HEADING_RE.test(lines[i]) &&
      !/^>\s?/.test(lines[i]) &&
      !LIST_ITEM_RE.test(lines[i]) &&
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
  refs.liveCodeStart = 0;
  refs.liveCodeFenceLen = 0;
  refs.liveCodeLang = refs.liveCodeMarker = null;
  refs.liveCodeRendered = 0;
}

function clearTailTimer(refs) {
  if (refs.tailTimer) {
    clearTimeout(refs.tailTimer);
    refs.tailTimer = null;
  }
}

function createLiveCodeNode(refs, fence, codeStart) {
  clearTailTimer(refs);
  refs.lastTailText = '';
  refs.mdTail.innerHTML = codeBlock('', fence.lang);
  refs.liveCodeEl = refs.mdTail.querySelector('pre code');
  refs.liveCodeStart = codeStart;
  refs.liveCodeFenceLen = fence.len;
  refs.liveCodeLang = fence.lang;
  refs.liveCodeMarker = fence.marker;
  refs.liveCodeRendered = codeStart;
}

function appendLiveCodeDelta(text, refs, completeLineEnd) {
  const partial = text.slice(completeLineEnd);
  const appendEnd = isPotentialFencePrefix(partial) ? completeLineEnd : text.length;
  if (appendEnd > refs.liveCodeRendered) {
    const delta = text.slice(refs.liveCodeRendered, appendEnd);
    // Coalesce small updates without repeatedly copying an entire long block.
    const last = refs.liveCodeEl.lastChild;
    if (last && last.length < 8192) last.appendData(delta);
    else refs.liveCodeEl.insertAdjacentText('beforeend', delta);
    refs.liveCodeRendered = appendEnd;
  }
}

function promoteLiveCodeNode(text, refs, codeEnd, nextCommittedOffset) {
  // Highlight once on completion, preserving scroll position and fold state.
  const code = text.slice(refs.liveCodeStart, codeEnd);
  if (refs.liveCodeLang === 'math') {
    refs.mdBlocks.insertAdjacentHTML('beforeend', codeBlock(code, refs.liveCodeLang));
  } else {
    refs.liveCodeEl.innerHTML = highlight(code, refs.liveCodeLang);
    refs.mdBlocks.appendChild(refs.mdTail.firstElementChild);
  }
  refs.mdTail.innerHTML = '';
  refs.lastTailText = '';
  refs.committedOffset = nextCommittedOffset;
  resetLiveCode(refs);
}

function flushLiveCode(text, refs, streaming) {
  let pos = refs.scanPos;
  let searchFrom = refs.scannedLength;
  while (pos < text.length) {
    const nl = text.indexOf('\n', searchFrom);
    if (nl === -1 && streaming) break;
    const end = nl === -1 ? text.length : nl;
    const next = nl === -1 ? end : nl + 1;
    if (isClosingFence(text.slice(pos, end), refs.liveCodeFenceLen, refs.liveCodeMarker)) {
      // Exclude the newline immediately before a closing fence.
      const codeEnd = pos > refs.liveCodeStart ? pos - 1 : pos;
      promoteLiveCodeNode(text, refs, codeEnd, next);
      return;
    }
    pos = searchFrom = next;
  }
  if (streaming) {
    refs.scanPos = pos;
    refs.scannedLength = text.length;
    appendLiveCodeDelta(text, refs, pos);
  } else {
    promoteLiveCodeNode(text, refs, text.length, text.length);
  }
}

// Keep completed blocks mounted. Only the current prose tail needs repainting,
// and an open fenced code block streams directly into a persistent <code> node.
export function flushIncrementalMarkdown(item, refs) {
  const text = item.text || '';
  if (refs.liveCodeEl) {
    flushLiveCode(text, refs, item.streaming);
    if (refs.liveCodeEl) return;
  }

  if (!item.streaming) {
    clearTailTimer(refs);
    const rem = text.slice(refs.committedOffset);
    if (rem) {
      refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(rem));
      refs.committedOffset = text.length;
    }
    if (refs.lastTailText) refs.mdTail.innerHTML = '';
    refs.lastTailText = '';
    return;
  }

  // A long unbroken list or table may span hundreds of frames. Resume at the
  // last partial line and only inspect new characters for line endings.
  const baseOffset = refs.committedOffset;
  let pos = Math.max(baseOffset, refs.scanPos || 0);
  let searchFrom = Math.max(pos, refs.scannedLength || 0);
  let mathEnd = refs.mathEnd || '';
  let fence = null;
  let codeStart = 0;

  for (;;) {
    const nl = text.indexOf('\n', searchFrom);
    if (nl === -1) break;
    const line = text.slice(pos, nl);
    if (fence) {
      if (isClosingFence(line, fence.len, fence.marker)) {
        refs.committedOffset = nl + 1;
        fence = null;
      }
    } else {
      const open = matchOpenFence(line);
      if (open) {
        mathEnd = '';
        fence = open;
        codeStart = nl + 1;
        refs.committedOffset = pos;
      } else if (mathEnd) {
        if (line.trimEnd().endsWith(mathEnd)) mathEnd = '';
      } else if (!line.trim()) {
        refs.committedOffset = nl + 1;
      } else {
        mathEnd = displayEnd(line);
      }
    }
    pos = searchFrom = nl + 1;
  }
  refs.scanPos = pos;
  refs.scannedLength = text.length;
  refs.mathEnd = mathEnd;

  if (refs.committedOffset > baseOffset) {
    const html = renderMarkdown(text.slice(baseOffset, refs.committedOffset));
    if (html) refs.mdBlocks.insertAdjacentHTML('beforeend', html);
  }

  if (fence) {
    createLiveCodeNode(refs, fence, codeStart);
    appendLiveCodeDelta(text, refs, pos);
    return;
  }

  const tail = text.slice(refs.committedOffset);
  if (tail === (refs.lastTailText || '')) return;
  if (!tail) {
    clearTailTimer(refs);
    refs.lastTailText = '';
    refs.mdTail.innerHTML = '';
    return;
  }
  if (tail.length > 2000) {
    const interval = tail.length > 6000 ? 120 : 80;
    const elapsed = Date.now() - (refs.lastTailPaintAt || 0);
    if (elapsed < interval) {
      if (!refs.tailTimer) {
        refs.tailTimer = setTimeout(() => {
          refs.tailTimer = null;
          flushIncrementalMarkdown(item, refs);
        }, interval - elapsed);
      }
      return;
    }
  }
  clearTailTimer(refs);
  refs.lastTailPaintAt = Date.now();
  refs.lastTailText = tail;
  refs.mdTail.innerHTML = renderMarkdown(tail);
}
