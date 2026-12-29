import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// Long-lived vendor/data chunks: each changes far less often than the app code, so a Vibarr
// upgrade usually only re-downloads the small app chunk while the browser keeps the rest cached.
function manualChunks(id) {
  const p = id.replace(/\\/g, '/');
  if (p.includes('/node_modules/')) {
    if (p.includes('/node_modules/hls.js/')) return 'vendor-hls';
    if (/\/node_modules\/(qrcode|pngjs|dijkstrajs|encode-utf8)\//.test(p)) return 'vendor-qrcode';
    if (p.includes('/node_modules/svelte/') || p.includes('/node_modules/esm-env/') || p.includes('/node_modules/clsx/')) {
      return 'vendor-svelte';
    }
    return 'vendor';
  }
  if (p.endsWith('/src/lib/i18n.svelte.js')) return 'i18n';
  if (/\/src\/lib\/(stores\/|api\/|connection\.svelte\.js$)/.test(p)) return 'app-core';
  if (/\/src\/components\/(UsersView|CloudflareGuide|SmartHuntSettingsView)\.svelte/.test(p)) return 'admin-views';
  if (/\/src\/components\/(DiscoverView|MediaDetailModal|PersonFilmographyModal|SupporterModal|HouseholdSwitcherModal|WelcomeOnboardingModal)\.svelte/.test(p)) return 'discover-household';
  const localeMatch = p.match(/\/src\/lib\/locales\/([a-z]{2}(?:-[A-Za-z]{2,4})?)\.js$/);
  if (localeMatch) return `locale-${localeMatch[1]}`;
  return undefined;
}

export default defineConfig({
  // Relative asset URLs keep the bundle working under any reverse-proxy subpath (e.g. /vibarr/).
  base: './',
  plugins: [svelte()],
  build: {
    outDir: '../internal/web/dist',
    emptyOutDir: true,
    chunkSizeWarningLimit: 800,
    rollupOptions: {
      output: {
        manualChunks,
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:9705',
      '/ping': 'http://127.0.0.1:9705',
    },
  },
});
