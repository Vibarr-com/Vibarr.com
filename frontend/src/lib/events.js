import { apiUrl } from './base.js';
import { connection } from './connection.svelte.js';

// Shared SSE connection for /api/v1/events so concurrent views share one browser connection slot.
let sharedES = null;
const typeListeners = new Map(); // eventType -> Map<fn, wrappedFn>
let subscriberCount = 0;
let generation = 0;
let reconnectTimer = null;
let reconnectAttempts = 0;
let lastEventId = '';

// A hidden tab does not retry a dropped stream; it reconnects when it is shown again.
let resumeWhenVisible = false;
const tabHidden = () => typeof document !== 'undefined' && document.visibilityState === 'hidden';
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => {
    if (tabHidden() || !resumeWhenVisible) return;
    resumeWhenVisible = false;
    if (subscriberCount > 0 && !reconnectTimer) ensureStream();
  });
}

function clearReconnectTimer() {
  if (reconnectTimer) {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
  }
}

function ensureStream() {
  if (typeof EventSource === 'undefined') return null;
  if (sharedES && sharedES.readyState !== EventSource.CLOSED) return sharedES;
  if (sharedES) {
    sharedES.close();
    sharedES = null;
  }
  const streamPath = lastEventId
    ? `/api/v1/events?last_event_id=${encodeURIComponent(lastEventId)}`
    : '/api/v1/events';
  const es = new EventSource(apiUrl(streamPath));
  sharedES = es;
  let opened = false;
  es.onopen = () => {
    if (es !== sharedES) return;
    opened = true;
    reconnectAttempts = 0;
  };
  es.onerror = () => {
    if (es !== sharedES) return;
    // Only a stream that was working says something new about the server; failed retries do not.
    if (opened) {
      opened = false;
      connection.noteUnreachable();
    }
    if (es.readyState === EventSource.CLOSED || tabHidden()) {
      es.close();
      sharedES = null;
      if (tabHidden()) {
        resumeWhenVisible = subscriberCount > 0;
        return;
      }
      if (subscriberCount > 0 && !reconnectTimer) {
        const delay = Math.min(30000, 1000 * Math.pow(2, reconnectAttempts));
        reconnectAttempts = Math.min(reconnectAttempts + 1, 5);
        reconnectTimer = setTimeout(() => {
          reconnectTimer = null;
          if (subscriberCount === 0) return;
          if (tabHidden()) resumeWhenVisible = true;
          else ensureStream();
        }, delay);
      }
    }
  };
  for (const [evType, fns] of typeListeners.entries()) {
    for (const wrapped of fns.values()) {
      es.addEventListener(evType, wrapped);
    }
  }
  return es;
}

connection.onReconnect(() => {
  if (subscriberCount > 0 && reconnectTimer) {
    clearReconnectTimer();
    ensureStream();
  }
});

export function subscribeEvents(eventTypes, handler) {
  const types = Array.isArray(eventTypes) ? eventTypes : [eventTypes];
  const myGen = generation;
  subscriberCount++;
  const es = ensureStream();
  for (const evType of types) {
    if (!evType) continue;
    let map = typeListeners.get(evType);
    if (!map) {
      map = new Map();
      typeListeners.set(evType, map);
    }
    let wrapped = map.get(handler);
    if (!wrapped) {
      wrapped = (msg) => {
        if (msg && typeof msg.lastEventId === 'string' && /^\d+$/.test(msg.lastEventId) && msg.lastEventId !== '0') {
          lastEventId = msg.lastEventId;
        }
        handler(msg);
      };
      map.set(handler, wrapped);
      if (es) es.addEventListener(evType, wrapped);
    }
  }
  let active = true;
  return () => {
    if (!active) return;
    active = false;
    if (myGen !== generation) return;
    for (const evType of types) {
      const map = typeListeners.get(evType);
      if (map) {
        const wrapped = map.get(handler);
        map.delete(handler);
        if (map.size === 0) typeListeners.delete(evType);
        if (sharedES && wrapped) sharedES.removeEventListener(evType, wrapped);
      }
    }
    subscriberCount = Math.max(0, subscriberCount - 1);
    if (subscriberCount === 0) {
      clearReconnectTimer();
      resumeWhenVisible = false;
      reconnectAttempts = 0;
      if (sharedES) {
        sharedES.close();
        sharedES = null;
      }
    }
  };
}

export function closeSharedEvents() {
  generation++;
  resumeWhenVisible = false;
  clearReconnectTimer();
  reconnectAttempts = 0;
  lastEventId = '';
  if (sharedES) {
    sharedES.close();
    sharedES = null;
  }
  typeListeners.clear();
  subscriberCount = 0;
}
