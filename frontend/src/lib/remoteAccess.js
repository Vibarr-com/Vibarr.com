// Words and ordering for the Remote Access card. The server sends keys, this file owns the text.

const ALSO_TRY_PHONE = 'Some routers block this test from inside your home, so also try your phone with Wi-Fi off.';
const OPEN_ON_PHONE = 'Open the address on your phone with Wi-Fi off to check it.';
const NOT_TESTED = 'Not tested yet. Run the test to check this.';
const NO_ADDRESS = 'No public address is entered yet. Add it to Trusted Origins in the reverse proxy settings or set up the secure tunnel, then test again.';

// One sentence, or several joined, for every detail key the server can send.
export const DETAIL_TEXT = {
  listen_ok: 'Vibarr accepts connections from other devices on port {port}.',
  listen_loopback_only: 'Vibarr only answers on the computer it runs on, so no other device can connect. Set the listening address to 0.0.0.0 (VIBARR_HOST or --host), then restart Vibarr.',
  listen_loopback_behind_proxy: 'Vibarr only answers on this computer, and a proxy or tunnel on it brings visitors in. That is fine.',
  container_no: 'Vibarr does not run in a container, so there is no container port to open.',
  container_port_works: 'Vibarr runs in a container and port {port} is open to other devices.',
  container_check_port: 'Vibarr runs in a container. Publish port {port} in the container settings, or nobody outside the container can connect.',
  dns_ok: '{host} was found and points to a public address.',
  dns_no_address: NO_ADDRESS,
  dns_not_tested: NOT_TESTED,
  dns_not_found: 'The name {host} does not exist. Check the spelling, then add or fix the DNS record at your domain provider.',
  dns_lookup_failed: 'The DNS service of this server did not answer, so {host} could not be looked up. Check the DNS setting of this server, then test again.',
  dns_private_address: '{host} points to an address inside your home network, so it only works at home. Point the DNS record to your public internet address, or use the secure tunnel.',
  dns_private_network_vpn: '{host} is a private VPN name. It only works on devices connected to that VPN.',
  self_request_ok: 'Vibarr reached itself through the public address.',
  self_request_reply_lost: 'The test arrived, but the answer did not come back complete. Check that your proxy passes answers on unchanged, then test again.',
  self_request_not_tested: NOT_TESTED,
  self_request_no_address: NO_ADDRESS,
  self_request_hairpin: 'The test from inside your home failed, but visitors from outside are arriving. Many routers cannot connect back to themselves. There is nothing to fix.',
  self_request_refused: ['Nothing answers on port {port}. Check that this port is forwarded on your router and that your proxy is running.', ALSO_TRY_PHONE],
  self_request_timeout: ['No answer on port {port}. A firewall blocks it, or the port is not forwarded on your router.', ALSO_TRY_PHONE],
  self_request_unreachable: ['Could not connect on port {port}. Check the port forwarding on your router and your firewall.', ALSO_TRY_PHONE],
  self_request_not_allowed: 'This is a special address that Vibarr never contacts. Enter the public address you open from outside.',
  self_request_tls_failed: 'The secure connection failed. Fix the security certificate first.',
  self_request_other_site: 'Something other than Vibarr answered, such as your router page or another app. Point your proxy or port forwarding to Vibarr.',
  self_request_proxy_cannot_reach: 'Your proxy answered but cannot reach Vibarr (status {status}). Check the target address and port in the proxy settings.',
  self_request_blocked: ['Your proxy or firewall refused the test (status {status}). Check its access rules.', OPEN_ON_PHONE],
  self_request_tunnel_gate: ['The address reaches a Vibarr that only accepts visitors through its Cloudflare protection.', OPEN_ON_PHONE],
  self_request_signin_first: ['A sign-in page stands in front of Vibarr, so the test could not get through.', OPEN_ON_PHONE],
  self_request_redirected_away: 'The address sends visitors to a different site. Fix the redirect in your proxy or at your domain provider.',
  self_request_redirect_loop: 'The address redirects in circles. Check the HTTPS settings in your proxy or in Cloudflare.',
  tls_ok: 'The certificate is valid. Days left: {days}.',
  tls_expiring: 'The certificate runs out soon. Days left: {days}. Renew it, or check automatic renewal in your proxy.',
  tls_plain_http: 'The public address uses http://, so passwords travel unprotected. Set up HTTPS in your proxy or use the secure tunnel.',
  tls_not_tested: NOT_TESTED,
  tls_expired: 'The certificate has expired. Renew it in your proxy, then test again.',
  tls_not_yet_valid: 'The certificate is not valid yet. Check the date and time on this server, then check the certificate.',
  tls_wrong_name: 'The certificate belongs to a different name. Get a certificate for {host} in your proxy.',
  tls_self_signed: 'The certificate is self-signed or comes from an unknown issuer, so browsers and apps refuse it. Use a certificate from a known issuer; free ones are fine.',
  tls_handshake_failed: 'HTTPS does not work on this port. Check that your proxy serves HTTPS there.',
  trusted_proxy_ok: 'Your proxy is trusted, so Vibarr sees the real visitors.',
  trusted_proxy_none: 'No proxy was seen in front of Vibarr.',
  trusted_proxy_missing: 'Your proxy at {address} is not in Trusted Proxies, so Vibarr cannot tell visitors apart. Add it there.',
  trusted_proxy_seen: 'Proxy headers arrived from {address}, which is not in Trusted Proxies. If that is your proxy, add it there.',
  trusted_proxy_missing_public: 'A proxy on a public address is not in Trusted Proxies. If it is yours, add its address there.',
  trusted_proxy_not_tested: NOT_TESTED,
  forwarded_headers_ok: 'Your proxy passes on the visitor address, HTTPS and the host name.',
  forwarded_headers_none_needed: 'Visitors connect directly, so no proxy headers are needed.',
  forwarded_headers_missing: 'Your proxy does not pass on visitor details. Make it send X-Forwarded-For and X-Forwarded-Proto.',
  forwarded_headers_no_visitor: 'Your proxy does not pass on the visitor address. Make it send X-Forwarded-For.',
  forwarded_headers_no_scheme: 'Your proxy does not tell Vibarr that visitors use HTTPS. Make it send X-Forwarded-Proto.',
  forwarded_headers_host_changed: 'Your proxy changes the host name. Make it pass on the Host header unchanged.',
  forwarded_headers_not_tested: NOT_TESTED,
  websocket_ok: 'Live connections get through.',
  websocket_blocked: 'Your proxy blocks WebSocket connections. Turn on WebSocket support in the proxy.',
  websocket_not_tested: NOT_TESTED,
  range_ok: 'Skipping works and videos are not held back. If live TV stops after about a minute, raise the read timeout in your proxy to 1 hour.',
  range_blocked: 'Your proxy removes Range requests, so skipping in videos does not work. Make it pass on the Range header.',
  range_buffered: 'Your proxy holds videos back before sending them. Turn off buffering in the proxy.',
  range_not_tested: NOT_TESTED,
  upload_limit_ok: 'Uploads of {tested_mb} MB get through.',
  upload_limit_low: 'Your proxy refuses uploads of {tested_mb} MB, so restoring a large backup fails. Raise the upload limit in the proxy, or restore at home.',
  upload_limit_cloudflare: 'Cloudflare usually refuses uploads above {limit_mb} MB. Restore large backups from your home network.',
  upload_limit_not_tested: NOT_TESTED,
  port_mapping_ok: 'Visitors from outside are arriving, so the way through your router works.',
  port_mapping_not_needed: 'You use a tunnel, so no router port needs to be open.',
  port_mapping_check_router: 'On your router, forward outside port {port} to your proxy, or to port {app_port} on this computer. Also allow it in the firewall.',
  port_mapping_unknown: 'Vibarr does not ask your router. If you open a port yourself, forward it to port {app_port} on this computer.',
  cgnat_not_a_problem: 'Nothing suggests that your internet provider keeps visitors out.',
  cgnat_shared_address: 'Your internet provider shares one address between several homes, so port forwarding cannot work. Use the secure tunnel instead.',
  cgnat_unknown: 'Look up the internet address in your router. If it starts with 10., 192.168., 172.16 to 172.31 or 100.64 to 100.127, port forwarding cannot work. Use the secure tunnel instead.',
  outside_evidence_ok: 'Last visit from outside: {time} ({kind}).',
  outside_evidence_old: ['Last visit from outside: {time} ({kind}). That is more than a week ago.', OPEN_ON_PHONE],
  outside_evidence_unsure: 'A visit came in through Cloudflare, but Vibarr cannot tell whether that device was at home or away.',
  outside_evidence_none: ['No visit from outside was seen yet.', OPEN_ON_PHONE],
};

