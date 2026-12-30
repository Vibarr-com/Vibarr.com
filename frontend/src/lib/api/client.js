// @ts-check
import { apiUrl } from '../base.js';

/**
 * Structured API error returned by the centralized Vibarr HTTP client.
 */
export class ApiError extends Error {
  /**
   * @param {number} status
   * @param {string} message
   * @param {{ code?: string, body?: any }} [meta]
   */
  constructor(status, message, meta = {}) {
    super(message || `HTTP ${status}`);
    this.name = 'ApiError';
    this.status = status;
    this.code = meta.code || '';
    this.body = meta.body ?? null;
  }
}

/**
 * Build an AbortSignal that aborts after timeoutMs and mirrors an optional caller signal.
 *
 * @param {number} timeoutMs
 * @param {AbortSignal | null | undefined} signal
 * @returns {{ effectiveSignal: AbortSignal | null | undefined, cleanup: () => void }}
 */
function createTimeoutSignal(timeoutMs, signal) {
  if (!(timeoutMs > 0)) {
    return { effectiveSignal: signal, cleanup: () => {} };
  }
  const controller = new AbortController();
  /** @type {(() => void) | null} */
  let onCallerAbort = null;
  if (signal) {
    if (signal.aborted) {
      controller.abort(signal.reason);
    } else {
      onCallerAbort = () => controller.abort(signal.reason);
      signal.addEventListener('abort', onCallerAbort, { once: true });
    }
  }
  const timer = setTimeout(() => controller.abort(new DOMException('Request timed out', 'TimeoutError')), timeoutMs);
  return {
    effectiveSignal: controller.signal,
    cleanup: () => {
      clearTimeout(timer);
      if (signal && onCallerAbort) signal.removeEventListener('abort', onCallerAbort);
    },
  };
}

/**
 * Centralized fetch wrapper with base-path resolution, optional timeout/abort,
 * and consistent JSON + error decoding.
 *
 * @param {string} path
 * @param {RequestInit & { timeoutMs?: number, fetchImpl?: typeof fetch }} [options]
 * @returns {Promise<Response>}
 */
export async function apiFetch(path, options = {}) {
  const { timeoutMs = 0, fetchImpl = fetch, signal, ...init } = options;
  const url = typeof path === 'string' && path.startsWith('/') ? apiUrl(path) : path;
  const { effectiveSignal, cleanup } = createTimeoutSignal(timeoutMs, signal);

  try {
    return await fetchImpl(url, { ...init, signal: effectiveSignal });
  } finally {
    cleanup();
  }
}

/**
 * Read a Response body as text while honoring an active AbortSignal.
 *
 * @param {Response} res
 * @param {AbortSignal | null | undefined} signal
 * @returns {Promise<string>}
 */
function readTextWithSignal(res, signal) {
  if (!signal) return res.text();
  if (signal.aborted) return Promise.reject(signal.reason || new DOMException('Request aborted', 'AbortError'));
  return new Promise((resolve, reject) => {
    const onAbort = () => reject(signal.reason || new DOMException('Request aborted', 'AbortError'));
    signal.addEventListener('abort', onAbort, { once: true });
    res.text().then(
      (v) => {
        signal.removeEventListener('abort', onAbort);
        resolve(v);
      },
      (err) => {
        signal.removeEventListener('abort', onAbort);
        reject(err);
      },
    );
  });
}

/**
 * Fetch and decode a JSON endpoint, throwing ApiError on non-2xx responses.
 *
 * @template [T=any]
 * @param {string} path
 * @param {RequestInit & { json?: any, timeoutMs?: number, fetchImpl?: typeof fetch }} [options]
 * @returns {Promise<T>}
 */
