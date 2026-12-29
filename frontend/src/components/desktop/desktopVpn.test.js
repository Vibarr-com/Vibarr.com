import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import * as config from './desktopConfig.js';

const read = (rel) => fs.readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8');
const status = (over) => ({ kill_switch_enabled: true, healthy: true, status: 'connected', provider: 'mullvad', ...over });

// Works out what the top bar calls connected, with the bar's own code.
function topBarConnected(vpnStatus) {
  const script = read('./DesktopTopBar.svelte');
  const lines = script.match(/^ {2}const vpn\w+ = \$derived\(.*\);$/gm).join('\n');
  return new Function('$derived', 'vpnStatus', 'vpnPillState', `${lines}; return vpnConnected;`)((v) => v, vpnStatus, config.vpnPillState);
}

describe('VPN state in Desktop Mode', () => {
  it('shows a connected VPN as on', () => {
    expect(topBarConnected(status())).toBe(true);
    expect(topBarConnected(status({ healthy: false, status: 'disconnected' }))).toBe(false);
  });

  it('warns only about a VPN that was checked and found down', () => {
    expect(config.vpnPillState(status())).toBe('on');
    expect(config.vpnPillState(status({ healthy: false, status: 'unreachable' }))).toBe('off');
    expect(config.vpnPillState(status({ healthy: false, status: 'unknown' }))).toBe('unchecked');
    expect(config.vpnPillState(status({ kill_switch_enabled: false }))).toBe('unchecked');
    expect(config.vpnPillState(status({ kill_switch_enabled: false, provider: '' }))).toBe('');
    expect(config.vpnPillState(null)).toBe('');
  });

  it('is read the same way by the bar and the home screen, and again every minute', () => {
    for (const file of ['./DesktopTopBar.svelte', './DesktopHome.svelte']) {
      expect(read(file)).toMatch(/vpnPillState\(vpnStatus\)/);
      expect(read(file)).not.toMatch(/vpn_running/);
    }
    expect(read('../../App.svelte')).toMatch(/refreshDesktopDrives\(\);\s+refreshDesktopVpn\(\);\s+\}, 60000\)/);
  });
});
