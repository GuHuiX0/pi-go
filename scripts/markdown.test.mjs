// Run with node --test scripts/markdown.test.mjs (Node 22.7+).
import test from 'node:test';
import assert from 'node:assert/strict';
import { renderMarkdown, flushIncrementalMarkdown } from '../internal/web/static/markdown.js';

test('code with a language, info string and indentation gets highlighting, fold and copy controls', () => {
  const html = renderMarkdown('  ```go file=demo.go\nfunc F() bool { return 1 < 2 }\n  ```');
  assert.match(html, /hljs-keyword">func/);
  assert.match(html, /&lt;/);
  assert.match(html, /data-fold aria-expanded="true"/);
  assert.match(html, /data-copy/);
  assert.match(renderMarkdown('~~~py\ndef add(x): return x+1\n~~~'), /hljs-keyword">def/);
});

test('unknown languages stay readable, and literal code never becomes math', () => {
  const html = renderMarkdown('`$z$`\n```my-dsl\n<x>$y$</x>\n```');
  assert.doesNotMatch(html, /<math/);
  assert.match(html, /<code>&lt;x&gt;\$y\$&lt;\/x&gt;<\/code>/);
  assert.match(html, /class="inline">\$z\$/);
});

test('inline and block math coexist with Markdown, escaped dollars and currency', () => {
  const html = renderMarkdown('**$x^2$** and \\(y\\), \\$3, $10 or $20\n$$\n\\frac{1}{2}\n$$\n\\[\\sqrt{2}\\]');
  assert.equal(html.match(/<math /g).length, 4);
  assert.equal(html.match(/display="block"/g).length, 2);
  assert.match(html, /<mfrac>/);
  assert.match(html, /<msqrt>/);
  assert.match(html, /<strong><span class="katex">/);
  assert.match(html, /\$3, \$10 or \$20/);
  assert.match(renderMarkdown('```math\nx^2\n```'), /<msup>/);
  assert.equal(renderMarkdown('$\\invalidCommand{<x>}$'), '<p>$\\invalidCommand{&lt;x&gt;}$</p>');
});

test('partial math with a blank line is committed only after the closing delimiter', () => {
  const refs = {
    committedOffset: 0,
    mdBlocks: { html: '', insertAdjacentHTML(_, html) { this.html += html; } },
    mdTail: { innerHTML: '' },
  };
  const item = { text: 'Intro\n\n\\[\nx\n\n', streaming: true };
  flushIncrementalMarkdown(item, refs);
  assert.equal(refs.mdBlocks.html, '<p>Intro</p>');
  item.text += '+y\n\\]\n\nDone';
  flushIncrementalMarkdown(item, refs);
  item.streaming = false;
  flushIncrementalMarkdown(item, refs);
  assert.equal(refs.mdBlocks.html, renderMarkdown(item.text));
  assert.match(refs.mdBlocks.html, /<math /);
  assert.equal(refs.mdTail.innerHTML, '');
});
