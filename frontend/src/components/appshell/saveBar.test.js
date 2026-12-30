import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./SaveBar.svelte', import.meta.url)), 'utf8');
const phone = source.slice(source.indexOf('@media (max-width: 900px)'), source.indexOf('</style>'));

/** @param {string} selector */
function rule(selector) {
  const at = phone.indexOf(`${selector} {`);
  return at < 0 ? '' : phone.slice(at, phone.indexOf('}', at));
}

describe('save bar on a phone', () => {
  it('puts the buttons on their own line when a long translation does not fit beside the message', () => {
    expect(rule('.save-bar')).toMatch(/flex-wrap:\s*wrap/);
    expect(rule('.save-msg')).toMatch(/flex:\s*1 1 min-content/);
  });

  it('lets the button text wrap instead of pushing Save off the screen', () => {
    expect(rule('.save-bar .btn-row')).toMatch(/min-width:\s*0/);
    const button = rule('.save-bar .btn-row > button');
    expect(button).toMatch(/min-width:\s*0/);
    expect(button).toMatch(/white-space:\s*normal/);
    expect(button).toMatch(/[^-]height:\s*auto/);
  });
});