export const CHECK_TITLES = {
  listen: 'Listening address',
  container: 'Container port',
  dns: 'Domain name',
  self_request: 'Public address test',
  tls: 'Security certificate',
  trusted_proxy: 'Proxy trust',
  forwarded_headers: 'Proxy headers',
  websocket: 'Live connection (WebSocket)',
  range: 'Skipping in videos',
  upload_limit: 'Upload size',
  port_mapping: 'Router port',
  cgnat: 'Internet provider',
  outside_evidence: 'Visits from outside',
};

export const STATE_VIEW = {
  reachable: { tone: 'green', title: 'Reachable from outside', text: 'People can open Vibarr from outside your home network.' },
  home_only: { tone: 'amber', title: 'Works at home only', text: 'Vibarr works in your home network, but not from outside.' },
  unreachable: { tone: 'red', title: 'Not reachable', text: 'Vibarr cannot be opened from outside. Fix the first problem below, then test again.' },
  unknown: { tone: 'plain', title: 'Not sure yet', text: 'There is no proof yet that Vibarr works from outside. Turn off Wi-Fi on your phone, open your public address, then test again.' },
};

export const STATUS_LABELS = { ok: 'OK', warn: 'Needs attention', fail: 'Failed', skip: 'Not tested' };

const GENERIC_TEXT = {
  ok: 'This check passed.',
  warn: 'This may cause trouble from outside. Look at this setting, then test again.',
  fail: 'This check found a problem. Look at this setting, then test again.',
  skip: 'This could not be checked from here.',
};

