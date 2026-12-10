// src/api.js
let refreshPromise = null;

// Spring Security's CookieCsrfTokenRepository.withHttpOnlyFalse() writes a
// non-HttpOnly "XSRF-TOKEN" cookie (see CsrfCookieFilter.java) specifically so
// the frontend can read it and echo it back. Every unsafe request (anything
// but GET/HEAD/OPTIONS/TRACE) needs it in the "X-XSRF-TOKEN" header, or
// Spring's CsrfFilter rejects it with 403 before it even reaches the
// controller. Only the auth endpoints explicitly listed as
// ignoringRequestMatchers(...) in SecurityConfig are exempt.
function readCookie(name) {
  const match = document.cookie.match(new RegExp("(?:^|; )" + name + "=([^;]*)"));
  return match ? decodeURIComponent(match[1]) : null;
}

// Mirrors csrfExempt in platform-go/internal/gateway/gateway.go. There are no passwords any more:
// sign-in is POST /api/auth/otp/request then /api/auth/otp/verify (or a magic link, or Google/Microsoft).
const CSRF_EXEMPT_PATHS = [
  "/api/auth/otp/",
  "/api/auth/magic/confirm",
  "/api/auth/refresh",
  "/api/auth/logout",
];
const AUTH_PATHS = ["/api/auth/otp/", "/api/auth/refresh", "/api/auth/magic", "/api/auth/oidc/"];
const isAuthPath = (u) => AUTH_PATHS.some((p) => u.includes(p));

export const API_BASE = import.meta.env.VITE_API_BASE_URL ?? "https://api-stores.nsv.co.zw";

export async function apiFetch(url, options = {}) {
  const fullUrl = url.startsWith("http") ? url : `${API_BASE}${url}`;
  const method = (options.method || "GET").toUpperCase();
  const needsCsrf = !["GET", "HEAD", "OPTIONS", "TRACE"].includes(method)
    && !CSRF_EXEMPT_PATHS.some((p) => url.includes(p));

  const mergedOptions = {
    ...options,
    // The auth cookies (access_token/refresh_token/XSRF-TOKEN) are HttpOnly
    // or SameSite-scoped; without this the browser won't attach them, and
    // every request looks anonymous to the backend regardless of dev-proxy
    // same-origin setup.
    credentials: "include",
    headers: {
      "Content-Type": "application/json",
      ...(needsCsrf ? { "X-XSRF-TOKEN": readCookie("XSRF-TOKEN") || "" } : {}),
      // One key per user action. A retry of the same request (e.g. after a token refresh) replays the first
      // response instead of moving stock twice. See docs/FRONTEND_CHANGES.md.
      ...(needsCsrf ? { "Idempotency-Key": (crypto.randomUUID && crypto.randomUUID()) || String(Date.now()) + Math.random() } : {}),
      ...options.headers,
    },
  };

  if (mergedOptions.body && typeof mergedOptions.body === "object") {
    mergedOptions.body = JSON.stringify(mergedOptions.body);
  }

  let response = await fetch(fullUrl, mergedOptions);

  // Intercept 401 Unauthorized for token refresh
  if ((response.status === 401 || response.status === 403) && !isAuthPath(url)) {
    if (!refreshPromise) {
      refreshPromise = fetch(`${API_BASE}/api/auth/refresh`, { method: 'POST', credentials: 'include' }).finally(() => {
        refreshPromise = null;
      });
    }

    const refreshResponse = await refreshPromise;

    if (refreshResponse.ok) {
      // Token was successfully refreshed, retry the original request
      response = await fetch(fullUrl, mergedOptions);
    } else {
      // Refresh token is also expired or invalid, force logout/redirect
      if (window.location.pathname !== '/login') {
        window.location.href = '/login';
      }
    }
  }

  if (!response.ok) {
    if (response.status === 401 && !isAuthPath(url)) {
      if (window.location.pathname !== '/login') {
        window.location.href = '/login';
      }
    }
    const err = await response.json().catch(() => ({ message: response.statusText }));
    throw err;
  }

  // Return empty object on 204 No Content
  if (response.status === 204) return {};

  const contentType = response.headers.get("content-type");
  if (contentType && (contentType.includes("application/pdf") || contentType.includes("text/csv") || contentType.includes("application/octet-stream"))) {
    return response.blob();
  }

  const text = await response.text();
  if (!text) return {};
  try {
    return JSON.parse(text);
  } catch (e) {
    return text;
  }
}

export const qs = (params) => {
  const u = new URLSearchParams();
  Object.entries(params || {}).forEach(([k, v]) => { if (v !== undefined && v !== null && v !== "") u.set(k, v); });
  const s = u.toString();
  return s ? `?${s}` : "";
};

/** Fetch a PDF/CSV and hand it to the browser as a download. */
export async function downloadFile(url, filename) {
  const blob = await apiFetch(url);
  if (!(blob instanceof Blob)) throw new Error("The server did not return a file.");
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

/** Best human message from an API error body ({message}|{error}|{detail}). */
export const errText = (e) => (e && (e.message || e.error || e.detail)) || "Something went wrong. Please try again.";
