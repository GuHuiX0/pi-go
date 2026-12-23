// The composer: drafts, images, suggestions, prompt history and sending.
import { el, state, icon, fmtTokens, showToast } from './state.js';
import { get, post } from './api.js';
import { followLatest, scrollPage } from './transcript.js';

let images = [];         // { file, name, url }
let history = [];        // Sent prompts, oldest first.
let recalled = -1;       // Index in history while browsing it.
let unsent = '';         // What Down returns to after the newest prompt.
let submitting = false;

// Text, controls and hints all follow the draft and the run.
export function syncComposer() {
  const { running, runningPrompt } = state.runState;
  const text = el.composer.value;
  const verb = !running ? 'Send' : runningPrompt ? 'Steer' : 'Queue';
  el.composer.placeholder = !running ? 'Ask anything, / for commands, @ for files, ! for shell'
    : runningPrompt ? 'Steer this run…' : 'Queue a follow-up…';
  el.sendLabel.textContent = running ? verb : '';
  el.sendBtn.title = verb + ' (Enter)';
  el.sendBtn.ariaLabel = verb;
  el.sendBtn.disabled = !(text.trim() || images.length) || !ready();

  // A shell command has no model or thinking effort. Say where its output goes.
  const shell = !images.length && text.trimStart().startsWith('!');
  el.composerCard.classList.toggle('shell', shell);
  el.shellMode.hidden = !shell;
  el.shellMode.textContent = text.trimStart().startsWith('!!')
    ? 'Shell command, output stays here' : 'Shell command, output goes to the model';
}

function ready() {
  return state.connected && state.stats && !state.switching && !state.stopping && !submitting;
}

const sizesItself = CSS.supports('field-sizing', 'content');
function resize() {
  if (sizesItself) return;
  el.composer.style.height = 'auto';
  el.composer.style.height = el.composer.scrollHeight + 'px';
}

function setText(text) {
  el.composer.value = text;
  resize();
  syncComposer();
}

// Text handed back by a rewind or a stopped queue goes ahead of the current draft.
export function prefill(text) {
  if (!text) return;
  closeSuggestions();
  const draft = el.composer.value;
  setText(draft.trim() ? text + '\n' + draft : text);
}

// --- Images ---

const IMAGE_TYPE = /^image\/(png|jpe?g|webp|gif)$/i;
const MIB = 1024 * 1024;

function addImages(files) {
  if (state.switching) return false;
  const count = images.length;
  let total = images.reduce((sum, img) => sum + img.file.size, 0);
  for (const file of files) {
    const problem = !file.size || !IMAGE_TYPE.test(file.type) ? 'Attach a non-empty PNG, JPEG, WebP or GIF image.'
      : file.size > 15 * MIB ? `Skipped ${file.name}: exceeds the 15 MiB limit.`
        : total + file.size > 32 * MIB ? 'Attachments exceed 32 MiB. Remove an image before adding another.' : '';
    if (problem) {
      showToast(problem);
      continue;
    }
    total += file.size;
    const img = { file, name: file.name || `image-${Date.now()}.png`, url: URL.createObjectURL(file) };
    images.push(img);
    el.pendingImgs.append(thumbnail(img));
  }
  if (images.length === count) return false;
  syncComposer();
  el.composer.focus();
  return true;
}

function thumbnail(img) {
  const node = document.createElement('div');
  node.className = 'attachment';
  node.title = img.name;
  const picture = document.createElement('img');
  picture.src = img.url;
  picture.alt = img.name;
  const remove = document.createElement('button');
  remove.type = 'button';
  remove.className = 'icon-btn';
  remove.title = remove.ariaLabel = 'Remove ' + img.name;
  remove.innerHTML = icon('close');
  remove.addEventListener('click', () => {
    const i = images.indexOf(img);
    if (state.switching || i < 0) return;
    release(images.splice(i, 1));
    const next = node.nextElementSibling || node.previousElementSibling;
    node.remove();
    syncComposer();
    (next?.querySelector('button') || el.composer).focus();
  });
  node.append(picture, remove);
  return node;
}

