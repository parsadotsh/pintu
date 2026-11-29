// Session Gate service worker: shows push notifications and opens the
// approval page when one is tapped. No caching: the page needs the network
// anyway, and stale code would be worse than none.

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("push", (event) => {
  let m = {};
  try { m = event.data ? event.data.json() : {}; } catch { /* not JSON */ }
  const url = m.type === "request" && m.id ? "./?r=" + encodeURIComponent(m.id) : "./";
  // iOS requires every push to show a notification.
  event.waitUntil(self.registration.showNotification(m.title || "Session Gate", {
    body: m.body || "",
    tag: m.id || "session-gate",
    icon: "icon-192.png",
    badge: "icon-192.png",
    requireInteraction: m.type === "request",
    data: { url },
  }));
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const url = new URL(event.notification.data.url, self.registration.scope).href;
  event.waitUntil((async () => {
    const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    for (const w of windows) {
      if (w.url.startsWith(self.registration.scope) && "focus" in w) {
        await w.focus();
        return w.navigate(url);
      }
    }
    return self.clients.openWindow(url);
  })());
});
