// Minimal service worker: present for PWA installability only.
// No fetch handler — requests go straight to the network (a pass-through
// respondWith(fetch()) only added overhead).
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", event => event.waitUntil(self.clients.claim()));