export async function apiJSON(path, options = {}) {
  const { json, headers, timeoutMs = 0, signal, ...rest } = options;
  const reqHeaders = new Headers(headers || {});
  let body = rest.body;
  if (json !== undefined) {
    if (!reqHeaders.has('Content-Type')) {
      reqHeaders.set('Content-Type', 'application/json');
    }
    body = JSON.stringify(json);
  }
  // Keep the timeout and caller abort active through res.text() so a server that stalls after
  // sending headers still times out cleanly.
  const { effectiveSignal, cleanup } = createTimeoutSignal(timeoutMs, signal);
  let res;
  let text;
  try {
    res = await apiFetch(path, { ...rest, timeoutMs: 0, signal: effectiveSignal, headers: reqHeaders, body });
    text = await readTextWithSignal(res, effectiveSignal);
  } finally {
    cleanup();
  }
  let parsed = null;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = null;
    }
  }
  if (!res.ok) {
    const rawMsg = parsed && (parsed.detail ?? parsed.error ?? parsed.message);
    const msg = (typeof rawMsg === 'string' && rawMsg.trim()) ? rawMsg : `HTTP ${res.status}`;
    const code = (parsed && typeof parsed.code === 'string') ? parsed.code : '';
    throw new ApiError(res.status, msg, { code, body: parsed });
  }
  return parsed;
}

/**
 * @typedef {RequestInit & { timeoutMs?: number, fetchImpl?: typeof fetch }} ApiOptions
 */

/**
 * @template [T=any]
 * @param {string} path
 * @param {ApiOptions} [options]
 * @returns {Promise<T>}
 */
export function apiGet(path, options = {}) {
  return apiJSON(path, { ...options, method: 'GET' });
}

/**
 * @param {'POST' | 'PUT' | 'PATCH' | 'DELETE'} method
 * @param {string} path
 * @param {any} json
 * @param {ApiOptions} options
 */
function apiSend(method, path, json, options) {
  return apiJSON(path, json === undefined ? { ...options, method } : { ...options, method, json });
}

/**
 * @template [T=any]
 * @param {string} path
 * @param {any} [json] request body, sent as JSON when given
 * @param {ApiOptions} [options]
 * @returns {Promise<T>}
 */
export function apiPost(path, json, options = {}) {
  return apiSend('POST', path, json, options);
}

/**
 * @template [T=any]
 * @param {string} path
 * @param {any} [json]
 * @param {ApiOptions} [options]
 * @returns {Promise<T>}
 */
export function apiPut(path, json, options = {}) {
  return apiSend('PUT', path, json, options);
}

/**
 * @template [T=any]
 * @param {string} path
 * @param {any} [json]
 * @param {ApiOptions} [options]
 * @returns {Promise<T>}
 */
export function apiPatch(path, json, options = {}) {
  return apiSend('PATCH', path, json, options);
}

/**
 * @template [T=any]
 * @param {string} path
 * @param {ApiOptions} [options]
 * @returns {Promise<T>}
 */
export function apiDelete(path, options = {}) {
  return apiSend('DELETE', path, undefined, options);
}

/**
 * The server's own explanation for a failed call, or `fallback` when the call failed without one
 * (network error, empty or non-JSON body).
 *
 * @param {unknown} err
 * @param {string} fallback
 * @returns {string}
 */
export function apiErrorMessage(err, fallback) {
  if (err instanceof ApiError) {
    const b = err.body;
    const msg = b && (b.detail || b.error || b.message);
    if (typeof msg === 'string' && msg) return msg;
  }
  return fallback;
}

/**
 * Fetch a paginated collection endpoint that may return either a plain array
 * or `{ items, total, limit, offset }`, always normalizing to `{ items, total }`.
 *
 * @param {string} path
 * @param {RequestInit & { timeoutMs?: number, fetchImpl?: typeof fetch }} [options]
 * @returns {Promise<{ items: any[], total: number }>}
 */
export async function apiCollection(path, options = {}) {
  const data = await apiJSON(path, options);
  if (Array.isArray(data)) {
    return { items: data, total: data.length };
  }
  const items = Array.isArray(data?.items) ? data.items : [];
  const total = typeof data?.total === 'number' ? data.total : items.length;
  return { items, total };
}
