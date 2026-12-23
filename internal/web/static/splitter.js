// Resizable panels. The handle drags, takes arrow keys, and resets on double-click.
import { pref } from './state.js';

const STEP = 16;

// `grow` is 1 when dragging right or down enlarges the panel, and -1 when it
// shrinks it.
export function initSplitter(handle, { name, axis = 'width', initial, min, max, grow }) {
  const key = `${name}-${axis}`, wide = axis === 'width';
  const position = (e) => (wide ? e.clientX : e.clientY);
  let size;

  function resize(next) {
    size = Math.round(Math.min(max, Math.max(min, next)));
    document.documentElement.style.setProperty('--' + key, size + 'px');
    handle.ariaValueNow = String(size);
  }
  const save = () => pref(key, size);

  handle.ariaValueMin = String(min);
  handle.ariaValueMax = String(max);
  resize(Number(pref(key)) || initial);

  handle.addEventListener('pointerdown', (down) => {
    if (down.button) return;
    // Start from the visible size. A small window can hold the panel below its setting.
    const start = wide ? handle.parentElement.offsetWidth : handle.parentElement.offsetHeight;
    handle.setPointerCapture(down.pointerId);
    handle.onpointermove = (move) => resize(start + (position(move) - position(down)) * grow);
  });
  handle.addEventListener('lostpointercapture', () => {
    handle.onpointermove = null;
    save();
  });
  handle.addEventListener('dblclick', () => {
    resize(initial);
    save();
  });
  handle.addEventListener('keydown', (e) => {
    const more = size + STEP * grow, less = size - STEP * grow;
    const next = { ...(wide ? { ArrowRight: more, ArrowLeft: less } : { ArrowDown: more, ArrowUp: less }), Home: min, End: max }[e.key];
    if (next === undefined || e.altKey || e.ctrlKey || e.metaKey) return;
    e.preventDefault();
    resize(next);
    save();
  });
}
