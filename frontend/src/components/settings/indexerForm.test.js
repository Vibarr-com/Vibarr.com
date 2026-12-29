import { describe, it, expect } from 'vitest';
import { prowlarrRoot, offersProwlarrImport } from './indexerForm.js';

describe('indexer form helpers', () => {
  it('finds Prowlarr’s own address from an indexer feed address', () => {
    expect(prowlarrRoot('http://10.1.2.3:9696/1')).toBe('http://10.1.2.3:9696');
    expect(prowlarrRoot('http://host:19696/12/api')).toBe('http://host:19696');
    expect(prowlarrRoot('https://example.test/prowlarr/3/api/')).toBe('https://example.test/prowlarr');
    expect(prowlarrRoot('http://host:9696/api/v1/indexer/7/newznab')).toBe('http://host:9696');
    expect(prowlarrRoot('http://host:9696')).toBe('http://host:9696');
    expect(prowlarrRoot('  ')).toBe('');
  });

  it('offers the Prowlarr import for the Prowlarr preset, its port, or a test that recognised it', () => {
    expect(offersProwlarrImport({ preset: 'prowlarr', url: '' })).toBe(true);
    expect(offersProwlarrImport({ preset: '', url: 'http://h:9696/1' })).toBe(true);
    expect(offersProwlarrImport({ preset: '', url: 'http://h:19696', test: { ok: false, prowlarr: true } })).toBe(true);
    expect(offersProwlarrImport({ preset: 'nzbgeek', url: 'https://api.nzbgeek.info' })).toBe(false);
  });
});
