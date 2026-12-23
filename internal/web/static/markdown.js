// Markdown and fenced-code incremental streaming helpers.

// Keep both optional libraries off the startup path. On their first use, show
// escaped source immediately, then upgrade only the placeholders still mounted.
// Later renders are synchronous and don't need placeholders or DOM scans.
function renderer(path, selector, enhance) {
  let library, loading;
  function start() {
    // A rejected dynamic import can stay in the browser's module map. Retry
    // once with a distinct URL, sharing both attempts across all placeholders.
    return loading ??= import(path).catch(() => import(path + '?retry')).then(({ default: module }) => {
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

const syntax = renderer('./highlight.min.js', '[data-highlight]',
  (node) => highlight(node.textContent, node.dataset.highlight));
const math = renderer('./katex.min.js', '[data-math]', (node) => {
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

function renderInlineMd(raw) {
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

const AUTO_LIMIT = 8192;
const AUTO_LANGUAGES = ['go', 'python', 'javascript', 'bash', 'json', 'sql', 'rust'];

function isPlainLanguage(lang) {
  return /^(?:language-)?(?:plain|plaintext|text|txt|none|nohighlight)$/i.test(lang);
}

function highlight(code, lang) {
  let language = lang.toLowerCase().replace(/^language-/, '');
  if (!code || code.length > (language ? 96 * 1024 : AUTO_LIMIT) || isPlainLanguage(lang)) {
    return escHtml(code);
  }
  const hljs = syntax.value;
  if (!hljs) return `<span data-highlight="${escHtml(lang)}">${escHtml(code)}</span>`;
  // Highlight.js treats "shell" as a terminal transcript requiring prompts.
  if (language === 'shell' && !/^[ \t]*[$%>] /m.test(code)) language = 'bash';
  if (/^(?:vue|svelte|astro)$/.test(language)) language = 'xml';
  try {
    if (!hljs.getLanguage(language)) {
      return code.length <= AUTO_LIMIT ? hljs.highlightAuto(code, AUTO_LANGUAGES).value : escHtml(code);
    }
    const { value } = hljs.highlight(code, { language, ignoreIllegals: true });
    // Some grammars leave a lone command or method call entirely unmarked.
    // Only decorate short, already-escaped output that has no HTML tags.
    if (code.length > AUTO_LIMIT || value.includes('<')) return value;
    if (/^(?:bash|sh|zsh)$/.test(language)) {
      return value.replace(/^([ \t]*)([A-Za-z_][\w.-]*)/gm, '$1<span class="hljs-built_in">$2</span>');
    }
    return value.replace(/\b([a-zA-Z_]\w*)(?=\()/g, '<span class="hljs-title">$1</span>');
  } catch {
    // A language grammar failure must not prevent loading the transcript.
  }
  return escHtml(code);
}

// Markup for every line of a file, or null without a grammar for it. A token that
// spans lines, such as a block comment, is closed and reopened at each break.
export async function highlightLines(code, lang) {
  if (code.length > 96 * 1024) return null;
  try {
    await syntax.start();
    if (!syntax.value.getLanguage(lang)) return null;
    const { value } = syntax.value.highlight(code, { language: lang, ignoreIllegals: true });
    const open = [];
    return value.split('\n').map((line) => {
      const reopened = open.join('');
      for (const [tag] of line.matchAll(/<\/?span[^>]*>/g)) {
        if (tag[1] === '/') open.pop();
        else open.push(tag);
      }
      return reopened + line + '</span>'.repeat(open.length);
    });
  } catch {
    return null;
  }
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

function matchOpenFence(line) {
  const m = line.match(/^[ \t]*(`{3,}|~{3,})[ \t]*([^\s`]*)/);
  if (m) {
    if (m[1][0] === '`' && line.includes('`', m[0].length)) return null;
    return { marker: m[1][0], len: m[1].length, lang: m[2] };
  }
  // Models sometimes omit the newline after a short introduction. Accept
  // only a trailing fence and optional language, never an inline code span.
  if ((!line.includes('```') && !line.includes('~~~')) || LIST_ITEM_RE.test(line)) return null;
  const intro = line.match(/^([^`~>]+[:：])[ \t]*(`{3,}|~{3,})[ \t]*([\w.+#-]*)[ \t]*$/);
  return intro && { marker: intro[2][0], len: intro[2].length, lang: intro[3], intro: intro[1] };
}

function isClosingFence(line, fenceLen, marker = '`') {
  const trimmed = line.trim();
  return trimmed.length >= fenceLen && trimmed[0] === marker && /^(`+|~+)$/.test(trimmed);
}

function isPotentialFencePrefix(partial) {
  return partial.length > 0 && /^[ \t]*(`+|~+)[ \t]*$/.test(partial);
}

const LIST_ITEM_RE = /^([ \t]*)([-*+]|\d+[.)])[ \t]+(.*)$/;
const QUOTE_RE = /^ {0,3}>[ \t]?/;
const INDENT_RE = /^(?: {4}| {0,3}\t)/;

function listFence(item) {
  if (!item) return null;
  const fence = matchOpenFence(item[3]);
  if (fence) fence.listIndent = item[0].length - item[3].length;
  return fence;
}

function fenceIntro(fence) {
  return fence.intro ? `<p>${renderInlineMd(fence.intro)}</p>` : '';
}

function readFence(lines, i, fence) {
  const body = [];
  const indent = fence.listIndent || 0;
  for (i++; i < lines.length; i++) {
    const line = lines[i];
    if (isClosingFence(line, fence.len, fence.marker)) {
      i++;
      break;
    }
    if (indent && LIST_ITEM_RE.test(line) && line.search(/\S/) < indent) break;
    body.push(indent ? line.slice(Math.min(indent, line.match(/^[ \t]*/)[0].length)) : line);
  }
  return { html: fenceIntro(fence) + codeBlock(body.join('\n'), fence.lang), nextIdx: i };
}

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
    const tag = /^\d/.test(m[2]) ? 'ol' : 'ul';
    const fence = listFence(m);
    const block = fence && readFence(lines, i, fence);
    const content = block ? block.html : renderInlineMd(m[3]);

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
    i = block ? block.nextIdx : i + 1;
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
  return renderBlocks(lines, 0);
}

function renderBlocks(lines, depth) {
  const out = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    const fence = matchOpenFence(line);
    if (fence) {
      const block = readFence(lines, i, fence);
      out.push(block.html);
      i = block.nextIdx;
      continue;
    }

    // Indentation can start a block but cannot interrupt a paragraph.
    if (line.trim() && INDENT_RE.test(line) && !LIST_ITEM_RE.test(line)) {
      const body = [];
      while (i < lines.length && (!lines[i].trim() || INDENT_RE.test(lines[i]))) {
        body.push(lines[i++].replace(INDENT_RE, ''));
      }
      while (body.length && !body.at(-1).trim()) body.pop();
      out.push(codeBlock(body.join('\n'), ''));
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

    if (QUOTE_RE.test(line)) {
      const bq = [];
      while (i < lines.length && QUOTE_RE.test(lines[i])) {
        bq.push(lines[i++].replace(QUOTE_RE, ''));
      }
      // Bound recursive parsing even for an untrusted, deeply nested quote.
      const contents = depth < 12 ? renderBlocks(bq, depth + 1) : bq.map(renderInlineMd).join('<br>');
      out.push(`<blockquote>${contents}</blockquote>`);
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
      !QUOTE_RE.test(lines[i]) &&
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
  if (fence.intro) refs.mdBlocks.insertAdjacentHTML('beforeend', fenceIntro(fence));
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

    // Coalesce previews and bound re-tokenization during long streams.
    // Text still appears immediately, even before the highlighter loads.
    const lang = refs.liveCodeLang;
    if (!refs.tailTimer && lang !== 'math' && !isPlainLanguage(lang) &&
        appendEnd - refs.liveCodeStart <= AUTO_LIMIT) {
      refs.tailTimer = setTimeout(() => {
        refs.tailTimer = null;
        const el = refs.liveCodeEl;
        if (el?.isConnected && refs.liveCodeRendered - refs.liveCodeStart <= AUTO_LIMIT) {
          el.innerHTML = highlight(el.textContent, lang);
        }
      }, 120);
    }
  }
}

function promoteLiveCodeNode(text, refs, codeEnd, nextCommittedOffset) {
  clearTailTimer(refs);
  // Finish the whole block, preserving scroll position and fold state.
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
  let nested = refs.listFence;
  let indented = refs.indentedCode;
  let fence = null;
  let codeStart = 0;

  for (;;) {
    const nl = text.indexOf('\n', searchFrom);
    if (nl === -1) break;
    const line = text.slice(pos, nl);
    if (indented && line.trim() && !INDENT_RE.test(line)) indented = false;
    if (nested && LIST_ITEM_RE.test(line) && line.search(/\S/) < nested.listIndent) nested = null;
    if (fence) {
      if (isClosingFence(line, fence.len, fence.marker)) {
        refs.committedOffset = nl + 1;
        fence = null;
      }
    } else if (nested) {
      // The closing marker belongs to the list. Never promote it to a new
      // top-level fence, even if it arrives in a different network chunk.
      if (isClosingFence(line, nested.len, nested.marker)) nested = null;
    } else if (!indented) {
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
        const list = LIST_ITEM_RE.exec(line);
        nested = listFence(list);
        // Interior blank lines are part of an indented code block.
        indented = !list && pos === refs.committedOffset && INDENT_RE.test(line);
        if (!indented) mathEnd = displayEnd(line);
      }
    }
    pos = searchFrom = nl + 1;
  }
  refs.scanPos = pos;
  refs.scannedLength = text.length;
  refs.mathEnd = mathEnd;
  refs.listFence = nested;
  refs.indentedCode = indented;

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
