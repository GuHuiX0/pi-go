// The dependency graph of one run: drawing, zooming and panning.
import { el } from './state.js';
import { detail, duration, isPathTool, phase, title, toolPath } from './spans.js';

const { dag: svg, graphDetail: caption } = el;
const NS = 'http://www.w3.org/2000/svg';
const W = 192, H = 52, X = W + 20, Y = H + 32, CHARS = 26;
let camera, plane, bounds, dragging, spaceDown = false, frame = 0;
const nodes = new Map();

function shape(type, parent, attrs, text) {
  const node = document.createElementNS(NS, type);
  for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, v);
  if (text !== undefined) node.textContent = text;
  parent.append(node);
  return node;
}

// Spans come in scheduling order. An absent predecessor (e.g. an earlier
// history window) is deliberately left disconnected.
export function positions(items) {
  const seen = new Map(), rows = [];
  for (const item of items) {
    const parents = (item.span.dependsOn || []).map((id) => seen.get(id)).filter(Boolean);
    const depth = parents.reduce((rank, p) => Math.max(rank, p.depth + 1), 0);
    const node = { item, parents, depth, y: depth * Y };
    (rows[depth] ??= []).push(node);
    seen.set(item.span.spanId, node);
  }
  for (const row of rows) row.forEach((node, i) => { node.x = (i - (row.length - 1) / 2) * X; });
  return rows;
}

function paint() {
  if (!plane || !camera) return;
  const { x, y, k } = camera;
  plane.setAttribute('transform', `translate(${Math.round(svg.clientWidth / 2 + x)} ${Math.round(y)}) scale(${k})`);
  el.zoomValue.textContent = Math.round(k * 100) + '%';
}

function schedule() {
  if (!frame) frame = requestAnimationFrame(() => { frame = 0; paint(); });
}

function scale(k, x = svg.clientWidth / 2, y = svg.clientHeight / 2) {
  const next = Math.max(0.05, Math.min(3, k));
  const ratio = next / camera.k;
  x -= svg.clientWidth / 2;
  Object.assign(camera, { x: x + (camera.x - x) * ratio, y: y + (camera.y - y) * ratio, k: next });
  schedule();
}

function fitted() {
  return Math.max(0.01, Math.min(1, (svg.clientWidth - 40) / bounds.width, (svg.clientHeight - 76) / bounds.height));
}

// Pan only when a node is out of view, or behind the caption and the buttons.
export function showNode(g) {
  if (!camera) return;
  paint();
  const node = g.getBoundingClientRect(), rect = svg.getBoundingClientRect();
  const bottom = rect.bottom - Math.max(48, caption.offsetHeight + 16);
  if (node.x >= rect.x && node.right <= rect.right && node.y >= rect.y && node.bottom <= bottom) return;
  camera.x += rect.x + rect.width / 2 - node.x - node.width / 2;
  camera.y += (rect.y + bottom) / 2 - node.y - node.height / 2;
  schedule();
}

// Open at reading size. Only an explicit Fit should shrink the labels.
function resetZoom(selected) {
  const node = [...nodes.values()].find((n) => n.id === selected) || nodes.values().next().value;
  if (!node) return;
  const y = Math.min(20, (svg.clientHeight - H - 48) / 2 - node.y);
  Object.assign(camera, { x: -node.x, y, k: 1, fresh: false });
}

function control(action) {
  if (!camera) return;
  if (action === 'fit' || action === 'reset') {
    if (action === 'reset') resetZoom(svg.querySelector('[aria-pressed="true"]')?.dataset.target);
    else Object.assign(camera, { x: 0, y: 20, k: fitted(), fresh: false });
    schedule();
  } else {
    scale(camera.k * (action === 'in' ? 1.2 : 1 / 1.2));
  }
}

function updateNode(item) {
  const node = nodes.get(item.span.spanId);
  const status = phase(item), summary = detail(item);
  if (node.status === status && node.summary === summary && node.id === item.id) return;
  const label = title(item), elapsed = duration(item);
  Object.assign(node, { status, summary, id: item.id });
  node.g.dataset.target = item.id;
  node.g.dataset.phase = status;
  node.g.classList.toggle('bare', !summary);
  node.g.setAttribute('aria-label', [label, summary, status, elapsed].filter(Boolean).join(', '));
  node.title.textContent = summary;
  node.latency.textContent = elapsed;
  // SVG text has no ellipsis. A path shows the end of its file name.
  const file = isPathTool(item) && toolPath(item).split(/[\\/]/).pop();
  node.caption.textContent = file ? (file.length > CHARS ? '…' + file.slice(1 - CHARS) : file)
    : summary.length > CHARS ? summary.slice(0, CHARS - 1).trimEnd() + '…' : summary;
}

