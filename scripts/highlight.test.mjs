import test from 'node:test';
import assert from 'node:assert/strict';
import { renderMarkdown } from '../internal/web/static/markdown.js';

const fence = (lang, code) => renderMarkdown('~~~' + lang + '\n' + code + '\n~~~');

test('shell scripts, prompts and lone calls all get visible tokens', () => {
  assert.match(fence('shell', 'echo hello'), /hljs-built_in">echo/);
  assert.match(fence('shell', '# setup\necho hello'), /hljs-comment"># setup/);
  assert.match(fence('shell', '$ echo hello'), /hljs-meta prompt_">\$ /);
  assert.match(fence('bash', 'git status'), /hljs-built_in">git/);
  assert.match(fence('go', 'fmt.Println(x)'), /hljs-title">Println/);
});

test('template aliases and short unknown code use bundled grammars and escape markup', () => {
  assert.match(fence('vue', '<template>Hello</template>'), /hljs-name">template/);
  assert.match(fence('my-dsl', 'const x = 1;'), /hljs-keyword">const/);
  for (const lang of ['vue', 'go', 'shell', 'my-dsl']) {
    assert.doesNotMatch(fence(lang, '<img src=x onerror=alert(1)>'), /<img/);
  }
});

test('plain text and oversized blocks stay escaped without syntax spans', () => {
  for (const [lang, size] of [['txt', 1], ['plain', 1], ['language-plaintext', 1],
    ['', 8192], ['unknown', 8192], ['js', 96 * 1024]]) {
    const html = fence(lang, 'const x = 1 < 2;' + ' '.repeat(size));
    assert.match(html, /const x = 1 &lt; 2;/);
    assert.doesNotMatch(html, /hljs-/);
  }
});