const VISIT_KINDS = {
  page: 'a web page',
  stream: 'a video',
  api: 'an app',
  test: 'a connection test',
};
const STATUS_RANK = { fail: 0, warn: 1, ok: 2, skip: 3 };
// Which cause to name first when several checks failed: the one that has to be fixed first.
const CAUSE_ORDER = [
  'listen', 'dns', 'cgnat', 'tls', 'self_request', 'trusted_proxy', 'forwarded_headers',
  'container', 'port_mapping', 'websocket', 'range', 'upload_limit', 'outside_evidence',
];
const PROXY_SETTING_KEYS = new Set(['trusted_proxy_missing', 'trusted_proxy_seen', 'trusted_proxy_missing_public']);
const TUNNEL_KEYS = new Set(['cgnat_shared_address', 'cgnat_unknown', 'dns_no_address', 'dns_private_address']);

function own(table, key) {
  return Object.hasOwn(table, key) ? table[key] : undefined;
}

function parseTime(value) {
  const ms = Date.parse(value || '');
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

/** Tidies the server answer: known states only, one row per check, problems first. */
export function normalizeReport(raw) {
  const seen = new Set();
  const checks = [];
  for (const c of Array.isArray(raw?.checks) ? raw.checks : []) {
    const id = String(c?.id || '');
    if (!id || seen.has(id)) continue;
    seen.add(id);
    checks.push({
      id,
      status: own(STATUS_RANK, c.status) === undefined ? 'skip' : c.status,
      detailKey: String(c.detail_key || ''),
      params: c.params && typeof c.params === 'object' ? c.params : {},
    });
  }
  checks.sort((a, b) => STATUS_RANK[a.status] - STATUS_RANK[b.status]);
  return {
    state: own(STATE_VIEW, raw?.state) ? raw.state : 'unknown',
    checkedAt: parseTime(raw?.checked_at),
    publicUrl: typeof raw?.public_url === 'string' ? raw.public_url : '',
    checks,
  };
}

export function checkTitle(id) {
  return own(CHECK_TITLES, id) || 'Other check';
}

/** The check to name in the banner, or null when the state needs no cause. */
export function leadCheck(report) {
  if (report?.state !== 'unreachable' && report?.state !== 'home_only') return null;
  const rank = (c) => {
    const i = CAUSE_ORDER.indexOf(c.id);
    return STATUS_RANK[c.status] * 100 + (i < 0 ? 99 : i);
  };
  const noAddress = report.checks.find((c) => c.detailKey === 'dns_no_address');
  if (noAddress && !report.checks.some((c) => c.status === 'fail')) return noAddress;
  const problems = report.checks.filter((c) => c.status === 'fail' || c.status === 'warn');
  return problems.sort((a, b) => rank(a) - rank(b))[0] || null;
}

/**
 * The plain sentence for one check. A key this page does not know, or one that arrives without
 * the values its sentence needs, gets the general line for its status.
 *
 * @param {{ status: string, detailKey: string, params: Record<string, any> }} check
 * @param {(text: string, values?: Record<string, any>) => string} tf
 * @param {(ms: number) => string} [formatAgo]
 */
export function checkLine(check, tf, formatAgo = (ms) => new Date(ms).toLocaleString()) {
  const generic = tf(own(GENERIC_TEXT, check.status) || GENERIC_TEXT.skip);
  const found = own(DETAIL_TEXT, check.detailKey);
  if (!found) return generic;
  const values = { ...check.params };
  const at = parseTime(values.at);
  if (at) values.time = formatAgo(at);
  if (values.kind) values.kind = tf(own(VISIT_KINDS, values.kind) || VISIT_KINDS.page);
  const parts = [found].flat();
  const needed = parts.join(' ').match(/\{\w+\}/g) || [];
  if (needed.some((p) => (values[p.slice(1, -1)] ?? '') === '')) return generic;
  return parts.map((p) => tf(p, values)).reduce((a, b) => a + (/[。．]$/.test(a) ? '' : ' ') + b);
}

/** A shortcut to the setting that fixes this check, or null. */
export function nextStep(check) {
  if (check.status === 'ok') return null;
  if (PROXY_SETTING_KEYS.has(check.detailKey)) return { label: 'Open Trusted Proxies', target: 'host-trusted-proxies' };
  if (TUNNEL_KEYS.has(check.detailKey)) return { label: 'Set up the secure tunnel', target: 'secure-tunnel-settings' };
  return null;
}
