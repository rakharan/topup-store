// SagaMeda service worker: cache-first for static assets only.
// Pages, /api/, /webhook/, /metrics always go to network — order state must stay
// live and cached HTML would carry stale CSRF tokens (403 on submit).
const VERSION = 'v1';
const STATIC_CACHE = 'static-' + VERSION;
const PRECACHE = [
  '/static/css/tailwind.css',
  '/static/css/style.css',
  '/static/css/theme.css',
  '/static/js/shared.js',
  '/static/favicon.svg',
  '/static/icons/icon-192.png',
  '/static/icons/icon-512.png',
];

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(STATIC_CACHE).then((cache) => cache.addAll(PRECACHE)).then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== STATIC_CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;

  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  if (!url.pathname.startsWith('/static/')) return;

  event.respondWith(
    caches.match(req).then((hit) => hit || fetch(req).then((res) => {
      if (res.ok) {
        const copy = res.clone();
        caches.open(STATIC_CACHE).then((cache) => cache.put(req, copy));
      }
      return res;
    }))
  );
});
