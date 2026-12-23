// How an event reads in the console, timeline, graph and inspector.
import { fmtElapsed, fmtTokens } from './state.js';

export function title(item) {
  if (item.kind === 'tool') {
    const name = item.toolName || 'tool';
    return name[0].toUpperCase() + name.slice(1);
  }
  return { assistant: 'Model', user: 'You', bash: 'Shell', compaction: 'Compacted', notice: 'Notice' }[item.kind] || 'Event';
}

// These tools name a file. Every other argument is a command or JSON.
const PATH_TOOLS = new Set(['read', 'edit', 'write']);
export function isPathTool(item) {
  return item.kind === 'tool' && PATH_TOOLS.has(item.toolName) && !item.toolCmd;
}

// "app.go (offset=190, limit=60)" reads as app.go:190.
export function toolPath(item) {
  const [, path, range] = (item.toolArg || '').match(/^(.*?)(?: \(((?:offset|limit)=.*)\))?$/s);
  const line = range?.match(/offset=(\d+)/)?.[1];
  return line ? path + ':' + line : path;
}

// One line of prose: no emphasis, code ticks or block marks.
function plain(text) {
  return text.slice(0, 400).replace(/\*\*|__|`+|^\s*(?:#{1,6}|>)\s*/gm, '').replace(/\s+/g, ' ').trim();
}

// The model opens each section of a thought with a bold line. Show the newest
// while it streams, then all of them.
export function thoughtTitle({ thought, streaming }) {
  const titles = [...thought.matchAll(/^\*\*(.+?)\*\*[ \t]*$/gm)].map((match) => match[1]);
  return (streaming ? titles.at(-1) : titles.join(' · ')) || plain(thought);
}

export function detail(item) {
  if (isPathTool(item)) return toolPath(item);
  const command = item.toolCmd || item.toolArg || item.bashCmd;
  if (command) return command.slice(0, 400).replace(/\s+/g, ' ').trim();
  if (item.kind === 'compaction') return fmtTokens(item.compactBefore) + ' tokens';
  if (item.text) return plain(item.text);
  return item.thought ? thoughtTitle(item) : '';
}

export function phase(item) {
  const status = item.span?.status;
  if (item.bashCancelled || status === 'stopped') return 'Stopped';
  if (item.isError || item.bashExitCode || status === 'failed') return 'Failed';
  if (status === 'queued') return 'Queued';
  const running = { tool: !item.toolDone, bash: !item.bashDone, assistant: item.streaming }[item.kind];
  return running ? 'Running' : 'Done';
}

export function endMs(span, now = Date.now()) {
  return span.endOffsetMs ?? Math.max(span.startOffsetMs, now - span.epochMs);
}

// 9 ms, 4.21 s, 12.3 s, 1m 23s
export function time(ms) {
  if (!Number.isFinite(ms)) return '';
  if (ms < 1) return ms ? '<1 ms' : '0 ms';
  if (ms < 1000) return Math.round(ms) + ' ms';
  if (ms < 60_000) return (ms / 1000).toFixed(ms < 10_000 ? 2 : 1) + ' s';
  return fmtElapsed(ms);
}

export function duration({ span }, now) {
  return !span || span.status === 'queued' ? '' : time(Math.max(0, endMs(span, now) - span.startOffsetMs));
}

// Sessions saved before spans existed kept each duration in the tool's summary,
// as 9ms or 1m23s.
export const DURATION = /^(?:[\d.]+(?:ns|µs|us|ms|s|m|h))+$/;
const UNITS = { h: 3_600_000, m: 60_000, s: 1000, ms: 1, µs: 1e-3, us: 1e-3, ns: 1e-6 };
export function finalTime(item) {
  if (item.span) return item.span.endOffsetMs == null ? '' : duration(item);
  const saved = item.toolMeta?.split(' · ').find((part) => DURATION.test(part));
  return saved ? time([...saved.matchAll(/([\d.]+)([a-zµ]+)/g)].reduce((sum, [, n, unit]) => sum + n * UNITS[unit], 0)) : '';
}
