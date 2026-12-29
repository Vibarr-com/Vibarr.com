import { Leaf, MonitorSmartphone, ShieldCheck, Volume2, Sparkles } from '@lucide/svelte';

// Plain-English goals; AV1 Compact only appears when the hardware can encode AV1 (or it is already chosen).
export const BEGINNER_GOALS = [
  {
    id: '1080p-hevc-direct',
    codec: 'hevc',
    icon: Leaf,
    badge: 'Recommended',
    title: 'Save Disk Space (HEVC)',
    savings: 'Usually 40–60% smaller',
    desc: 'Shrinks big movies and shows with modern HEVC while keeping the picture crisp and HDR safe.',
  },
  {
    id: '1080p-h264-compat',
    codec: 'h264',
    icon: MonitorSmartphone,
    badge: 'Universal',
    title: 'Play Anywhere (H.264)',
    savings: 'Plays on every device',
    desc: 'Makes a universal MP4 that plays smoothly on older TVs, phones and browsers.',
  },
  {
    id: 'strip-non-english',
    codec: 'copy',
    icon: ShieldCheck,
    badge: 'Lossless',
    title: 'Keep Original Quality (Remux / Clean Container)',
    savings: 'Zero quality loss',
    desc: 'Copies picture and sound untouched into a clean MKV and drops non-English audio and subtitle tracks.',
  },
  {
    id: 'audio-aac-remux',
    codec: 'copy',
    icon: Volume2,
    badge: 'Fastest',
    title: 'Fix Audio Buffering',
    savings: 'Seconds per file',
    desc: 'Leaves the video untouched and turns heavy TrueHD or DTS audio into smooth AAC.',
  },
  {
    id: '1080p-av1-compact',
    codec: 'av1',
    icon: Sparkles,
    badge: 'Smallest',
    title: 'AV1 Compact',
    savings: 'Usually 50–70% smaller',
    desc: 'Next-gen AV1 for the smallest files on newer TVs, phones and browsers.',
    needsHardware: true,
  },
];

export const minSizeGateOptions = [
  { value: 0, label: 'All video files (no size floor)' },
  { value: 2, label: '2 GB and larger' },
  { value: 4, label: '4 GB and larger (Recommended)' },
  { value: 8, label: '8 GB and larger' },
  { value: 15, label: '15 GB and larger' },
  { value: 25, label: '25 GB and larger (4K Remuxes)' },
];

export function friendlyPresetName(id, presets) {
  const goal = BEGINNER_GOALS.find((g) => g.id === id);
  if (goal) return goal.title;
  const pr = (presets || []).find((p) => p.id === id);
  if (pr?.name) return pr.name;
  return id;
}

export function parentDir(relPath) {
  const s = String(relPath || '');
  const i = s.lastIndexOf('/');
  return i >= 0 ? s.slice(0, i) : '';
}

export function baseName(p) {
  const str = String(p || '');
  const i = str.lastIndexOf('/');
  return i >= 0 ? str.slice(i + 1) : str;
}

export function isDerivedCopy(f) {
  if (!f) return false;
  if (f.is_sample) return true;
  const v = String(f.variant || '').toLowerCase();
  if (v === 'optimized' || v === 'test sample') return true;
  const n = String(f.name || '').toLowerCase();
  return /\[(optimized|test sample)( \d+)?\]/.test(n);
}

function formatBadge(mode) {
  if (mode === 'hardware') return { cls: 'st-green', text: 'Hardware GPU' };
  if (mode === 'software') return { cls: 'st-amber', text: 'CPU Software' };
  return { cls: 'st-slate', text: 'Unavailable' };
}

export function presetCodecSupport(codec, gpuInv) {
  if (codec === 'copy') return { cls: 'st-indigo', text: 'Instant Copy', mode: 'hardware' };
  const f = gpuInv?.formats;
  if (!f) return null;
  if (codec === 'h264') return { ...formatBadge(f.h264), mode: f.h264 };
  if (codec === 'hevc') return { ...formatBadge(f.hevc), mode: f.hevc };
  if (codec === 'av1') return { ...formatBadge(f.av1), mode: f.av1 };
  return null;
}

export function hasBackend(family, gpuInv) {
  const gpus = gpuInv?.gpus || [];
  if (gpus.length === 0) return true;
  return gpus.some((g) => g.available && g.backend === family);
}

export function codecModeText(mode) {
  if (mode === 'hardware') return 'GPU Fast';
  if (mode === 'software') return 'CPU';
  return 'Not available';
}

export function fmtSize(b) {
  if (!b || b <= 0) return '—';
  const gb = b / (1024 * 1024 * 1024);
  if (gb >= 1) return `${gb.toFixed(2)} GB`;
  return `${Math.max(1, Math.round(b / (1024 * 1024)))} MB`;
}

