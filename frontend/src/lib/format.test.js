import { describe, it, expect, vi } from 'vitest';
import { formatBytes, formatRuntime, downloadTextFile } from './format.js';

describe('formatBytes', () => {
  it('formats media byte sizes in MB and GB', () => {
    expect(formatBytes(0)).toBe('');
    expect(formatBytes(-5)).toBe('');
    expect(formatBytes(null)).toBe('');
    expect(formatBytes(512 * 1024)).toBe('1 MB');
    expect(formatBytes(250 * 1024 * 1024)).toBe('250 MB');
    expect(formatBytes(2.5 * 1024 * 1024 * 1024)).toBe('2.5 GB');
  });

  it('supports KB minimum unit and custom zero label', () => {
    expect(formatBytes(0, { minUnit: 'KB', zero: '0 KB' })).toBe('0 KB');
    expect(formatBytes(100, { minUnit: 'KB', zero: '0 KB' })).toBe('1 KB');
    expect(formatBytes(512 * 1024, { minUnit: 'KB', zero: '0 KB' })).toBe('512 KB');
    expect(formatBytes(2.5 * 1024 * 1024, { minUnit: 'KB', zero: '0 KB' })).toBe('2.5 MB');
    expect(formatBytes(1.5 * 1024 * 1024 * 1024, { minUnit: 'KB', zero: '0 KB' })).toBe('1.5 GB');
  });
});

describe('formatRuntime', () => {
  it('formats minutes into short hour/minute labels', () => {
    expect(formatRuntime(0)).toBe('');
    expect(formatRuntime(-10)).toBe('');
    expect(formatRuntime(null)).toBe('');
    expect(formatRuntime(45)).toBe('45m');
    expect(formatRuntime(60)).toBe('1h');
    expect(formatRuntime(120)).toBe('2h');
    expect(formatRuntime(135)).toBe('2h 15m');
  });
});

describe('downloadTextFile', () => {
  it('creates an anchor download and revokes the object URL', () => {
    vi.useFakeTimers();
    const click = vi.fn();
    const remove = vi.fn();
    const anchor = { href: '', download: '', click, remove };
    const appendChild = vi.fn();
    const createElement = vi.fn(() => anchor);
    const createObjectURL = vi.fn(() => 'blob:test-url');
    const revokeObjectURL = vi.fn();

    vi.stubGlobal('document', { createElement, body: { appendChild } });
    vi.stubGlobal('URL', { createObjectURL, revokeObjectURL });

    try {
      downloadTextFile('sample.log', 'hello\n');
      expect(createObjectURL).toHaveBeenCalledOnce();
      expect(anchor.href).toBe('blob:test-url');
      expect(anchor.download).toBe('sample.log');
      expect(appendChild).toHaveBeenCalledWith(anchor);
      expect(click).toHaveBeenCalledOnce();
      expect(remove).toHaveBeenCalledOnce();

      vi.advanceTimersByTime(1000);
      expect(revokeObjectURL).toHaveBeenCalledWith('blob:test-url');
    } finally {
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });
});
