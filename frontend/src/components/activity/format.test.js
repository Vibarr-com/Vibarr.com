import { describe, it, expect } from 'vitest';
import { allDownloadsPaused, downloadStage, failureHeadline, fmtWhen, isPlainExplanation } from './format.js';

describe('failure wording', () => {
  it('keeps full sentences written for people', () => {
    const s = 'Too many parts of this release are missing on your Usenet provider (54 of 1060 checked so far).';
    expect(isPlainExplanation(s)).toBe(true);
    expect(failureHeadline(s)).toBe(s);
  });

  it('turns raw lower-case client text into a plain headline', () => {
    const raw = 'incomplete Usenet download (1/3602 missing articles, health 100.0%, no PAR2 recovery blocks)';
    expect(isPlainExplanation(raw)).toBe(false);
    expect(failureHeadline(raw)).toMatch(/^Too many pieces of this release are missing/);
  });

  it('explains a damaged download that lists file names', () => {
    const raw = 'the download is damaged: 4 damaged or missing file(s): a.part06.rar, a.mp4, a.part05.rar and 1 more. Repair needs 17127 recovery block(s) and 3346 are available';
    expect(isPlainExplanation(raw)).toBe(false);
    expect(failureHeadline(raw)).not.toBe(raw);
  });

  it('does not blame the Usenet provider for a broken video file', () => {
    const raw = 'media file appears corrupted, truncated, or invalid: Movie.mkv (missing EBML/Matroska header signature)';
    expect(failureHeadline(raw)).toMatch(/^The downloaded file is damaged or is not a real video/);
  });

  it('does not call a good release damaged when the episodes are already in the library', () => {
    for (const what of ['release', 'pack']) {
      const raw = `nothing to import: these episodes are already in the library in the same or better quality; to use this ${what} anyway, delete them from the library and import it again`;
      expect(failureHeadline(raw)).toMatch(/^These episodes are already in your library/);
    }
  });

  it('asks to reconnect the drive instead of blocking the release when a folder is offline', () => {
    for (const raw of [
      'the media folder is empty but the library has imported files, so the drive or share looks unmounted; remount it and the import will continue',
      'the library folder /media cannot be reached (is the drive or share mounted?): lstat /media: no such file or directory',
    ]) {
      expect(failureHeadline(raw)).toMatch(/^A folder Vibarr needs cannot be reached/);
    }
  });

  it('matches short words like rar and space only where they are meant', () => {
    expect(failureHeadline('temporary library problem')).toMatch(/^This download did not finish/);
    expect(failureHeadline('download protocol is disabled in workspace profile')).toMatch(/^This download did not finish/);
    expect(failureHeadline('unrar failed on a.part06.rar')).toMatch(/^The files arrived damaged/);
    expect(failureHeadline('write failed: no space left on device')).toMatch(/^Your disk ran out of space/);
  });

  it('says plainly when the user removed the download', () => {
    expect(failureHeadline('Removed from Download Manager')).toMatch(/^You removed this download before it finished/);
    expect(failureHeadline('Removed from Vibarr Built-In Torrent')).toMatch(/^You removed this download before it finished/);
  });

  it('turns a nanosecond server timestamp into a short readable time', () => {
    const out = fmtWhen('2026-12-21T19:52:40.523533123Z');
    expect(out).not.toMatch(/T19:52|523533/);
    expect(out.length).toBeLessThan(24);
    expect(fmtWhen('')).toBe('');
  });
});

describe('download steps in the card view', () => {
  it('lights no step for a download that is waiting or paused, even with part of it done', () => {
    expect(downloadStage({ state: 'queued', progress_pct: 42 })).toBe(-1);
    expect(downloadStage({ state: 'downloading', paused: true, progress_pct: 42 })).toBe(-1);
  });

  it('lights the step the download is working on', () => {
    expect(downloadStage({ state: 'downloading', progress_pct: 3 })).toBe(0);
    expect(downloadStage({ state: 'checking', status: 'Verifying' })).toBe(1);
    expect(downloadStage({ state: 'checking', status: 'Repairing with par2' })).toBe(2);
    expect(downloadStage({ state: 'unpacking' })).toBe(3);
  });
});

describe('pause or resume all', () => {
  it('offers resume only when nothing is downloading, waiting or unpacking', () => {
    expect(allDownloadsPaused({ active_count: 2, downloading_count: 0, unpacking_count: 0, paused_count: 2 })).toBe(true);
    expect(allDownloadsPaused({ active_count: 2, downloading_count: 0, unpacking_count: 1, paused_count: 1 })).toBe(false);
    expect(allDownloadsPaused({ active_count: 3, downloading_count: 0, unpacking_count: 0, paused_count: 1 })).toBe(false);
    expect(allDownloadsPaused({ active_count: 0, downloading_count: 0, unpacking_count: 0, paused_count: 0 })).toBe(false);
    expect(allDownloadsPaused(null)).toBe(false);
  });

  it('does not count seeding torrents as work to pause', () => {
    expect(allDownloadsPaused({ active_count: 3, downloading_count: 0, unpacking_count: 0, paused_count: 1, seeding_count: 2 })).toBe(true);
  });
});
