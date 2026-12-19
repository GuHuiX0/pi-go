import { title, phase, duration, detail, isPathTool } from './spans.js';

const svg = document.getElementById('dag');
const zoom = document.getElementById('zoomValue');
const NS = 'http://www.w3.org/2000/svg';
const W = 184, H = 50, X = W + 20, Y = H + 32;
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
  zoom.textContent = Math.round(k * 100) + '%';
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

function control(action) {
  if (!camera) return;
  if (action === 'fit' || action === 'reset') {
    Object.assign(camera, { x: 0, y: 20, k: action === 'reset' ? 1 : fitted(), fit: false });
    schedule();
  } else {
    scale(camera.k * (action === 'in' ? 1.2 : 1 / 1.2));
  }
}

function updateNode(item) {
  const node = nodes.get(item.span.spanId);
  const status = phase(item);
  const summary = detail(item).replace(/\s+/g, ' ').trim() || status;
  if (node.status === status && node.summary === summary && node.id === item.id) return;
  const label = title(item), elapsed = duration(item);
  Object.assign(node, { status, summary, id: item.id });
  node.g.dataset.target = item.id;
  node.g.dataset.phase = status;
  node.g.setAttribute('aria-label', [label, summary, status, elapsed].join(', '));
  node.title.textContent = label + ' · ' + summary;
  node.latency.textContent = elapsed;
  // A path shows its file name, elided from the start.
  const file = isPathTool(item) && item.toolArg?.replace(/ \((offset|limit)=.*\)$/, '').split(/[\\/]/).pop();
  node.caption.textContent = file ? (file.length > 22 ? '…' + file.slice(-21) : file)
    : summary.length > 22 ? summary.slice(0, 21) + '…' : summary;
}

export function drawGraph(items, view) {
  camera = view;
  // The scheduler never changes the predecessors of an existing span.
  // Keep geometry, DOM focus and pointer capture across status updates.
  if (nodes.size === items.length && items.every((item) => nodes.has(item.span.spanId))) {
    items.forEach(updateNode);
    paint();
    return;
  }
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
      shape('text', g, { x: 12, y: 20, class: 'op' }, title(item).slice(0, 13));
      nodes.set(item.span.spanId, {
        g, title: tooltip,
        latency: shape('text', g, { x: W - 12, y: 20, 'text-anchor': 'end', class: 'latency' }),
        caption: shape('text', g, { x: 12, y: 38 }),
      });
      updateNode(item);
    }
  }
  if (camera.fit && svg.clientWidth) Object.assign(camera, { x: 0, y: 20, k: fitted(), fit: false });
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
  svg.addEventListener('focusin', (e) => {
    if (e.target === svg || !camera) return;
    const node = e.target.getBoundingClientRect(), rect = svg.getBoundingClientRect();
    if (node.x < rect.x || node.right > rect.right || node.y < rect.y || node.bottom > rect.bottom - 48) {
      camera.x += rect.x + rect.width / 2 - node.x - node.width / 2;
      camera.y += rect.y + rect.height / 2 - node.y - node.height / 2;
      schedule();
    }
  });
}