export function drawGraph(items, view, selected) {
  camera = view;
  // The unpinned "Latest" choice can move to a new run while Trace is open.
  if (camera.run !== items[0].span.runId) {
    camera.run = items[0].span.runId;
    camera.fresh = true;
  }
  // The scheduler never changes the predecessors of an existing span.
  // Keep geometry, DOM focus and pointer capture across status updates.
  if (nodes.size === items.length && items.every((item) => nodes.has(item.span.spanId))) {
    items.forEach(updateNode);
    if (camera.fresh) resetZoom(selected);
    paint();
    return;
  }
  caption.hidden = true;
  nodes.clear();
  const rows = positions(items);
  bounds = { width: Math.max(...rows.map((row) => row.length)) * X - 20, height: rows.length * Y - 32 };
  svg.replaceChildren();
  plane = shape('g', svg, {});
  for (const row of rows) {
    for (const { x, y, item, parents } of row) {
      for (const p of parents) {
        const middle = y - 16;
        shape('path', plane, {
          d: `M${p.x} ${p.y + H} C${p.x} ${middle + 8} ${x} ${middle - 8} ${x} ${y}`,
          'vector-effect': 'non-scaling-stroke',
        });
      }
      const g = shape('g', plane, {
        transform: `translate(${x - W / 2} ${y})`, role: 'button', tabindex: '-1',
      });
      const tooltip = shape('title', g, {});
      shape('rect', g, { x: .5, y: .5, width: W - 1, height: H - 1, rx: 5, 'vector-effect': 'non-scaling-stroke' });
      shape('text', g, { x: 12, y: 20, class: 'name' }, title(item).slice(0, 13));
      nodes.set(item.span.spanId, {
        g, x, y, title: tooltip,
        latency: shape('text', g, { x: W - 12, y: 20, 'text-anchor': 'end', class: 'latency' }),
        caption: shape('text', g, { x: 12, y: 38 }),
      });
      updateNode(item);
    }
  }
  if (camera.fresh) resetZoom(selected);
  paint();
}

export function initGraph() {
  new ResizeObserver(schedule).observe(svg);
  document.querySelectorAll('[data-zoom]').forEach((b) => { b.onclick = () => control(b.dataset.zoom); });
  document.addEventListener('keydown', (e) => {
    if (e.code !== 'Space' || e.isComposing || !svg.matches(':hover') ||
        (e.target !== document.body && !svg.contains(e.target))) return;
    spaceDown = true;
    e.preventDefault();
  }, true);
  window.addEventListener('keyup', (e) => { if (e.code === 'Space') spaceDown = false; });
  window.addEventListener('blur', () => { spaceDown = false; });
  svg.addEventListener('wheel', (e) => {
    if (!camera) return;
    e.preventDefault();
    const rect = svg.getBoundingClientRect();
    if (e.ctrlKey || e.metaKey) scale(camera.k * Math.exp(-e.deltaY / 260), e.clientX - rect.left, e.clientY - rect.top);
    else {
      camera.x -= e.deltaX;
      camera.y -= e.deltaY;
      schedule();
    }
  }, { passive: false });
  svg.addEventListener('pointerdown', (e) => {
    if (e.button || (!spaceDown && e.target.closest('[data-target]')) || !camera) return;
    svg.focus({ preventScroll: true });
    svg.setPointerCapture(e.pointerId);
    dragging = { id: e.pointerId, x: e.clientX - camera.x, y: e.clientY - camera.y };
  });
  svg.addEventListener('pointermove', (e) => {
    if (dragging?.id !== e.pointerId) return;
    camera.x = e.clientX - dragging.x;
    camera.y = e.clientY - dragging.y;
    schedule();
  });
  svg.addEventListener('lostpointercapture', () => { dragging = null; });
  svg.addEventListener('keydown', (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    if (['+', '=', '-', '0'].includes(e.key)) {
      e.preventDefault();
      control(e.key === '0' ? 'fit' : e.key === '-' ? 'out' : 'in');
    }
  });
  // SVG titles supply hover text. Keep keyboard details outside the zoomed plane.
  svg.addEventListener('focusout', () => { caption.hidden = true; });
  svg.addEventListener('focusin', (e) => {
    // Moving a node while it is being pressed would lose the click.
    if (e.target === svg || !e.target.matches(':focus-visible')) return;
    caption.textContent = e.target.getAttribute('aria-label');
    caption.hidden = false;
    showNode(e.target);
  });
}