function setImages(next) {
  images = next;
  el.pendingImgs.replaceChildren(...images.map(thumbnail));
}

function release(list) {
  for (const img of list) URL.revokeObjectURL(img.url);
}

// --- Suggestions for /commands, their arguments, and @files ---

let suggestions = null; // { items, start, end, selected } while the list is open.
let lookup = null;      // { end, timer, request } while a file search is pending.

const caretAt = (pos) => el.composer.selectionStart === pos && el.composer.selectionEnd === pos;

export function closeSuggestions() {
  if (lookup) {
    clearTimeout(lookup.timer);
    lookup.request?.abort();
    lookup = null;
  }
  if (!suggestions) return;
  suggestions = null;
  el.composer.removeAttribute('aria-activedescendant');
  el.acMenu.hidden = true;
  el.acMenu.replaceChildren();
}

function highlight(index) {
  const rows = el.acMenu.children;
  if (suggestions.selected !== undefined) rows[suggestions.selected].ariaSelected = 'false';
  suggestions.selected = index;
  rows[index].ariaSelected = 'true';
  rows[index].scrollIntoView({ block: 'nearest' });
  el.composer.setAttribute('aria-activedescendant', rows[index].id);
}

function suggest(items, start, end) {
  if (!items.length) return;
  suggestions = { items, start, end };
  el.acMenu.replaceChildren(...items.map(({ label, hint, note }, i) => {
    const row = document.createElement('div');
    row.id = 'suggestion-' + i;
    row.role = 'option';
    row.ariaSelected = 'false';
    for (const [text, name] of [[label, 'label'], [hint, 'hint'], [note, 'note']]) {
      if (!text) continue;
      const part = document.createElement('span');
      part.className = name;
      part.textContent = text;
      row.append(part);
    }
    row.addEventListener('click', () => accept(i));
    return row;
  }));
  el.acMenu.hidden = false;
  el.acMenu.scrollTop = 0;
  highlight(0);
}

function accept(index = suggestions.selected) {
  const { items, start, end } = suggestions;
  const { insert, space } = items[index];
  if (caretAt(end)) {
    const gap = space && !/\s/.test(el.composer.value.charAt(end)) ? ' ' : '';
    el.composer.setRangeText(insert + gap, start, end, 'end');
    resize();
    syncComposer();
  }
  closeSuggestions();
}

