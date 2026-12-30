// @ts-check
import { subscribeEvents, closeSharedEvents } from '../events.js';

/** @typedef {'downloads' | 'library'} RefreshScope */

export const SUBSCRIBED_EVENTS = [
  'message', 'resync',
  'movie.added', 'movie.synced', 'tv.added', 'tv.synced', 'event.added', 'event.grabbed', 'channel.added', 'channel.archived',
  'download.grabbed', 'download.imported', 'download.partially_imported', 'download.import_failed',
  'request.created', 'request.approved', 'media.imported', 'cleanup.applied', 'scheduler.run',
  'media.transcode_queued', 'media.transcode_started', 'media.transcode_completed', 'media.transcode_failed', 'media.transcode_cancelled',
  'system.backup_created', 'system.low_disk_brake', 'job.queued', 'settings.updated',
];

const DOWNLOAD_REFRESH_EVENTS = new Set([
  'download.grabbed', 'download.imported', 'download.partially_imported', 'download.import_failed',
]);
const LIBRARY_REFRESH_EVENTS = new Set(['movie.synced', 'tv.synced']);

/**
 * Which data an event makes stale: download events touch the summary and queue, sync events the
 * library. Everything else only lands in the live event list.
 *
 * @param {string} type
 * @returns {RefreshScope | null}
 */
export function refreshScopeFor(type) {
  if (DOWNLOAD_REFRESH_EVENTS.has(type)) return 'downloads';
  if (LIBRARY_REFRESH_EVENTS.has(type)) return 'library';
  return null;
}

const MAX_LIVE_EVENTS = 30;

/**
 * The shared server event stream: keeps the newest events and asks for a scoped refresh once a burst
 * of events has settled.
 */
export class LiveEvents {
  /** @type {any[]} */
  items = $state([]);

  #subscribe;
  #close;
  #debounceMs;
  /** @type {(() => void) | null} */
  #unsubscribe = null;
  /** @type {ReturnType<typeof setTimeout> | undefined} */
  #timer;
  /** @type {Set<RefreshScope>} */
  #pending = new Set();
  /** @type {(scopes: Set<RefreshScope>) => void} */
  #onRefresh = () => {};

  /**
   * @param {{ subscribe?: typeof subscribeEvents, close?: () => void, debounceMs?: number }} [opts]
   */
  constructor({ subscribe = subscribeEvents, close = closeSharedEvents, debounceMs = 600 } = {}) {
    this.#subscribe = subscribe;
    this.#close = close;
    this.#debounceMs = debounceMs;
  }

  /** @param {any} summary dashboard summary carrying `recent_events`, oldest first */
  setFromSummary(summary) {
    this.items = [...(summary?.recent_events || [])].reverse();
  }

  /** @param {any} ev */
  push(ev) {
    if (!ev?.id) return;
    this.items = [ev, ...this.items.filter((e) => e.id !== ev.id)].slice(0, MAX_LIVE_EVENTS);
  }

  /** @param {(scopes: Set<RefreshScope>) => void} onRefresh called once per settled burst */
  connect(onRefresh) {
    this.disconnect();
    this.#onRefresh = onRefresh;
    this.#unsubscribe = this.#subscribe(SUBSCRIBED_EVENTS, (/** @type {MessageEvent} */ msg) => this.#receive(msg));
  }

  /** @param {MessageEvent} msg */
  #receive(msg) {
    if (msg.type === 'resync') {
      this.#pending.add('downloads');
      this.#pending.add('library');
      clearTimeout(this.#timer);
      this.#timer = setTimeout(() => {
        const scopes = new Set(this.#pending);
        this.#pending.clear();
        this.#onRefresh(scopes);
      }, this.#debounceMs);
      return;
    }
    let ev;
    try {
      ev = JSON.parse(msg.data);
    } catch {
      return;
    }
    // Progress frames carry no id and arrive many times a second; they are not kept.
    if (!ev?.id) return;
    this.push(ev);
    const scope = refreshScopeFor(ev.type || msg.type);
    if (!scope) return;
    this.#pending.add(scope);
    clearTimeout(this.#timer);
    this.#timer = setTimeout(() => {
      const scopes = new Set(this.#pending);
      this.#pending.clear();
      this.#onRefresh(scopes);
    }, this.#debounceMs);
  }

  disconnect() {
    if (this.#unsubscribe) {
      this.#unsubscribe();
      this.#unsubscribe = null;
    }
    clearTimeout(this.#timer);
    this.#pending.clear();
  }

  /** Sign-out: drop the stream entirely and forget the events. */
  close() {
    this.disconnect();
    this.#close();
    this.items = [];
  }
}

export const liveEvents = new LiveEvents();
