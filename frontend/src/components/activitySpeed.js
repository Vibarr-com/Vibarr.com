const PRESETS = ['0', '5120', '10240', '25600', '51200', '102400'];

// What the speed limit box should show for the limits the download clients report:
// { preset, customMB }, or null when no client answered. customMB is 0 unless one custom
// limit is active everywhere.
export function speedPresetFor(limits) {
  const seen = new Set();
  for (const c of limits || []) {
    if (!c || c.error) continue;
    seen.add(Math.max(0, Math.round(Number(c.limit_kbps) || 0)));
  }
  if (seen.size === 0) return null;
  if (seen.size > 1) return { preset: 'custom', customMB: 0 };
  const kbps = [...seen][0];
  if (PRESETS.includes(String(kbps))) return { preset: String(kbps), customMB: 0 };
  return { preset: 'custom', customMB: Math.max(1, Math.round(kbps / 1024)) };
}
