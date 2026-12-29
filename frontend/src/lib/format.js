// @ts-check
import { fmtNum } from './i18n.svelte.js';

const KB = 1024;
const MB = 1024 * 1024;
const GB = 1024 * 1024 * 1024;

/**
 * Format a byte count into a human-readable size string.
 * @param {number | null | undefined} bytes
 * @param {{ minUnit?: 'KB' | 'MB', zero?: string }} [options]
 * @returns {string}
 */
export function formatBytes(bytes, { minUnit = 'MB', zero = '' } = {}) {
  const b = Number(bytes) || 0;
  if (b <= 0) return zero;
  if (b >= GB) return `${fmtNum(b / GB, 1)} GB`;
  if (minUnit === 'KB') {
    if (b >= MB) return `${(b / MB).toFixed(1)} MB`;
    return `${Math.max(1, Math.round(b / KB))} KB`;
  }
  return `${Math.max(1, Math.round(b / MB))} MB`;
}

/**
 * Format a duration in minutes as e.g. "45m", "2h", or "1h 30m".
 * @param {number | null | undefined} mins
 * @returns {string}
 */
export function formatRuntime(mins) {
  const m = Number(mins) || 0;
  if (m <= 0) return '';
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  const rem = m % 60;
  return rem > 0 ? `${h}h ${rem}m` : `${h}h`;
}

/**
 * Trigger a browser file download for text or a Blob.
 * @param {string} filename
 * @param {string | Blob} content
 * @param {string} [mimeType]
 */
export function downloadTextFile(filename, content, mimeType = 'text/plain;charset=utf-8') {
  const blob = content instanceof Blob ? content : new Blob([content], { type: mimeType });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
