// @ts-check

/**
 * Shared floating mini-player state so playback can continue in a corner dock while browsing
 * other pages and expand back into the full player at the current timestamp.
 */
export class MiniPlayerStore {
  active = $state(false);
  streamUrl = $state('');
  title = $state('');
  subtitle = $state('');
  posterUrl = $state('');
  positionSec = $state(0);
  titleId = $state(0);
  episodeId = $state(0);
  mediaType = $state('');
  relPath = $state('');
  rootId = $state('');
  liveChannel = $state(false);

  /**
   * @param {Record<string, any> | null | undefined} detail
   */
  dock(detail) {
    if (!detail || typeof detail !== 'object') return;
    const url = typeof detail.streamUrl === 'string' ? detail.streamUrl.trim() : '';
    if (!url) return;
    this.streamUrl = url;
    this.title = typeof detail.title === 'string' && detail.title.trim() ? detail.title.trim() : 'Now Playing';
    this.subtitle = typeof detail.subtitle === 'string' ? detail.subtitle.trim() : '';
    this.posterUrl = typeof detail.posterUrl === 'string' ? detail.posterUrl.trim() : '';
    const pos = Number(detail.positionSec ?? detail.position_sec ?? 0);
    this.positionSec = Number.isFinite(pos) && pos > 0 ? pos : 0;
    this.titleId = Number(detail.titleId ?? detail.title_id) || 0;
    this.episodeId = Number(detail.episodeId ?? detail.episode_id) || 0;
    this.mediaType = typeof (detail.mediaType ?? detail.media_type) === 'string'
      ? String(detail.mediaType ?? detail.media_type).trim()
      : '';
    this.relPath = typeof (detail.path ?? detail.relPath ?? detail.rel_path) === 'string'
      ? String(detail.path ?? detail.relPath ?? detail.rel_path).trim()
      : '';
    this.rootId = typeof (detail.rootId ?? detail.root_id) === 'string'
      ? String(detail.rootId ?? detail.root_id).trim()
      : '';
    this.liveChannel = detail.liveChannel === true;
    this.active = true;
  }

  /** @param {number} sec */
  updatePosition(sec) {
    if (Number.isFinite(sec) && sec >= 0) {
      this.positionSec = sec;
    }
  }

  close() {
    this.active = false;
    this.streamUrl = '';
    this.title = '';
    this.subtitle = '';
    this.posterUrl = '';
    this.positionSec = 0;
    this.titleId = 0;
    this.episodeId = 0;
    this.mediaType = '';
    this.relPath = '';
    this.rootId = '';
    this.liveChannel = false;
  }

  /** @param {Event} event */
  handleEvent = (event) => {
    const detail = /** @type {CustomEvent<Record<string, any>>} */ (event)?.detail;
    if (!detail || typeof detail !== 'object') return;
    if (detail.action === 'close') {
      this.close();
      return;
    }
    if (detail.action === 'dock' || detail.streamUrl) {
      this.dock(detail);
    }
  };
}

export const miniPlayer = new MiniPlayerStore();