export function fmtDur(sec) {
  if (!sec || sec <= 0) return '—';
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  return h > 0 ? `${h}h ${String(m).padStart(2, '0')}m` : `${m}m`;
}

export function fmtETA(sec) {
  if (!sec || sec <= 0) return '';
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  return `ETA ${m}:${String(s).padStart(2, '0')}`;
}

/** The container a profile writes; "same" keeps the source's family. */
export function outputContainer(preset, relPath) {
  const c = preset?.container || 'mp4';
  if (c !== 'same') return c;
  return /\.(mkv|webm)$/i.test(String(relPath || '')) ? 'mkv' : 'mp4';
}

const isEnglish = (track) => ['eng', 'en', 'und', ''].includes(String(track.language || '').trim().toLowerCase());

const writesOneAudioTrack = (preset) => preset?.id === '1080p-h264-compat';

/** The audio tracks the profile keeps on its own; all of them when an English-only profile finds none. */
function audioKeptByProfile(list, preset) {
  if (preset?.audio_action === 'keep_eng_only') {
    const english = list.filter(isEnglish);
    return english.length > 0 ? english : list;
  }
  if (writesOneAudioTrack(preset)) return [list.find((a) => a.default) || list[0]].filter(Boolean);
  return list;
}

/** The audio tracks shown as ticked: what the profile keeps, changed by the user's own ticks. */
export function tickedAudio(audio, ticks, preset) {
  const list = audio || [];
  const kept = new Set(audioKeptByProfile(list, preset).map((a) => a.index));
  const on = list.filter((a) => ticks[a.index] ?? kept.has(a.index));
  if (writesOneAudioTrack(preset) && on.length > 1) return [on.find((a) => ticks[a.index]) || on[0]];
  return on;
}

/** The user's ticks after one more change. Ticking a track for a one-track profile replaces the earlier pick. */
export function tickAudio(ticks, index, on, preset) {
  const base = on && writesOneAudioTrack(preset) ? Object.fromEntries(Object.entries(ticks).filter(([, v]) => !v)) : ticks;
  return { ...base, [index]: on };
}

/** MP4 cannot carry image subtitles. */
export const subFitsContainer = (sub, container) => !(container === 'mp4' && sub.image_based);

function subKeptByProfile(sub, preset) {
  if (preset?.subtitle_mode === 'drop') return false;
  if (preset?.subtitle_mode === 'english_only' || preset?.id === 'strip-non-english') return isEnglish(sub) || Boolean(sub.forced);
  return true;
}

/** The subtitle tracks shown as ticked. */
export function tickedSubs(subtitles, ticks, preset, container) {
  return (subtitles || []).filter((s) => subFitsContainer(s, container) && (ticks[s.index] ?? subKeptByProfile(s, preset)));
}

/**
 * The track lists for a convert request: always the ticked tracks by name, so the server never decides
 * differently from what is on screen. The server reads an empty list as "the profile decides", so an empty
 * choice is blocked unless the profile keeps nothing either.
 */
export function streamSelection({ audio, subtitles, selectedAudio, selectedSubs, preset, relPath }) {
  const container = outputContainer(preset, relPath);
  const body = {};
  if (audio?.length > 0) {
    body.audio_streams = tickedAudio(audio, selectedAudio, preset).map((a) => a.index);
    if (body.audio_streams.length === 0) return { blocked: 'audio', body: {} };
  }
  const subs = tickedSubs(subtitles, selectedSubs, preset, container);
  if (subs.length > 0) body.subtitle_streams = subs.map((s) => s.index);
  else if (tickedSubs(subtitles, {}, preset, container).length > 0) return { blocked: 'subs', body: {} };
  return { blocked: '', body };
}

/** The most custom flows the server stores. */
export const MAX_CUSTOM_FLOWS = 16;

/** The saved flows with the one being edited put in place, or added when it was never saved. */
export function flowsToSave(customFlows, editing) {
  if (!editing) return customFlows;
  if (!customFlows.some((f) => f.id === editing.id)) return [...customFlows, editing];
  return customFlows.map((f) => (f.id === editing.id ? editing : f));
}

export function flowHasUnsavedEdits(customFlows, editing) {
  if (!editing) return false;
  const saved = customFlows.find((f) => f.id === editing.id);
  return !saved || JSON.stringify(editing) !== JSON.stringify(saved);
}

/** What to save to delete one flow; a deleted active flow hands over to `fallbackId`. */
export function savePlanWithoutFlow(customFlows, id, activeId, fallbackId) {
  return {
    flows: customFlows.filter((f) => f.id !== id),
    active_flow_id: activeId === id ? fallbackId : activeId,
  };
}
