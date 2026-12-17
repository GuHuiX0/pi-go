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

function streamRefs() {
  return {
    committedOffset: 0,
    mdBlocks: { html: '', insertAdjacentHTML(_, html) { this.html += html; } },
    mdTail: { innerHTML: '' },
  };
}

test('partial math with a blank line is committed only after the closing delimiter', () => {
  const refs = streamRefs();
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

test('a heading split just after its space remains parseable while streaming', () => {
  const refs = streamRefs();
  const item = { text: '## ', streaming: true };
  flushIncrementalMarkdown(item, refs);
  assert.equal(refs.mdTail.innerHTML, '<p>## </p>');
  item.text += 'Changes\n\n- one\n- two\n';
  flushIncrementalMarkdown(item, refs);
  assert.equal(refs.mdBlocks.html, '<h2>Changes</h2>');
  assert.equal(refs.mdTail.innerHTML, '<ul><li>one</li><li>two</li></ul>');
  item.text += '- three\n\nOther text\n\n```go\nfunc f() {}\n```\n';
  flushIncrementalMarkdown(item, refs);
  assert.equal(refs.mdBlocks.html, renderMarkdown(item.text));
  assert.equal(refs.mdTail.innerHTML, '');
});

test('a partial closing fence stays hidden and the live code is promoted at EOF', () => {
  const refs = streamRefs();
  const code = {
    insertAdjacentText(_, text) {
      this.lastChild = { data: text, get length() { return this.data.length; }, appendData(s) { this.data += s; } };
    },
  };
  refs.mdTail.querySelector = () => code;
  refs.mdTail.firstElementChild = code;
  refs.mdBlocks.appendChild = (node) => { refs.mdBlocks.promoted = node; };
  const item = { text: '~~~text\n1 <', streaming: true };
  flushIncrementalMarkdown(item, refs);
  item.text += ' 2\n~';
  flushIncrementalMarkdown(item, refs);
  item.text += '~~';
  flushIncrementalMarkdown(item, refs);
  assert.equal(code.lastChild.data, '1 < 2\n');
  item.streaming = false;
  flushIncrementalMarkdown(item, refs);
  assert.equal(refs.mdBlocks.promoted, code);
  assert.equal(code.innerHTML, '1 &lt; 2');
  assert.equal(refs.mdTail.innerHTML, '');
  assert.equal(refs.committedOffset, item.text.length);
});

test('the browser upgrades escaped code and math independently, once per library', async (t) => {
  const code = { textContent: 'func f() bool { return 1 < 2 }', dataset: { highlight: 'go' } };
  const math = { textContent: '$x^2$', dataset: { math: '1' }, hasAttribute: () => false };
  const scans = [];
  const upgrades = [];
  globalThis.document = {
    dispatchEvent(e) { upgrades.push(e.type); },
    querySelectorAll(selector) {
      scans.push(selector);
      return [selector === '[data-highlight]' ? code : math];
    },
  };
  t.after(() => { delete globalThis.document; });
  const { renderMarkdown: render } = await import('../internal/web/static/markdown.js?browser');
  const fence = '```go\n' + code.textContent + '\n```';
  assert.match(render('Normal text\n```text\n<tag>\n```'), /<code>&lt;tag&gt;<\/code>/);
  await new Promise(setImmediate);
  assert.deepEqual(scans, []);
  assert.match(render(fence), /data-highlight="go">func f\(\) bool { return 1 &lt; 2 }/);
  await new Promise(setImmediate);
  assert.deepEqual(scans, ['[data-highlight]']);
  assert.match(code.outerHTML, /hljs-keyword">func/);
  assert.match(render(math.textContent), /data-math="1">\$x\^2\$/);
  await new Promise(setImmediate);
  assert.match(math.outerHTML, /<msup>/);
  assert.equal(render(fence + '\n$x^2$'), renderMarkdown(fence + '\n$x^2$'));
  assert.deepEqual(scans, ['[data-highlight]', '[data-math]']);
  assert.deepEqual(upgrades, ['markdown-upgraded', 'markdown-upgraded']);
});

test('quote and list markers stay outside the code and preserve following prose', () => {
  const quote = renderMarkdown('  > ~~~go\n  > func f() {}\n  > ~~~\nDone');
  assert.match(quote, /^<blockquote><div class="code-wrap">/);
  assert.match(quote, /hljs-keyword">func/);
  assert.ok(quote.endsWith('</blockquote><p>Done</p>'));

  const list = renderMarkdown('1. ```text\n   x < y\n     nested\n   ```\n2. Done');
  assert.ok(list.startsWith('<ol><li><div class="code-wrap">'));
  assert.ok(list.includes('<code>x &lt; y\n  nested</code>'));
  assert.ok(list.endsWith('</li><li>Done</li></ol>'));
});

test('indented code preserves internal blanks and leaves ordinary paragraphs alone', () => {
  const html = renderMarkdown('Example\n\n    func f() {\n\n\t  return\n    }\n\nAfter');
  assert.equal(html.match(/class="code-wrap"/g).length, 1);
  assert.match(html, /hljs-keyword">func/);
  assert.ok(html.replace(/<[^>]+>/g, '').includes('func f() {\n\n  return\n}'));
  assert.ok(html.endsWith('<p>After</p>'));
  assert.equal(renderMarkdown('a\n    b'), '<p>a<br>    b</p>');
});

test('streamed container blocks match a saved response across split delimiters', () => {
  for (const text of [
    '- ```go\n  func f() {\n\n    return\n  }\n  ```\n\nDone',
    '> ~~~js\n> const n = 1;\n> ~~~\n\nDone',
    'Example\n\n    func f() {\n\n      return\n    }\n\nDone',
  ]) {
    const expected = renderMarkdown(text);
    for (const width of [1, 2, 5, 17]) {
      const refs = streamRefs();
      const item = { text: '', streaming: true };
      for (let pos = 0; pos < text.length; pos += width) {
        item.text += text.slice(pos, pos + width);
        flushIncrementalMarkdown(item, refs);
      }
      item.streaming = false;
      flushIncrementalMarkdown(item, refs);
      assert.equal(refs.mdBlocks.html, expected);
      assert.equal(refs.mdTail.innerHTML, '');
    }
  }
});

test('a fence following a colon keeps its introduction and subsequent prose', () => {
  for (const intro of ['Here it is: ', '示例：']) {
    const html = renderMarkdown(intro + '```js\nconst x = 1;\n```\nNext');
    assert.ok(html.startsWith('<p>' + intro.trim() + '</p><div class="code-wrap">'));
    assert.match(html, /hljs-keyword">const/);
    assert.ok(html.endsWith('<p>Next</p>'));
  }
  assert.doesNotMatch(renderMarkdown('Use: ```literal```'), /code-wrap/);
});