function updateSuggestions() {
  closeSuggestions();
  const end = el.composer.selectionStart;
  if (!caretAt(end)) return;
  const before = el.composer.value.slice(0, end);

  const command = before.match(/^\/(\S*)$/);
  if (command) {
    const typed = command[1].toLowerCase();
    return suggest(state.commands.filter((c) => c.name.startsWith(typed)).map((c) => ({
      label: '/' + c.name,
      hint: (c.usage || '').split(' ').slice(1).join(' '),
      note: c.description,
      insert: '/' + c.name,
      space: Boolean(c.hasArgs),
    })), 0, end);
  }
  const argument = before.match(/^\/(model|thinking)\s+(\S*)$/i);
  if (argument) {
    const typed = argument[2].toLowerCase();
    const choices = argument[1].toLowerCase() === 'model'
      ? state.models.filter((m) => m.id.toLowerCase().includes(typed)).map((m) => ({
        label: m.id,
        note: [m.description, m.contextWindow && fmtTokens(m.contextWindow)].filter(Boolean).join(', '),
        insert: m.id,
      }))
      : state.thinkingLevels.filter((l) => l.startsWith(typed)).map((l) => ({ label: l, insert: l }));
    return suggest(choices, end - argument[2].length, end);
  }

  // A paste can be several MiB. Only the current line can hold an open mention.
  if (!before.includes('@')) return;
  const mention = before.slice(before.lastIndexOf('\n') + 1).match(/(?:^|\s)@("[^"]*|[^"\s]*)$/);
  if (!mention) return;
  const start = end - mention[1].length - 1;
  const pending = lookup = { end };
  pending.timer = setTimeout(async () => {
    pending.request = new AbortController();
    try {
      const { files } = await get('/api/files?q=' + encodeURIComponent(mention[1].replace(/^"/, '')), pending.request.signal);
      if (lookup !== pending || !caretAt(end)) return;
      suggest((files || []).map((path) => {
        const split = path.lastIndexOf('/', path.length - 2) + 1;
        return {
          label: path.slice(split),
          note: path.slice(0, split),
          insert: /\s/.test(path) ? `@"${path}"` : '@' + path,
          space: true,
        };
      }), start, end);
    } catch (_) {
      // A failed lookup must not interrupt typing.
    } finally {
      if (lookup === pending) lookup = null;
    }
  }, 70);
}

// --- Prompt history ---

// After a reload, the prompts come from the transcript.
function prompts() {
  if (!history.length) {
    history = [...state.items.values()].map(({ item: { kind, text, bashCmd, bashExcluded } }) => (
      kind === 'user' ? text : kind === 'bash' && (bashExcluded ? '!!' : '!') + bashCmd)).filter(Boolean);
  }
  return history;
}

// Up starts at an empty caret edge, so it never steals line navigation.
function recall(e) {
  const { value, selectionStart } = el.composer;
  if (e.key === 'ArrowUp') {
    const singleLine = recalled >= 0 && caretAt(value.length) && !value.includes('\n');
    if (!(caretAt(0) || singleLine) || !prompts().length) return;
    if (recalled < 0) unsent = value;
    recalled = recalled < 0 ? history.length - 1 : Math.max(0, recalled - 1);
  } else {
    if (recalled < 0 || selectionStart !== value.length) return;
    recalled = recalled < history.length - 1 ? recalled + 1 : -1;
  }
  e.preventDefault();
  setText(recalled < 0 ? unsent : history[recalled]);
}

// --- Drafts, one per session and tab ---

const drafts = new Map(); // session id -> { text, images, history }

export function saveDraft() {
  if (!state.sid || state.switching) return;
  const text = el.composer.value;
  if (text || images.length || history.length || submitting) drafts.set(state.sid, { text, images, history });
  else drafts.delete(state.sid);
}

export function loadDraft(id, restored = '') {
  closeSuggestions();
  const draft = drafts.get(id);
  drafts.delete(id);
  setImages(draft?.images || []);
  history = draft?.history || [];
  recalled = -1;
  setText([restored, draft?.text].filter(Boolean).join('\n'));
}

export function discardDraft(id) {
  release(drafts.get(id)?.images || []);
  drafts.delete(id);
}

export function draftPreview(id) {
  const draft = drafts.get(id);
  return draft?.text.trim().slice(0, 80) || (draft?.images.length ? 'Image' : '');
}

// --- Sending ---

// Resolves to whether the server accepted the input.
export async function submit(text, attached = []) {
  let body = { text };
  if (attached.length) {
    body = new FormData();
    body.append('text', text);
    for (const img of attached) body.append('images', img.file, img.name);
  }
  try {
    const { status } = await post('/api/input', body);
    return status !== 'busy' && status !== 'full';
  } catch (err) {
    showToast(err.message);
    return false;
  }
}

async function send() {
  const raw = el.composer.value, text = raw.trim(), attached = images;
  if (!ready() || !(text || attached.length)) return;
  const sid = state.sid, sent = prompts();
  const fresh = text && sent.at(-1) !== text;
  if (fresh) sent.push(text);
  if (sent.length > 100) sent.shift();
  submitting = true;
  recalled = -1;
  closeSuggestions();
  setImages([]);
  setText('');
  // Submit first. Following the tail can reconnect, which holds back later writes.
  const sending = submit(text, attached);
  followLatest();
  const accepted = await sending;
  submitting = false;
  if (!accepted && fresh) sent.splice(sent.lastIndexOf(text), 1); // It is a draft again.
  if (accepted) {
    release(attached);
  } else if (sid === state.sid && !state.switching) {
    // Keep anything typed since, with the caret where it was.
    closeSuggestions();
    if (!el.composer.value) el.composer.value = raw;
    else if (raw) el.composer.setRangeText(raw + '\n', 0, 0, 'preserve');
    setImages([...attached, ...images]);
    resize();
  } else {
    const draft = drafts.get(sid) || { text: '', images: [], history: sent };
    draft.text = [raw, draft.text].filter(Boolean).join('\n');
    draft.images = [...attached, ...draft.images];
    drafts.set(sid, draft);
  }
  syncComposer();
}

function onKeydown(e) {
  // Safari can clear isComposing before the IME confirmation key reaches us.
  if (e.isComposing || e.keyCode === 229 || e.defaultPrevented) return;
  if (e.key === 'Escape' && (suggestions || lookup)) {
    e.preventDefault();
    closeSuggestions();
    return;
  }
  const plain = !(e.shiftKey || e.altKey || e.ctrlKey || e.metaKey);
  if (suggestions && !caretAt(suggestions.end)) closeSuggestions();
  if (suggestions && plain) {
    const { items, selected, start, end } = suggestions;
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      highlight((selected + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length);
      return;
    }
    // Enter sends a command that is already complete.
    const complete = items[selected].insert === el.composer.value.slice(start, end);
    if (e.key === 'Tab' || (e.key === 'Enter' && !complete)) {
      e.preventDefault();
      if (!e.repeat) accept();
      return;
    }
  }
  if (e.key === 'Enter' && !e.shiftKey) {
    e.preventDefault();
    if (!e.repeat) send();
  } else if (plain && ['PageUp', 'PageDown'].includes(e.key) && el.composer.scrollHeight <= el.composer.clientHeight) {
    e.preventDefault();
    scrollPage(e.key === 'PageUp' ? -1 : 1);
  } else if (plain && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
    recall(e);
  }
}

export function initComposer() {
  el.composer.addEventListener('keydown', onKeydown);
  el.composer.addEventListener('blur', closeSuggestions);
  el.composer.addEventListener('compositionstart', closeSuggestions);
  el.composer.addEventListener('selectionchange', () => {
    const open = suggestions || lookup;
    if (open && !caretAt(open.end)) closeSuggestions();
  });
  el.composer.addEventListener('input', (e) => {
    resize();
    syncComposer();
    if (!e.isComposing) updateSuggestions();
  });
  el.acMenu.addEventListener('mousedown', (e) => e.preventDefault()); // Keep focus in the text.
  el.sendBtn.addEventListener('click', () => {
    el.composer.focus();
    send();
  });

  el.attachBtn.addEventListener('click', () => el.filePicker.click());
  el.filePicker.addEventListener('change', () => {
    addImages(el.filePicker.files);
    el.filePicker.value = '';
  });
  el.composer.addEventListener('paste', (e) => {
    const files = [...e.clipboardData.files].filter((file) => file.type.startsWith('image/'));
    if (files.length && addImages(files)) e.preventDefault();
  });
  // Take a drop anywhere. The browser would otherwise leave the page to open the file.
  for (const type of ['dragover', 'dragleave', 'drop']) {
    document.addEventListener(type, (e) => {
      if (!e.dataTransfer.types.includes('Files')) return;
      e.preventDefault();
      const blocked = Boolean(document.querySelector('dialog[open]'));
      const leaving = type === 'dragleave' && !e.relatedTarget;
      el.composerCard.classList.toggle('drop', !blocked && type !== 'drop' && !leaving);
      if (type === 'drop' && !blocked) addImages(e.dataTransfer.files);
    });
  }
}
