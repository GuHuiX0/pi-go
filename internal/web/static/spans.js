// Presentation helpers shared by the console, inspector and trace surfaces.
export function title(item) {
  if (item.kind === 'tool') {
    const name = item.toolName || 'tool';
    return name[0].toUpperCase() + name.slice(1);
  }
  return { assistant: 'Model', user: 'You', notice: 'Notice', compaction: 'Compaction', bash: 'Shell' }[item.kind] || 'Event';
}

// Model text reads as prose here: drop emphasis, code ticks and block marks.
function plain(text) {
  const sample = text.slice(0, 160).replace(/\*\*|__|`+|^\s*(#{1,6}|>)\s*/gm, '');
  return sample.length > 120 || text.length > 160 ? sample.slice(0, 119).trimEnd() + '…' : sample;
}

export function detail(item) {
  return item.toolCmd || item.toolArg || item.bashCmd || (item.text && plain(item.text)) || item.stopReason || '';
}

// Tools whose argument summary is a file path rather than a command.
const PATH_TOOLS = new Set(['read', 'edit', 'write']);
export function isPathTool(item) {
  return item.kind === 'tool' && PATH_TOOLS.has(item.toolName) && !item.toolCmd;
}

// Keep read ranges in the full description, outside the path that gets elided.
export function toolPath(item) {
  const path = item.toolArg || '';
  return item.toolName === 'read' ? path.replace(/ \((?:offset|limit)=.*\)$/, '') : path;
}

export function phase(item) {
  if (item.bashCancelled || item.span?.status === 'stopped') return 'Stopped';
  if (item.isError || item.bashExitCode || item.span?.status === 'failed') return 'Failed';
  if (item.span?.status === 'queued') return 'Queued';
  if ((item.kind === 'tool' && !item.toolDone) || (item.kind === 'bash' && !item.bashDone)) return 'Tool call';
  return item.streaming ? 'Running' : 'Done';
}

export function endMs(span, now = Date.now()) {
  return span.endOffsetMs ?? Math.max(span.startOffsetMs, now - span.epochMs);
}

export function time(ms) {
  if (!Number.isFinite(ms)) return '—';
  if (ms < 1) return ms === 0 ? '0 ms' : '<1 ms';
  return ms < 1000 ? Math.round(ms) + ' ms' : (ms / 1000).toFixed(2) + ' s';
}

export function duration(item, now) {
  const s = item.span;
  if (!s || s.status === 'queued') return '—';
  return time(Math.max(0, endMs(s, now) - s.startOffsetMs));
}

const paths = {
  assistant: 'M12 2 3 7v10l9 5 9-5V7ZM3 7l9 5 9-5m-9 5v10',
  read: 'M5 3h9l5 5v13H5ZM14 3v6h5M9 13h6m-6 4h4',
  edit: 'm4 16 12-12 4 4-12 12-5 1ZM13 7l4 4M12 21h9',
  bash: 'M4 6l6 6-6 6m9 0h7',
  user: 'M16 7a4 4 0 1 1-8 0 4 4 0 1 1 8 0ZM4 21a8 7 0 0 1 16 0',
  info: 'M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0ZM12 11v5m0-8v.1',
  error: 'M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0ZM12 7v6m0 3v.1',
  tool: 'M8 5 2 12l6 7M16 5l6 7-6 7',
  inspect: 'M3 4h18v16H3ZM15 4v16',
};
export function icon(key) {
  const path = Object.hasOwn(paths, key) ? paths[key] : paths.tool;
  return `<svg class="h-icon" aria-hidden="true" viewBox="0 0 24 24"><path d="${path}"/></svg>`;
}
