// app.js — Knowledge UI auth module (Task 4) + browse/search/read views (Task 5).
// marked global (loaded via /ui/vendor/marked.min.js): marked.parse(...)
// DOMPurify global (loaded via /ui/vendor/purify.min.js): DOMPurify.sanitize(...)

// renderMarkdown converts untrusted markdown to HTML and sanitizes it before
// it is ever assigned to innerHTML. Memory section content is attacker-
// controllable, so marked's output must pass through DOMPurify — otherwise an
// <img onerror>/<script>/javascript: payload stored in a section would execute
// in the reader's session (stored XSS, audit #3). Returns inert HTML.
function renderMarkdown(md) {
  return DOMPurify.sanitize(marked.parse(md || ""));
}

let CONFIG = null;
async function loadConfig() {
  if (!CONFIG) CONFIG = await (await fetch("/ui/config.json")).json();
  return CONFIG;
}

function b64url(bytes) {
  return btoa(String.fromCharCode(...new Uint8Array(bytes)))
    .replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}
async function sha256(s) {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s)));
}
function randomVerifier() {
  return b64url(crypto.getRandomValues(new Uint8Array(32)));
}

async function beginLogin() {
  const cfg = await loadConfig();
  const verifier = randomVerifier();
  const state = randomVerifier();
  sessionStorage.setItem("pkce_verifier", verifier);
  sessionStorage.setItem("oauth_state", state);
  const challenge = b64url(await sha256(verifier));
  const p = new URLSearchParams({
    response_type: "code",
    client_id: cfg.client_id,
    redirect_uri: cfg.redirect_uri,
    scope: "openid email",
    code_challenge: challenge,
    code_challenge_method: "S256",
    resource: cfg.resource,
    state,
  });
  window.location.href = `${cfg.issuer}/oauth/authorize?${p}`;
}

async function exchangeCode(code) {
  const cfg = await loadConfig();
  const verifier = sessionStorage.getItem("pkce_verifier");
  const body = new URLSearchParams({
    grant_type: "authorization_code",
    code,
    redirect_uri: cfg.redirect_uri,
    client_id: cfg.client_id,
    code_verifier: verifier,
    resource: cfg.resource,
  });
  const res = await fetch(`${cfg.issuer}/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body,
  });
  if (!res.ok) throw new Error("token exchange failed");
  const tok = await res.json();
  sessionStorage.setItem("access_token", tok.access_token);
  history.replaceState({}, "", "/ui/"); // strip ?code from the URL
}

// Call once on load: completes a redirect if ?code or ?error is present.
async function handleAuthRedirect() {
  const params = new URLSearchParams(window.location.search);
  if (params.has("error")) {
    const msg = params.get("error_description") || params.get("error");
    view.replaceChildren(el("p", { className: "state-msg state-err", textContent: `Login error: ${msg}` }));
    return;
  }
  if (params.has("code")) {
    const returnedState = params.get("state");
    const savedState = sessionStorage.getItem("oauth_state");
    if (returnedState !== savedState) {
      view.replaceChildren(el("p", { className: "state-msg state-err", textContent: "Login failed: state mismatch (possible CSRF)" }));
      return;
    }
    await exchangeCode(params.get("code"));
  }
}

async function apiFetch(path, opts = {}) {
  const token = sessionStorage.getItem("access_token");
  if (!token) { await beginLogin(); throw new Error("redirecting to login"); }
  const res = await fetch(`/api${path}`, {
    ...opts,
    headers: { ...(opts.headers || {}), Authorization: `Bearer ${token}` },
  });
  if (res.status === 401) { sessionStorage.removeItem("access_token"); await beginLogin(); throw new Error("re-auth"); }
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    const err = new Error(body.error || `HTTP ${res.status}`);
    err.status = res.status; // let callers distinguish 403 (e.g. non-admin) from other failures
    throw err;
  }
  if (res.status === 204 || res.headers.get("content-length") === "0") return null;
  const ct = res.headers.get("content-type") || "";
  return ct.includes("application/json") ? res.json() : null;
}

// ── Task 5: Browse / search / read views ─────────────────────────────────────

const view = document.getElementById("view");

function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  Object.assign(n, attrs);
  for (const k of kids) n.append(k);
  return n;
}

function fmtDate(iso) {
  if (!iso) return "";
  return new Date(iso).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
}

// relAge renders a compact relative age ("4h", "9d", "2mo", "1y") from an ISO
// timestamp — used on cards, section spines and the doc meta line.
function relAge(iso) {
  if (!iso) return "";
  const ms = Date.now() - new Date(iso).getTime();
  if (Number.isNaN(ms)) return "";
  const h = ms / 36e5;
  if (h < 1) return Math.max(1, Math.round(ms / 6e4)) + "m";
  if (h < 24) return Math.round(h) + "h";
  const d = Math.round(h / 24);
  if (d < 30) return d + "d";
  const mo = Math.round(d / 30);
  if (mo < 12) return mo + "mo";
  return Math.round(mo / 12) + "y";
}

// icon parses a trusted static SVG string (literals in THIS file only, never
// user data) into a detached node so it can be appended via el(). The SVG markup
// carries no inline styles or event handlers, so it satisfies the CSP.
function icon(svg) {
  const t = document.createElement("template");
  t.innerHTML = svg.trim();
  return t.content.firstChild;
}

const ICON_COPY = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg>';
const ICON_SHIELD = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3l7 3v5c0 4.4-3 7.6-7 9-4-1.4-7-4.6-7-9V6z"/></svg>';
const ICON_LOCK = '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="10.5" width="16" height="9.5" rx="2"/><path d="M8 10.5V7a4 4 0 0 1 8 0v3.5"/></svg>';
const ICON_WARN = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M10.3 3.9 2.4 18a2 2 0 0 0 1.7 3h15.8a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z"/><path d="M12 9v4M12 17h.01"/></svg>';
const ICON_INFO = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 8h.01M11 12h1v4h1"/></svg>';
const ICON_UPLOAD = '<svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3v12"/><path d="m7 10 5 5 5-5"/><path d="M5 21h14"/></svg>';
// Public wildcard (user:*) member icon — deliberately not a person.
const ICON_PUBLIC = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M2 12s3.5-6 10-6 10 6 10 6-3.5 6-10 6-10-6-10-6Z"/><circle cx="12" cy="12" r="2.5"/></svg>';
const ICON_PENCIL = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>';
const ICON_CHEV = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg>';
const DEFAULT_TENANT_ID = "00000000-0000-0000-0000-000000000001"; // the default pool — cannot be deleted

// ── Console chrome: theme + accent (client-only, localStorage-backed) ─────────
const _root = document.documentElement;
const SUN = '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/>';
const MOON = '<path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z"/>';

function applyTheme(t) {
  _root.setAttribute("data-theme", t);
  const ic = document.getElementById("theme-icon");
  if (ic) ic.innerHTML = t === "dark" ? MOON : SUN;
}

const ACCENT_HEX = { amber: "#f5b13d", green: "#4fd18b", cyan: "#49d4d4", violet: "#a78bfa", rose: "#f6799a" };
function applyAccent(a) {
  _root.setAttribute("data-accent", a);
  document.querySelectorAll(".sw").forEach((s) => s.setAttribute("aria-pressed", String(s.dataset.accent === a)));
}

// Apply the saved (or default) theme immediately, before the first dynamic paint.
applyTheme(localStorage.getItem("mem-theme") || "dark");

// wireChrome wires the static topbar controls once after auth: the swatch --c
// custom props (CSSOM — CSP forbids inline style attrs), the accent popover,
// the theme toggle, and the search-bar layout tweaks that the #q id-selector
// would otherwise override.
function wireChrome() {
  document.querySelectorAll(".sw").forEach((s) => {
    const hex = ACCENT_HEX[s.dataset.accent];
    if (hex) s.style.setProperty("--c", hex);
  });
  applyAccent(localStorage.getItem("mem-accent") || "amber");

  const themeBtn = document.getElementById("theme");
  if (themeBtn) themeBtn.addEventListener("click", () => {
    const next = _root.getAttribute("data-theme") === "dark" ? "light" : "dark";
    localStorage.setItem("mem-theme", next);
    applyTheme(next);
  });

  const accentBtn = document.getElementById("accent-btn");
  const accentPop = document.getElementById("accent-pop");
  if (accentBtn && accentPop) {
    const setPop = (open) => { accentPop.hidden = !open; accentBtn.setAttribute("aria-expanded", String(open)); };
    accentBtn.addEventListener("click", (e) => { e.stopPropagation(); setPop(accentPop.hidden); });
    document.querySelectorAll(".sw").forEach((s) => s.addEventListener("click", (e) => {
      e.stopPropagation();
      localStorage.setItem("mem-accent", s.dataset.accent);
      applyAccent(s.dataset.accent); // popover stays open — dismiss via outside-click / Escape
    }));
    document.addEventListener("click", (e) => { if (!accentPop.hidden && !accentPop.contains(e.target) && e.target !== accentBtn) setPop(false); });
    document.addEventListener("keydown", (e) => { if (e.key === "Escape") setPop(false); });
  }

  // #q's id-selector overrides the .searchbar input padding; restore room for the
  // mag icon and give the bar a sensible width — both via CSSOM (allowed).
  const sb = document.querySelector("#memsearch .searchbar");
  if (sb) { sb.style.flex = "1 1 auto"; sb.style.maxWidth = "640px"; }
  const q = document.getElementById("q");
  if (q) q.style.paddingLeft = "2.3rem";
}

// ── Segmented "rocker" controls ───────────────────────────────────────────────
// A .seg-thumb slides behind the active button. placeThumb positions it; snap
// (no animation) when first revealed, animate on click. Views render
// dynamically, so callers run initRockers + placeThumbsIn right after insert.
function placeThumb(seg, animate) {
  const thumb = seg.querySelector(".seg-thumb");
  const active = seg.querySelector("button.active");
  if (!thumb || !active || !seg.offsetParent) return; // hidden -> offsetParent null
  if (!animate) thumb.style.transition = "none";
  thumb.style.left = active.offsetLeft + "px";
  thumb.style.width = active.offsetWidth + "px";
  if (!animate) { void thumb.offsetWidth; thumb.style.transition = ""; }
}
// segmentedsIn returns rocker elements at OR under `elm`. Call sites pass either a
// standalone .segmented (tenant-scope, connect-method, new-tenant-type) or a
// container holding several (a rendered view / addform / fragment); querying only
// descendants misses a .segmented passed as `elm` itself. DocumentFragment has no
// classList, so guard it.
function segmentedsIn(elm) {
  const self = elm.classList && elm.classList.contains("segmented") ? [elm] : [];
  return self.concat(elm.querySelectorAll ? [...elm.querySelectorAll(".segmented")] : []);
}
function placeThumbsIn(elm, animate) {
  if (!elm) return;
  requestAnimationFrame(() => segmentedsIn(elm).forEach((s) => placeThumb(s, animate)));
}
// initRockers wires every not-yet-wired .segmented at or under `elm`: inserts the
// thumb and per-button activation. onChange(button, seg) fires after a click so
// callers can swap panels. Returns nothing; call placeThumbsIn to position.
function initRockers(elm, onChange) {
  if (!elm) return;
  segmentedsIn(elm).forEach((seg) => {
    if (seg._rockerReady) return;
    seg._rockerReady = true;
    seg.insertBefore(el("span", { className: "seg-thumb" }), seg.firstChild);
    seg.querySelectorAll("button").forEach((btn) => btn.addEventListener("click", () => {
      seg.querySelectorAll("button").forEach((x) => x.classList.toggle("active", x === btn));
      placeThumb(seg, true);
      if (onChange) onChange(btn, seg);
    }));
    placeThumb(seg, false);
  });
}
window.addEventListener("resize", () => document.querySelectorAll(".segmented").forEach((s) => placeThumb(s, false)));

// segActive returns the trimmed lowercased label of a rocker's active button.
function segActive(seg) {
  const b = seg && seg.querySelector("button.active");
  return b ? b.textContent.trim().toLowerCase() : "";
}

// ── Inline add/create forms ───────────────────────────────────────────────────
// wireAddToggle links an .add-toggle to its .addform: toggles [hidden] + .open,
// focuses the first field and positions rockers on show, resets a key-reveal on
// hide, and collapses on .af-cancel. opts.onOpen runs just before focus.
function wireAddToggle(toggle, form, opts = {}) {
  const resetKeyReveal = () => {
    const cfg = form.querySelector(".key-config"), rev = form.querySelector(".key-reveal");
    if (cfg && rev) { cfg.hidden = false; rev.hidden = true; }
  };
  toggle.addEventListener("click", () => {
    const show = form.hidden;
    form.hidden = !show;
    toggle.classList.toggle("open", show);
    if (show) {
      if (opts.onOpen) opts.onOpen();
      const i = form.querySelector("input,textarea,select"); if (i) i.focus();
      placeThumbsIn(form, false);
    } else resetKeyReveal();
  });
  form.querySelectorAll(".af-cancel").forEach((c) => c.addEventListener("click", (e) => {
    e.preventDefault(); form.hidden = true; toggle.classList.remove("open"); resetKeyReveal();
  }));
  return form;
}

// autoGrow makes a .sec-edit-ta (resize:none; overflow:hidden) grow to fit its
// content on focus and input.
function autoGrow(ta) {
  const fit = () => { ta.style.height = "auto"; ta.style.height = ta.scrollHeight + "px"; };
  ta.addEventListener("focus", fit);
  ta.addEventListener("input", fit);
  fit();
}

// ── Copy affordances ──────────────────────────────────────────────────────────

// flashCopy wires a copy-to-clipboard click on `btn`. getText() supplies the
// text (return null to abort silently — e.g. a missing source node or no
// secret). The label — a child .idtext if present, else the button itself —
// flashes `done` and toggles `addClass`, reverting to its original text after
// `ms`. With `onError`, a clipboard failure calls it and skips the flash;
// without one, failure is swallowed and the flash still runs (the copy-id /
// copy-code affordances' existing behavior). (R14)
function flashCopy(btn, getText, opts = {}) {
  const labelEl = btn.querySelector(".idtext") || btn;
  const { done = "copied ✓", ms = 1200, addClass = "copied", onError } = opts;
  const revert = opts.revert != null ? opts.revert : labelEl.textContent;
  btn.addEventListener("click", async () => {
    const text = getText();
    if (text == null) return;
    try {
      await navigator.clipboard.writeText(text);
    } catch (err) {
      if (onError) { onError(err); return; }
    }
    labelEl.textContent = done;
    if (addClass) btn.classList.add(addClass);
    setTimeout(() => { labelEl.textContent = revert; if (addClass) btn.classList.remove(addClass); }, ms);
  });
}

function shortId(s) {
  s = String(s || "");
  return s.length > 16 ? s.slice(0, 8) + "…" + s.slice(-4) : s;
}
// copyIdBtn copies `full` (a tenant id, endpoint URL — never a secret) and
// flashes "copied ✓". The full value lives in data-full; the label is elided.
function copyIdBtn(full, label, title) {
  const txt = el("span", { className: "idtext", textContent: label != null ? label : shortId(full) });
  const btn = el("button", { className: "copy-id", type: "button", title: title || "Copy" });
  btn.dataset.full = full;
  btn.append(txt, icon(ICON_COPY));
  flashCopy(btn, () => btn.dataset.full);
  return btn;
}
// copyCodeBtn copies the text of the sibling <pre> in its .codewrap parent.
function copyCodeBtn() {
  const btn = el("button", { className: "copy-code", type: "button", textContent: "copy" });
  flashCopy(btn, () => { const pre = btn.parentElement.querySelector("pre"); return pre ? pre.innerText : null; });
  return btn;
}

// wireDestructiveAction swaps `btn` for an inline confirm pair on click (armInlineConfirm),
// then runs `request` ({path, opts} for apiFetch, or an array run in order) and awaits onDone().
// On failure it restores `btn` and alerts `errorPrefix`. (R15)
function wireDestructiveAction(btn, { confirm: msg, request, onDone, errorPrefix = "Action failed" }) {
  btn.addEventListener("click", () => armInlineConfirm(btn, { msg, request, onDone, errorPrefix }));
}

// armInlineConfirm replaces a destructive button with an in-row [action][Cancel] pair.
// Cancel, Escape or a click outside reverts it; rows with hover-revealed actions get
// a `confirming` class so the pair stays put.
function armInlineConfirm(btn, { msg, request, onDone, errorPrefix = "Action failed" }) {
  const holder = btn.closest(".member-row, .key-row, .grant-row");
  const confirmBtn = el("button", { className: "btn btn--danger confirm-arm", type: "button", textContent: btn.textContent, title: msg || "" });
  const cancelBtn = el("button", { className: "btn", type: "button", textContent: "Cancel" });
  const cluster = el("span", { className: "confirm-inline" }, confirmBtn, cancelBtn);
  let settled = false;

  const onOutside = (e) => { if (!cluster.contains(e.target)) restore(); };
  const onKey = (e) => { if (e.key === "Escape") { e.preventDefault(); restore(); } };
  const cleanup = () => {
    document.removeEventListener("click", onOutside, true);
    document.removeEventListener("keydown", onKey, true);
    if (holder) holder.classList.remove("confirming");
  };
  function restore() {
    if (settled) return;
    settled = true;
    cleanup();
    if (cluster.isConnected) cluster.replaceWith(btn);
  }

  if (holder) holder.classList.add("confirming");
  btn.replaceWith(cluster);
  confirmBtn.focus();
  // Arm the dismiss listeners next tick so the click that opened this doesn't close it.
  setTimeout(() => {
    document.addEventListener("click", onOutside, true);
    document.addEventListener("keydown", onKey, true);
  }, 0);

  cancelBtn.addEventListener("click", restore);
  confirmBtn.addEventListener("click", async () => {
    if (settled) return;
    settled = true;
    cleanup();
    confirmBtn.disabled = true;
    cancelBtn.disabled = true;
    confirmBtn.textContent = "…";
    let succeeded = 0;
    try {
      for (const r of [].concat(request)) { await apiFetch(r.path, r.opts); succeeded++; }
      await onDone();
    } catch (err) {
      settled = false;
      if (cluster.isConnected) cluster.replaceWith(btn);
      alert(errorPrefix + ": " + err.message);
      // A partial multi-request failure changed server state; refresh so the row isn't stale.
      if (succeeded > 0 && succeeded < [].concat(request).length) {
        try { await onDone(); } catch (_) { /* refresh is best-effort */ }
      }
    }
  });
}

// gDot is the small status glow-dot inside a status .pill; its color is a token
// reference set via CSSOM (no CSS rule paints .pill .g).
function gDot(token) {
  const g = el("span", { className: "g" });
  g.style.background = `var(${token})`;
  return g;
}

// ── Navigation history ────────────────────────────────────────────────────────
// A stack of thunks that re-render the previous view. Drilling into a view
// pushes the way back; the back button pops and re-renders it. The two roots
// (browse, search results) reset the stack so back never escapes them.
const navStack = [];
function goBack() {
  (navStack.pop() || renderBrowse)();
}
// backButton returns a ← back control with the given label and click handler.
// Used by every drill-in view's header (R16).
function backButton(label, onClick) {
  const b = el("button", { className: "back", type: "button", textContent: label });
  b.addEventListener("click", onClick);
  return b;
}

// ── Document view ─────────────────────────────────────────────────────────────

// splitFrontmatter separates a leading YAML frontmatter block (delimited by a
// pair of "---" fence lines) from the markdown body. Returns the raw
// frontmatter text (without the fences) and the body. If there is no opening
// fence on the first line, or no closing fence, the whole input is the body.
function splitFrontmatter(content) {
  const text = content || "";
  const lines = text.split("\n");
  if (lines[0].trim() !== "---") return { frontmatter: "", body: text };
  for (let i = 1; i < lines.length; i++) {
    if (lines[i].trim() === "---") {
      return {
        frontmatter: lines.slice(1, i).join("\n"),
        body: lines.slice(i + 1).join("\n").replace(/^\n+/, ""),
      };
    }
  }
  return { frontmatter: "", body: text };
}

// inlineEdit turns a display element (h1/h2/placeholder) into a click-to-edit
// single-line field: click -> input prefilled with `current`; blur -> if the
// value changed, await onSave(value); Escape -> cancel. onSave returns the
// value to display (e.g. the server's canonical value). Same blur-commit model
// as section content editing.
function inlineEdit(displayEl, current, onSave) {
  displayEl.classList.add("editable-text");
  displayEl.title = "Click to edit";
  displayEl.addEventListener("click", () => {
    const input = el("input", { className: "inline-edit-input", value: current || "", type: "text" });
    let settled = false;

    async function commit() {
      if (settled) return;
      settled = true;
      const next = input.value;
      if (next === (current || "")) { input.replaceWith(displayEl); return; }
      try {
        const shown = await onSave(next);
        current = shown != null ? shown : next;
        displayEl.textContent = current || displayEl.dataset.placeholder || "";
        displayEl.classList.toggle("placeholder", !current);
        input.replaceWith(displayEl);
      } catch (err) {
        settled = false;
        alert("Save failed: " + err.message);
        input.focus();
      }
    }

    input.addEventListener("blur", commit);
    input.addEventListener("keydown", (e) => {
      if (e.key === "Escape") { e.preventDefault(); settled = true; input.replaceWith(displayEl); }
      if (e.key === "Enter") { e.preventDefault(); input.blur(); }
    });

    displayEl.replaceWith(input);
    input.focus();
    input.select();
  });
}

// Build a single section container. The read view renders frontmatter as a dim
// metadata block and the body as markdown. Clicking the read view (for
// editable sections) swaps it for a textarea; blurring it saves and returns to
// the read view. expired sections show a preview and can only be
// verified, not edited.
function sectionEl(doc, s, readOnly = false) {
  const container = el("div", { className: "sec" });
  const editable = s.status !== "expired";

  // Heading — editable (verified) or plain (withheld). Empty editable headings
  // get a faint "add heading" placeholder.
  const head = el("div", { className: "sec-head" });
  let headingEl;
  if (editable && !readOnly) {
    headingEl = el("h2", { className: "sec-h editable" + (s.heading ? "" : " placeholder"), textContent: s.heading || "Add heading…", title: "Click to edit" });
    headingEl.dataset.placeholder = "Add heading…";
    inlineEdit(headingEl, s.heading || "", async (heading) => {
      const updated = await apiFetch("/sections/" + s.id, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ heading }),
      });
      s.heading = updated.heading || "";
      return s.heading;
    });
  } else {
    headingEl = el("h2", { className: "sec-h", textContent: s.heading || "" });
  }
  head.append(headingEl);
  const ageIso = s.verified_at || s.updated_at;
  const age = relAge(ageIso);
  if (age) {
    head.append(el("div", { className: "sec-meta" },
      el("span", { className: "age", title: (s.verified_at ? "Verified " : "Edited ") + (fmtDate(ageIso) || ""), textContent: age + " ago" })));
  }
  container.append(head);

  // expired — content withheld past its expiration age; only "Mark verified"
  // (POST /sections/{id}/verify) unlocks editing. The .md-withheld child drives
  // the amber spine via .sec:has(.md-withheld)::before.
  if (!editable) {
    const withheld = el("div", { className: "md-withheld" });
    const heading = (s.heading || "").trim();
    const previewText = (s.preview && s.preview !== heading)
      ? s.preview
      : "Content withheld — this section is past its expiration age and stays locked until verified against source.";
    withheld.append(el("p", { textContent: previewText }));
    const verifyBtn = el("button", { className: "btn btn--primary", type: "button", textContent: "Mark verified" });
    verifyBtn.addEventListener("click", async () => {
      verifyBtn.disabled = true;
      try {
        await apiFetch("/sections/" + s.id + "/verify", { method: "POST" });
        showDocument(doc.id); // re-render: the section is now editable
      } catch (err) {
        verifyBtn.disabled = false;
        alert("Verify failed: " + err.message);
      }
    });
    if (!readOnly) withheld.append(el("div", { className: "withheld-actions" }, verifyBtn));
    container.append(withheld);
    return container;
  }

  // Verified prose — click-to-edit; blur commits PATCH content. The .prose.editable
  // child drives the green spine via .sec:has(.prose.editable)::before.
  const prose = el("div", readOnly ? { className: "prose readonly" } : { className: "prose editable", title: "Click to edit" });
  function renderRead() {
    prose.replaceChildren();
    const { frontmatter, body } = splitFrontmatter(s.content);
    if (frontmatter) prose.append(el("div", { className: "frontmatter", textContent: frontmatter }));
    const bodyDiv = el("div", { className: "md-body" });
    bodyDiv.innerHTML = renderMarkdown(body);
    prose.append(bodyDiv);
  }
  renderRead();

  function enterEdit() {
    if (prose.dataset.editing) return;
    prose.dataset.editing = "1";
    const ta = el("textarea", { className: "sec-edit-ta", value: s.content || "" });
    let settled = false;
    async function commit() {
      if (settled) return;
      settled = true;
      if (ta.value === (s.content || "")) { delete prose.dataset.editing; ta.replaceWith(prose); return; }
      try {
        const result = await apiFetch("/sections/" + s.id, {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ content: ta.value }),
        });
        s.content = result.content;
        delete prose.dataset.editing;
        renderRead();
        ta.replaceWith(prose);
      } catch (err) {
        settled = false; // keep editing so the user can retry
        alert("Save failed: " + err.message);
        ta.focus();
      }
    }
    function cancel() { if (settled) return; settled = true; delete prose.dataset.editing; ta.replaceWith(prose); }
    ta.addEventListener("blur", commit);
    ta.addEventListener("keydown", (e) => { if (e.key === "Escape") { e.preventDefault(); cancel(); } });
    prose.replaceWith(ta);
    autoGrow(ta);
    ta.focus();
  }
  if (!readOnly) {
    prose.addEventListener("click", (e) => {
      if (e.target.closest("a")) return; // let links work normally
      enterEdit();
    });
  }
  container.append(prose);
  return container;
}

// ── Changes (mutation history) view ─────────────────────────────────────────
// Op → node/pill color + pill label. --op drives the timeline node, op pill and
// card-hover glow; colors resolve through the shared palette tokens.
const OP_META = {
  create: { color: "var(--ok)", label: "create" },
  update_section: { color: "var(--cool)", label: "edit section" },
  update_title: { color: "var(--violet)", label: "rename" },
  delete_section: { color: "var(--danger)", label: "delete section" },
  delete_document: { color: "var(--danger)", label: "delete document" },
};
// Filter-chip key → the op_types it shows (update_section + update_title = edited).
const FILTER_OPS = {
  created: ["create"],
  edited: ["update_section", "update_title"],
  deleted: ["delete_section", "delete_document"],
};
const CHG_FILTERS = [
  { key: "all", label: "all" },
  { key: "created", label: "created", color: "var(--ok)" },
  { key: "edited", label: "edited", color: "var(--cool)" },
  { key: "deleted", label: "deleted", color: "var(--danger)" },
];

// currentIdentity decodes the JWT access token the UI already holds to learn the
// signed-in subject/email — used only to mark a change "(you)". Returns null for
// an opaque/unparseable token; no extra endpoint is called.
let _identity;
function currentIdentity() {
  if (_identity !== undefined) return _identity;
  _identity = null;
  const parts = (sessionStorage.getItem("access_token") || "").split(".");
  if (parts.length === 3) {
    try {
      let s = parts[1].replace(/-/g, "+").replace(/_/g, "/");
      while (s.length % 4) s += "=";
      const p = JSON.parse(atob(s));
      _identity = { subject: p.sub || null, email: p.email || null };
    } catch (e) { _identity = null; }
  }
  return _identity;
}

// parseBefore returns the parsed `before` snapshot (shape varies by op_type), or
// null when absent/malformed. The wire value is a JSON string.
function parseBefore(entry) {
  if (!entry || !entry.before) return null;
  try { return JSON.parse(entry.before); } catch (e) { return null; }
}

// sectionText renders a heading+content pair as diffable text ("## H\ncontent").
function sectionText(heading, content) {
  const c = content || "";
  return heading ? "## " + heading + "\n" + c : c;
}

// buildDocText renders a whole document (title + sections) as diffable text.
function buildDocText(title, sections) {
  const parts = [];
  if (title) parts.push("# " + title);
  for (const s of sections || []) parts.push(sectionText(s.heading, s.content));
  return parts.join("\n");
}

function splitLines(text) {
  const s = text || "";
  if (s === "") return [];
  const lines = s.split("\n");
  if (lines.length > 1 && lines[lines.length - 1] === "") lines.pop();
  return lines;
}

// lineDiff is a hand-rolled LCS line diff → ordered {type:ctx|add|del,text} rows.
function lineDiff(before, after) {
  const a = splitLines(before), b = splitLines(after);
  const n = a.length, m = b.length;
  const dp = Array.from({ length: n + 1 }, () => new Array(m + 1).fill(0));
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      dp[i][j] = a[i] === b[j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1]);
    }
  }
  const out = [];
  let i = 0, j = 0;
  while (i < n && j < m) {
    if (a[i] === b[j]) { out.push({ type: "ctx", text: a[i] }); i++; j++; }
    else if (dp[i + 1][j] >= dp[i][j + 1]) { out.push({ type: "del", text: a[i] }); i++; }
    else { out.push({ type: "add", text: b[j] }); j++; }
  }
  while (i < n) out.push({ type: "del", text: a[i++] });
  while (j < m) out.push({ type: "add", text: b[j++] });
  return out;
}

// diffEl builds a .diff block: a .hunk header + one .line per diff row.
function diffEl(hunk, lines) {
  const d = el("div", { className: "diff" }, el("div", { className: "hunk", textContent: hunk }));
  for (const ln of lines) {
    const g = ln.type === "add" ? "+" : ln.type === "del" ? "-" : " ";
    d.append(el("div", { className: "line " + ln.type },
      el("span", { className: "g", textContent: g }),
      el("span", { textContent: ln.text })));
  }
  return d;
}

// afterSection reconstructs a section's post-edit text: the `before` of the next
// NEWER update_section for the same section, else the live section, else "" (the
// section was deleted later). entries are newest-first.
function afterSection(entry, idx, entries, doc) {
  for (let j = idx - 1; j >= 0; j--) {
    const e = entries[j];
    if (e.op_type === "update_section" && e.section_id === entry.section_id) {
      const nb = parseBefore(e);
      return sectionText(nb && nb.heading, nb && nb.content);
    }
  }
  const live = (doc.sections || []).find((s) => s.id === entry.section_id);
  return live ? sectionText(live.heading, live.content) : "";
}

// afterTitle reconstructs the post-rename title: next newer update_title's
// `before`, else the live title.
function afterTitle(idx, entries, doc) {
  for (let j = idx - 1; j >= 0; j--) {
    if (entries[j].op_type === "update_title") {
      const nb = parseBefore(entries[j]);
      return (nb && nb.title) || "";
    }
  }
  return doc.title || "";
}

// diffFor builds the diff body for one entry, reconstructing before→after per
// op_type. Returns null when there is nothing truthful to show (a create with
// later edits shows no fabricated body).
function diffFor(entry, idx, entries, doc) {
  const b = parseBefore(entry);
  const h = b && b.heading;
  switch (entry.op_type) {
    case "update_section":
      return diffEl("@@ " + (h || "section") + " @@", lineDiff(sectionText(h, b && b.content), afterSection(entry, idx, entries, doc)));
    case "delete_section":
      return diffEl("@@ " + (h || "section") + " @@", lineDiff(sectionText(h, b && b.content), ""));
    case "update_title":
      return diffEl("@@ title @@", lineDiff((b && b.title) || "", afterTitle(idx, entries, doc)));
    case "delete_document":
      return diffEl("@@ deleted document @@", lineDiff(buildDocText(b && b.title, b && b.sections), ""));
    case "create": {
      if (entries.length !== 1) return null;
      const txt = buildDocText(doc.title, doc.sections);
      return txt ? diffEl("@@ new document @@", lineDiff("", txt)) : null;
    }
    default:
      return null;
  }
}

function headingBold(heading) {
  return el("b", { textContent: heading ? "## " + heading : "section" });
}

// targetEl builds the .target line naming what changed.
function targetEl(entry) {
  const b = parseBefore(entry);
  const t = el("div", { className: "target" });
  switch (entry.op_type) {
    case "update_section":
      t.append(document.createTextNode("edited "), headingBold(b && b.heading)); break;
    case "delete_section":
      t.append(document.createTextNode("removed section "), headingBold(b && b.heading)); break;
    case "update_title":
      t.append(document.createTextNode("changed the document title")); break;
    case "create":
      t.append(document.createTextNode("created the document")); break;
    case "delete_document": {
      const n = b && b.sections ? b.sections.length : 0;
      t.append(document.createTextNode("deleted the document" + (n ? " · " + n + " section" + (n === 1 ? "" : "s") : ""))); break;
    }
    default:
      return null;
  }
  return t;
}

// whenText: compact relative age plus an absolute date, matching the doc meta.
function whenText(iso) {
  const rel = relAge(iso), abs = fmtDate(iso);
  if (rel && abs) return rel + " ago · " + abs;
  return abs || (rel ? rel + " ago" : "");
}

// historyCard builds one .chg: op-colored node + attributed card + diff body.
function historyCard(entry, idx, entries, doc) {
  const m = OP_META[entry.op_type] || { color: "var(--accent)", label: entry.op_type };
  const chg = el("div", { className: "chg" });
  chg.style.setProperty("--op", m.color);
  chg.append(el("span", { className: "node" }));

  const identity = entry.actor_email || entry.actor_subject || "";
  const local = (entry.actor_email || "").replace(/@.*/, "");
  const name = local || entry.actor_subject || "unknown";
  const avatar = el("span", { className: "avatar", textContent: (local || name).slice(0, 2).toUpperCase() || "?" });
  avatar.style.setProperty("--av", tenantColor(identity));

  const nm = el("span", { className: "nm", textContent: name });
  const me = currentIdentity();
  if (me && ((entry.actor_email && entry.actor_email === me.email) || (entry.actor_subject && entry.actor_subject === me.subject))) {
    nm.append(document.createTextNode(" "), el("span", { className: "you", textContent: "(you)" }));
  }
  const who = el("span", { className: "who" }, nm);
  if (entry.actor_email) who.append(el("small", { textContent: entry.actor_email }));

  const head = el("div", { className: "card-head" }, avatar, who,
    el("span", { className: "op", textContent: m.label }),
    el("span", { className: "when", textContent: whenText(entry.created_at) }));
  const card = el("div", { className: "card" }, head);
  const tgt = targetEl(entry);
  if (tgt) card.append(tgt);
  const diff = diffFor(entry, idx, entries, doc);
  if (diff) card.append(diff);
  chg.append(card);
  return chg;
}

// renderTimeline (re)draws the cards under the active op filter. idx stays the
// entry's index in the FULL newest-first array so reconstruction is correct.
function renderTimeline(timeline, doc, entries, filter) {
  timeline.replaceChildren();
  const ops = FILTER_OPS[filter];
  entries.forEach((entry, idx) => {
    if (ops && !ops.includes(entry.op_type)) return;
    timeline.append(historyCard(entry, idx, entries, doc));
  });
}

function buildFilterChips(entries, timeline, doc) {
  const wrap = el("div", { className: "filterchips" });
  const btns = [];
  for (const f of CHG_FILTERS) {
    const b = el("button", { className: "fchip" + (f.key === "all" ? " on" : ""), type: "button" });
    if (f.color) { const g = el("span", { className: "g" }); g.style.background = f.color; b.append(g); }
    b.append(document.createTextNode(f.label));
    b.addEventListener("click", () => {
      btns.forEach((x) => x.classList.remove("on"));
      b.classList.add("on");
      renderTimeline(timeline, doc, entries, f.key);
    });
    btns.push(b);
    wrap.append(b);
  }
  return wrap;
}

// renderHistory fills the Changes panel: summary + filter chips + timeline, or a
// quiet empty state (history is toggle-gated, so [] is the normal case).
function renderHistory(panel, doc, entries) {
  panel.replaceChildren();
  if (!entries.length) {
    panel.append(el("p", { className: "state-msg", textContent: "No changes recorded for this document." }));
    return;
  }
  const contributors = new Set(entries.map((e) => e.actor_email || e.actor_subject)).size;
  const summary = el("span", { className: "chg-summary" },
    el("b", { className: "tnum", textContent: String(entries.length) }),
    document.createTextNode(" change" + (entries.length === 1 ? "" : "s") + " · "),
    el("b", { className: "tnum", textContent: String(contributors) }),
    document.createTextNode(" contributor" + (contributors === 1 ? "" : "s")));
  panel.append(el("div", { className: "chg-headrow" }, summary,
    el("span", { className: "who-scope", textContent: "newest first" })));
  const timeline = el("div", { className: "timeline" });
  panel.append(buildFilterChips(entries, timeline, doc), timeline);
  renderTimeline(timeline, doc, entries, "all");
}

// loadHistory lazily fetches the doc's mutation history on first Changes open and
// fills the tab count. [] is the common (toggle-off) case, not an error.
async function loadHistory(doc, panel, countEl) {
  panel.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  let entries;
  try {
    entries = (await apiFetch("/documents/" + doc.id + "/history")) || [];
  } catch (err) {
    panel.replaceChildren(el("p", { className: "state-msg", textContent: "Couldn't load changes: " + err.message }));
    return;
  }
  if (countEl && entries.length) countEl.textContent = String(entries.length);
  renderHistory(panel, doc, entries);
}

// EDGE_LABELS reads an edge from this document's point of view: [outgoing, incoming].
const EDGE_LABELS = {
  continues_from: ["continues from", "continues to"],
  supersedes: ["supersedes", "superseded by"],
  derived_from: ["derived from", "source of"],
  includes: ["includes", "included in"],
  depends_on: ["depends on", "required by"],
  relates_to: ["relates to", "relates to"],
};

function edgeLabel(e) {
  const incoming = e.direction === "incoming";
  const pair = EDGE_LABELS[e.edge_type];
  if (pair) return pair[incoming ? 1 : 0];
  const name = (e.edge_type || "link").replace(/_/g, " ");
  return incoming ? `${name} (from)` : name;
}

// tenantTag renders the owner dot + name; a shared document takes the shared accent.
function tenantTag(id, name, shared) {
  const tag = el("span", { className: "tenant-tag" }, el("span", { className: "dot" }), document.createTextNode(name || id));
  tag.style.setProperty("--tc", shared ? "var(--shared)" : tenantColor(id));
  return tag;
}

// shareCount is the number of people the caller has shared a document with (0 for none).
function shareCount(docId) {
  const o = outgoingById.get(docId);
  return o ? o.grants.length : 0;
}

// docHeader builds the borderless header: title + one status line, with a chevron
// (the only toggle) that opens a labelled details panel. Collapsed by default.
function docHeader(doc, share, readOnly) {
  const head = el("div", { className: "doc-head" });
  const grants = share ? [] : (outgoingById.get(doc.id) || { grants: [] }).grants;

  const titleEl = el("h1", { className: "doc-title" + (readOnly ? "" : " editable"), textContent: doc.title || doc.slug || "" });
  if (!readOnly) {
    inlineEdit(titleEl, doc.title || "", async (title) => {
      const updated = await apiFetch("/documents/" + doc.id, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ title }),
      });
      doc.title = updated.title;
      return updated.title;
    });
  }

  const meta = el("div", { className: "doc-meta" });
  if (doc.tenant_id) meta.append(tenantTag(doc.tenant_id, doc.tenant_name, !!share));
  if (doc.doc_type) meta.append(el("span", { className: "pill", textContent: doc.doc_type }));
  if (share) meta.append(el("span", { className: "pill pill--guest", textContent: "shared · " + share.relation }));
  else if (grants.length) meta.append(el("span", { className: "pill pill--guest", textContent: "shared with " + grants.length }));
  if (doc.expires_in_days != null) {
    meta.append(el("span", { className: "pill pill--warn", textContent: `expires in ${doc.expires_in_days} day${doc.expires_in_days === 1 ? "" : "s"}` }));
  }

  const chev = el("button", { className: "doc-chev", type: "button", title: "Show details" }, icon(ICON_CHEV));
  chev.setAttribute("aria-expanded", "false");
  chev.setAttribute("aria-label", "Show details");
  head.append(el("div", { className: "doc-head-row" }, el("div", { className: "doc-head-main" }, titleEl, meta), chev));

  const details = el("div", { className: "doc-details" });
  details.hidden = true;
  const row = (label, ...kids) => details.append(el("span", { className: "eyebrow", textContent: label }), el("div", { className: "doc-detail-val" }, ...kids));

  const prefix = [doc.category, doc.subcategory].filter(Boolean).join("/");
  row("path", el("span", { className: "mem-path" }, document.createTextNode(prefix ? prefix + " · " : ""), el("b", { textContent: doc.slug || "" })));
  if (doc.updated_at) row("edited", el("span", { className: "mono", textContent: relAge(doc.updated_at) + " ago" }));
  if (share) {
    row("shared with", el("span", { className: "mono shared-note", textContent: `shared by ${doc.tenant_name || doc.tenant_id} · ${share.relation}` }));
  } else if (grants.length) {
    row("shared with", ...grants.map((g) => el("div", { className: "mono shared-note", textContent: `${g.email} · ${g.relation}` })));
  }
  // Typed edges (edges-on-read), display-only: an edge carries path/title but no id.
  if (Array.isArray(doc.edges) && doc.edges.length) {
    row("links", ...doc.edges.map((e) => {
      const lrow = el("div", { className: "doc-link-row" }, el("span", { className: "pill", textContent: edgeLabel(e) }), el("b", { className: "mono", textContent: e.path || "" }));
      if (e.title) lrow.append(el("span", { className: "muted", textContent: e.title }));
      if (e.archived) lrow.append(el("span", { className: "pill pill--danger", textContent: "archived" }));
      return lrow;
    }));
  }
  head.append(details);

  chev.addEventListener("click", () => {
    const open = details.hidden;
    details.hidden = !open;
    head.classList.toggle("open", open);
    chev.setAttribute("aria-expanded", String(open));
    const label = open ? "Hide details" : "Show details";
    chev.title = label;
    chev.setAttribute("aria-label", label);
  });
  return head;
}

// docDeleteButton is the Delete for tenant managers, placed at the end of the tabs row.
function docDeleteButton(doc) {
  const delBtn = el("button", { textContent: "Delete", className: "btn btn--danger", type: "button", title: "Delete document" });
  wireDestructiveAction(delBtn, {
    confirm: "Delete this document?",
    request: { path: "/documents/" + doc.id, opts: { method: "DELETE" } },
    onDone: renderBrowse,
    errorPrefix: "Delete failed",
  });
  return delBtn;
}

async function showDocument(id) {
  const seq = ++_renderSeq;
  view.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  let doc;
  try {
    [doc] = await Promise.all([apiFetch(`/documents/${id}`), loadShared()]);
  } catch (err) {
    if (seq !== _renderSeq) return; // a newer render superseded us — stay silent
    showError(err);
    return;
  }
  if (seq !== _renderSeq) return; // discard: navigated away during the fetch (B7)
  view.replaceChildren();

  view.append(backButton("← Memories", goBack));

  // share is set when the doc reaches the caller only through a per-document grant:
  // viewers get no edit controls, editors edit but never delete.
  const share = sharedById.get(doc.id);
  const readOnly = !!share && share.relation !== "editor";
  view.append(docHeader(doc, share, readOnly));

  const sections = doc.sections || [];
  const needing = sections.filter((s) => s.status === "needs_verification" || s.status === "expired").length;

  // Sub-tabs: Document (live sections, active by default) and Changes (mutation
  // history, lazy-loaded on first open). Both panels live here; one is shown.
  const docPanel = el("div", { className: "tab-panel doc-stack" });
  const changesPanel = el("div", { className: "tab-panel", hidden: true });
  const body = el("div", { className: "doc-body" });

  // Advisory depends_on nudge: a dependency's content changed; re-verify to clear.
  if (doc.review_pending) {
    const rnotice = el("div", { className: "doc-notice" }, icon(ICON_WARN));
    rnotice.append(el("span", {},
      document.createTextNode("review — "),
      el("b", { textContent: doc.review_reason || "a dependency" }),
      document.createTextNode(" changed")));
    docPanel.append(rnotice);
  }

  if (needing) {
    const notice = el("div", { className: "doc-notice" }, icon(ICON_WARN));
    notice.append(el("span", {},
      el("b", { textContent: `${needing} of ${sections.length} section${sections.length === 1 ? "" : "s"}` }),
      document.createTextNode(" need" + (needing === 1 ? "s" : "") + " verification.")));
    const review = el("button", { className: "linklike", type: "button", textContent: "Review ↓" });
    review.addEventListener("click", () => { const w = body.querySelector(".md-withheld"); if (w) w.scrollIntoView({ behavior: "smooth", block: "center" }); });
    notice.append(review);
    docPanel.append(notice);
  }

  // Same-type siblings the expiry sweep will evict within 7 days.
  if (Array.isArray(doc.type_expiring_soon) && doc.type_expiring_soon.length) {
    const soon = doc.type_expiring_soon;
    const snotice = el("div", { className: "doc-notice" }, icon(ICON_WARN));
    snotice.append(el("span", {},
      el("b", { textContent: `${soon.length}` }),
      document.createTextNode(" "),
      el("code", { textContent: doc.doc_type || "doc" }),
      document.createTextNode(` doc${soon.length === 1 ? "" : "s"} expire within 7 days`)));
    docPanel.append(snotice);
    const list = el("ul", { className: "expiring-list" });
    for (const e of soon) {
      list.append(el("li", {},
        el("b", { textContent: e.path || "" }),
        document.createTextNode(` — ${e.expires_in_days}d`)));
    }
    docPanel.append(list);
  }

  body.append(el("div", { className: "sec-head-row" }, el("span", { className: "eyebrow", textContent: "sections · " + sections.length })));
  for (const s of sections) body.append(sectionEl(doc, s, readOnly));
  docPanel.append(body);

  const chgCount = el("span", { className: "c tnum" });
  const docBtn = el("button", { className: "active", type: "button", textContent: "Document" });
  const chgBtn = el("button", { type: "button" }, document.createTextNode("Changes"), chgCount);
  let historyLoaded = false;
  const rocker = el("div", { className: "segmented" }, docBtn, chgBtn);
  const tabsRow = el("div", { className: "doc-tabs" }, rocker);
  const canManage = writableTenants.some((w) => w.tenant.id === doc.tenant_id);
  if (!share && canManage) tabsRow.append(docDeleteButton(doc));
  view.append(tabsRow, docPanel, changesPanel);
  initRockers(view, (btn) => {
    const onChanges = btn === chgBtn;
    docPanel.hidden = onChanges;
    changesPanel.hidden = !onChanges;
    if (onChanges && !historyLoaded) { historyLoaded = true; loadHistory(doc, changesPanel, chgCount); }
  });
  placeThumbsIn(view, false);
}

// ── Search results view ───────────────────────────────────────────────────────

function renderSearchResults(results) {
  view.replaceChildren();
  view.append(...memHead());
  const chips = scopeChips();
  if (chips) view.append(chips);
  results = results.filter((r) => scopeShows(sharedById.has(r.document_id)));
  if (!results.length) {
    view.append(el("p", { className: "state-msg", textContent: "no results" }));
    return;
  }
  const legend = buildLegend(results);
  if (legend) view.append(legend);
  const list = el("div", { className: "mem-list" });
  for (const r of results) {
    const share = sharedById.get(r.document_id);
    list.append(memCard({
      shared: share && share.relation,
      sharedWith: shareCount(r.document_id),
      pathPrefix: [r.category, r.subcategory].filter(Boolean).join("/"),
      pathBold: r.slug,
      title: r.doc_title,
      tenantId: r.tenant_id,
      tenantName: r.tenant_name,
      status: r.status,
      verifiedAt: r.verified_at,
      dormant: r.dormant,
      archivesInDays: r.archives_in_days,
      onClick: () => { navStack.push(() => renderSearchResults(results)); showDocument(r.document_id); },
    }));
  }
  view.append(list);
}

// ── Browse (index) view ───────────────────────────────────────────────────────

async function renderBrowse() {
  const seq = ++_renderSeq;
  navStack.length = 0; // root view — clear history
  view.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  // A freshly-bootstrapped tenant with zero documents can yield JSON null here
  // (and older servers still do); coerce to [] so we never iterate a non-array.
  const tf = memFilter ? `&tenant_id=${encodeURIComponent(memFilter.id)}` : "";
  const [idx] = await Promise.all([apiFetch(`/index?depth=summary${tf}`), loadShared()]);
  if (seq !== _renderSeq) return; // discard stale render (B7)
  // Buckets of a tenant the caller reaches only through grants are replaced by the
  // per-document shared cards below.
  if (!sharedDocs.length) memScope = "all";
  const sharedTenants = new Set(sharedDocs.map((d) => d.tenant_id));
  const entries = (idx || []).filter((e) => !sharedTenants.has(e.tenant_id));
  const sharedShown = !memFilter && scopeShows(true) ? sharedDocs : [];
  const entriesShown = scopeShows(false) ? entries : [];
  view.replaceChildren();
  view.append(...memHead());
  const chips = scopeChips();
  if (chips) view.append(chips);

  if (!entriesShown.length && !sharedShown.length) {
    view.append(el("p", {
      className: "state-msg",
      textContent: "No memories yet — import an archive from a tenant's page (Tenants tab), or add memories via your MCP client / the API.",
    }));
    return;
  }

  // Each index summary row (a category/subcategory bucket) is one card; clicking
  // it drills into that bucket's documents.
  const list = el("div", { className: "mem-list" });
  for (const e of entriesShown) {
    const label = e.subcategory || e.category;
    const countText = e.doc_count != null ? ` (${e.doc_count})` : "";
    list.append(memCard({
      pathPrefix: e.category,
      pathBold: e.subcategory || null,
      title: label + countText,
      snip: e.topics || "",
      tenantId: e.tenant_id,
      tenantName: e.tenant_name,
      onClick: () => { navStack.push(renderBrowse); renderCategoryDocs(e.category, e.subcategory || null, e.tenant_id); },
    }));
  }
  for (const d of sharedShown) {
    list.append(memCard({
      pathPrefix: [d.category, d.subcategory].filter(Boolean).join("/"),
      pathBold: d.slug,
      title: d.title || d.slug,
      tenantId: d.tenant_id,
      tenantName: d.tenant_name,
      shared: d.relation,
      onClick: () => { navStack.push(renderBrowse); showDocument(d.document_id); },
    }));
  }
  view.append(list);
}

// PAGE matches the server's DEFAULT_LIST_LIMIT so a page shorter than PAGE
// reliably signals the end of the list (design D3/D4).
const PAGE = 50;

async function renderCategoryDocs(category, subcategory, tenantId) {
  const seq = ++_renderSeq;
  view.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  // pageParams builds the query for one page; tenant_id scopes it to the browse
  // card's tenant when given (per-tenant catalog), else to the active memFilter (D5).
  const pageParams = (offset) => {
    const p = new URLSearchParams({ category, limit: String(PAGE), offset: String(offset) });
    if (subcategory) p.set("subcategory", subcategory);
    const tid = tenantId || (memFilter && memFilter.id);
    if (tid) p.set("tenant_id", tid);
    return p;
  };

  let docs;
  try {
    docs = ((await Promise.all([apiFetch(`/documents?${pageParams(0)}`), loadShared()]))[0]) || [];
  } catch (err) {
    if (seq !== _renderSeq) return; // a newer render superseded us — stay silent
    showError(err);
    return;
  }
  if (seq !== _renderSeq) return; // discard stale render (B7)
  view.replaceChildren();

  view.append(backButton("← Memories", goBack));
  view.append(el("div", { className: "view-head" }, el("h1", { textContent: subcategory ? `${category} / ${subcategory}` : category })));

  if (!docs.length) {
    view.append(el("p", { className: "state-msg", textContent: "no documents" }));
    return;
  }
  const legend = buildLegend(docs);
  if (legend) view.append(legend);
  const list = el("div", { className: "mem-list" });
  const appendDocs = (rows) => {
    for (const doc of rows) {
      const share = sharedById.get(doc.id);
      list.append(memCard({
        shared: share && share.relation,
        sharedWith: shareCount(doc.id),
        pathPrefix: [doc.category || category, doc.subcategory || subcategory].filter(Boolean).join("/"),
        pathBold: doc.slug,
        title: doc.title || doc.slug,
        tenantId: doc.tenant_id,
        tenantName: doc.tenant_name,
        status: doc.status,
        verifiedAt: doc.verified_at,
        flagged: doc.flagged,
        archivesInDays: doc.archives_in_days,
        metaPill: doc.doc_type || null,
        onClick: () => { navStack.push(() => renderCategoryDocs(category, subcategory)); showDocument(doc.id); },
      }));
    }
  };
  appendDocs(docs);
  view.append(list);

  if (docs.length < PAGE) return; // first page already exhausted the category

  // Scroll-driven paging: a sentinel below the grid drives an IntersectionObserver
  // that appends the next page and stops on a short page (design D4/D5).
  const sentinel = el("div", { className: "scroll-sentinel", style: "height:1px" });
  view.append(sentinel);
  let offset = docs.length;
  let loading = false;
  const observer = new IntersectionObserver(async (entries) => {
    if (!entries[0].isIntersecting || loading) return;
    loading = true;
    let page;
    try {
      page = (await apiFetch(`/documents?${pageParams(offset)}`)) || [];
    } catch (err) {
      observer.disconnect();
      sentinel.remove();
      if (seq === _renderSeq) showError(err);
      return;
    }
    if (seq !== _renderSeq) { observer.disconnect(); return; } // superseded view — drop the page (D5)
    appendDocs(page);
    offset += page.length;
    if (page.length < PAGE) { observer.disconnect(); sentinel.remove(); return; } // end of list
    loading = false;
    // Re-arm so a still-visible sentinel (viewport not yet filled) fetches again.
    observer.unobserve(sentinel);
    observer.observe(sentinel);
  }, { rootMargin: "300px" });
  observer.observe(sentinel);
}

// ── Search wiring ─────────────────────────────────────────────────────────────

let _searchTimer = null;
// _renderSeq is a monotonic render token bumped by route() on every navigation
// AND by every async renderer at its own start (const seq = ++_renderSeq). Each
// renderer captures the bumped value before its first await and bails before any
// post-await write to the shared #view, so any in-flight sibling render bails
// when a newer render starts — regardless of whether the transition went through
// route() (e.g. a search-box clear, a legend/filter chip, or a card click that
// invokes a renderer directly). A fetch that resolves after a newer view has
// begun can't clobber it (B7, RG2).
let _renderSeq = 0;

async function runSearch(q) {
  const seq = ++_renderSeq;
  navStack.length = 0; // root view — clear history
  view.replaceChildren(el("p", { className: "state-msg", textContent: "searching…" }));
  try {
    const tf = memFilter ? `&tenant_id=${encodeURIComponent(memFilter.id)}` : "";
    const [resp] = await Promise.all([apiFetch(`/search?q=${encodeURIComponent(q)}&limit=20${tf}`), loadShared()]);
    if (seq !== _renderSeq) return; // discard stale render (B7)
    renderSearchResults(resp.results || []); // envelope: {results}
  } catch (err) {
    if (seq !== _renderSeq) return; // discard stale render (B7)
    view.replaceChildren(el("p", { className: "state-msg state-err", textContent: `search failed: ${err.message}` }));
  }
}

function wireSearch() {
  const q = document.getElementById("q");
  if (!q) return;
  q.addEventListener("input", () => {
    clearTimeout(_searchTimer);
    const val = q.value.trim();
    if (!val) {
      renderBrowse().catch(showError);
      return;
    }
    _searchTimer = setTimeout(() => runSearch(val).catch(showError), 250);
  });
}

// ── Memories tab (aggregated, color-coded, tenant-filterable) ─────────────────

// memFilter narrows the Memories view to a single tenant via the read APIs'
// ?tenant_id= filter. null = the aggregated view across all readable tenants.
// The per-tenant panel's "view memories" link sets it; the chip's ✕ clears it.
let memFilter = null;

// sharedDocs caches GET /acl/shared-with-me: documents the caller reaches only
// through a per-document grant. sharedById indexes them by document id.
// outgoingById caches GET /acl/document-shares: the caller's own documents that
// carry per-document grants, keyed by document id.
let sharedDocs = [];
let outgoingShares = [];
const sharedById = new Map();
const outgoingById = new Map();
let sharedInflight = null;
// loadShared refetches both lists; concurrent callers share one in-flight request.
function loadShared() {
  sharedInflight ||= fetchShared().finally(() => { sharedInflight = null; });
  return sharedInflight;
}
async function fetchShared() {
  const [inc, out] = await Promise.all([
    apiFetch("/acl/shared-with-me").catch(() => []),
    apiFetch("/acl/document-shares").catch(() => []),
  ]);
  sharedDocs = inc || [];
  outgoingShares = out || [];
  sharedById.clear();
  outgoingById.clear();
  for (const d of sharedDocs) sharedById.set(d.document_id, d);
  for (const d of outgoingShares) outgoingById.set(d.document_id, d);
}

// memScope narrows the Memories list: all | mine | shared.
let memScope = "all";
const scopeShows = (isShared) => memFilter || memScope === "all" || (memScope === "shared") === isShared;

// scopeChips renders the All / Mine / Shared with me filter; null when nothing is shared.
function scopeChips() {
  if (!sharedDocs.length || memFilter) return null;
  const wrap = el("div", { className: "filterchips" });
  for (const [key, label] of [["all", "All"], ["mine", "Mine"], ["shared", `Shared with me · ${sharedDocs.length}`]]) {
    const b = el("button", { className: "fchip" + (memScope === key ? " on" : ""), type: "button", textContent: label });
    b.addEventListener("click", () => { memScope = key; renderMemories().catch(showError); });
    wrap.append(b);
  }
  return wrap;
}

// tenantColor derives a stable color from a tenant id so the same tenant always
// renders in the same hue across results, legend, chip and panel badge.
function tenantColor(id) {
  let h = 0;
  const s = String(id || "");
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0;
  return `hsl(${h % 360} 60% 42%)`;
}

// memCard builds a .mem-card. The owning tenant tints the left spine via the
// --tc custom prop (CSSOM); its status renders as an ok/warn pill.
function memCard(opts) {
  const card = el("a", { className: "mem-card" });
  if (opts.tenantId) card.style.setProperty("--tc", tenantColor(opts.tenantId));
  if (opts.shared) card.style.setProperty("--tc", "var(--shared)"); // per-document grant: shared accent
  const path = el("span", { className: "mem-path" });
  if (opts.pathPrefix) path.append(document.createTextNode(opts.pathPrefix));
  if (opts.pathBold) {
    if (opts.pathPrefix) path.append(document.createTextNode(" · "));
    path.append(el("b", { textContent: opts.pathBold }));
  }
  card.append(el("div", { className: "mem-top" }, path));
  card.append(el("div", { className: "mem-title", textContent: opts.title || "" }));
  if (opts.snip) card.append(el("p", { className: "mem-snip", textContent: opts.snip }));

  const meta = el("div", { className: "mem-meta" });
  if (opts.tenantName || opts.tenantId) {
    const tag = el("span", { className: "tenant-tag" }, el("span", { className: "dot" }), document.createTextNode(opts.tenantName || opts.tenantId));
    if (opts.tenantType === "shared") tag.append(el("span", { className: "pill pill--shared", textContent: "shared" }));
    meta.append(tag);
  }
  if (opts.shared) meta.append(el("span", { className: "pill pill--guest", textContent: "shared with you · " + opts.shared }));
  else if (opts.sharedWith) meta.append(el("span", { className: "pill pill--guest", textContent: "shared with " + opts.sharedWith }));
  meta.append(el("span", { className: "spacer" }));
  // A dormant (archived-fallback) hit gets its own neutral pill before the status.
  if (opts.dormant) meta.append(el("span", { className: "pill", textContent: "dormant" }));
  if (opts.status === "expired") {
    meta.append(el("span", { className: "pill pill--danger", textContent: "expired" }));
  } else if (opts.status === "needs_verification" || opts.flagged) {
    meta.append(el("span", { className: "pill pill--warn" }, gDot("--warn"), document.createTextNode("needs verification")));
  } else if (opts.verifiedAt) {
    meta.append(el("span", { className: "pill pill--ok" }, gDot("--ok"), document.createTextNode("verified · " + relAge(opts.verifiedAt))));
  } else if (opts.metaPill) {
    meta.append(el("span", { className: "pill", textContent: opts.metaPill }));
  }
  // Advisory time-to-archive for a flagged, non-prunable doc.
  if (opts.archivesInDays != null) {
    meta.append(el("span", { className: "pill pill--warn", textContent: `archives in ${opts.archivesInDays}d` }));
  }
  card.append(meta);
  if (opts.onClick) card.addEventListener("click", (e) => { e.preventDefault(); opts.onClick(); });
  return card;
}

// buildLegend renders the per-tenant .legend (dot + name + count) + a total
// pill from a result set. Each chip narrows the view to its tenant. Returns
// null when no row carries a tenant id (e.g. the aggregate index summary).
function buildLegend(rows) {
  const seen = new Map(); // id -> {name, count}
  for (const r of rows) {
    if (!r.tenant_id) continue;
    const cur = seen.get(r.tenant_id) || { name: r.tenant_name || r.tenant_id, count: 0 };
    cur.count++;
    seen.set(r.tenant_id, cur);
  }
  if (!seen.size) return null;
  const legend = el("div", { className: "legend" }, el("span", { className: "eyebrow", textContent: "tenants" }));
  for (const [id, info] of seen) {
    const chip = el("button", { className: "lchip", type: "button" });
    const dot = el("span", { className: "dot" });
    dot.style.background = tenantColor(id);
    chip.append(dot, document.createTextNode((info.name || id) + " "), el("span", { className: "muted", textContent: "· " + info.count }));
    chip.addEventListener("click", () => { memFilter = { id, name: info.name }; renderMemories().catch(showError); });
    legend.append(chip);
  }
  legend.append(el("span", { className: "total-pill" }, document.createTextNode("Total "), el("span", { className: "tnum", textContent: "· " + rows.length })));
  return legend;
}

// memHead builds the Memories view head (title + "+ new memory") and its inline
// create .addform. Commit POSTs /documents (tenant + path + title + first
// section) and opens the new doc. Fields collapse via the add-form helper.
function memHead() {
  const h1 = el("h1", { className: "mem-title", textContent: "Memories" });
  if (memFilter) {
    // Active tenant filter folds into the title as a click-to-clear chip (no ✕).
    const chip = el("button", { className: "tenant-chip tenant-chip--clear", type: "button", title: "Clear tenant filter" });
    const sw = el("span", { className: "tenant-swatch" });
    sw.style.background = tenantColor(memFilter.id);
    chip.append(sw, document.createTextNode(`viewing: ${memFilter.name || memFilter.id}`), el("span", { className: "clear-hint", textContent: "✕" }));
    chip.addEventListener("click", () => { memFilter = null; renderMemories().catch(showError); });
    h1.append(document.createTextNode(" "), chip);
  }
  const head = el("div", { className: "view-head" }, h1);
  const toggle = el("button", { className: "add-toggle", type: "button", textContent: "+ new memory" });
  head.append(toggle);

  const form = el("div", { className: "addform" });
  form.hidden = true;

  // Tenant picker — a type-to-filter combobox over the storable tenants
  // (StorableTenants returns {tenant, relation}). Empty defaults to your personal
  // tenant; each suggestion shows the tenant type. Replaces the old <select>.
  const tOpts = storableTenants.map((t) => ({ id: t.tenant.id, name: t.tenant.name || t.tenant.id, type: t.tenant.type, relation: t.relation }));
  // Prefer the caller's own personal tenant: relation "owner" for a normal user;
  // a system admin sees every tenant labeled "admin", so fall back to the first
  // personal-type tenant (their own on a single-user instance) before the pool.
  const tDefault = tOpts.find((o) => o.relation === "owner") || tOpts.find((o) => o.type === "personal") || tOpts[0] || null;
  // Empty by default — the placeholder names the tenant an empty field uses
  // (tDefault); suggestions appear only while you type, and an empty field submits
  // as that default. tSelected null means "use tDefault".
  let tSelected = null;
  const tenantValue = () => { const t = tSelected || tDefault; return t ? t.id : ""; };
  const tInput = el("input", { className: "text-input", type: "text", autocomplete: "off",
    placeholder: tDefault ? `${tDefault.name} · default — type to change` : (tOpts.length ? "search tenants…" : "(no writable tenant)") });
  tInput.disabled = !tOpts.length;
  const tMenu = el("div", { className: "combo-menu" });
  tMenu.hidden = true;
  function tRenderMenu(filter) {
    const f = String(filter || "").trim().toLowerCase();
    if (!f) { tMenu.hidden = true; return; } // suggestions only while searching
    const shown = tOpts.filter((o) => o.name.toLowerCase().includes(f) || o.id.toLowerCase().includes(f));
    tMenu.replaceChildren();
    if (!shown.length) { tMenu.hidden = true; return; }
    for (const o of shown) {
      const opt = el("button", { className: "combo-opt", type: "button" },
        el("span", { textContent: o.name }), el("span", { className: "co-ty", textContent: o.type || "" }));
      opt.addEventListener("mousedown", (e) => { e.preventDefault(); tSelected = o; tInput.value = o.name; tMenu.hidden = true; });
      tMenu.append(opt);
    }
    tMenu.hidden = false;
  }
  tInput.addEventListener("input", () => { tSelected = null; tRenderMenu(tInput.value); });
  tInput.addEventListener("blur", () => setTimeout(() => {
    tMenu.hidden = true;
    const typed = tInput.value.trim();
    if (!typed) { tSelected = null; return; } // empty → default
    const exact = tOpts.find((o) => o.name.toLowerCase() === typed.toLowerCase());
    if (exact) { tSelected = exact; tInput.value = exact.name; }
    else { tInput.value = tSelected ? tSelected.name : ""; } // unmatched text → revert (empty = default)
  }, 150));
  const tCombo = el("div", { className: "combo" }, tInput, tMenu);
  form.append(el("div", { className: "af-inline" }, el("div", { className: "af-row" }, el("label", { textContent: "Tenant" }), tCombo)));

  const catI = el("input", { className: "text-input", placeholder: "category" });
  const subI = el("input", { className: "text-input", placeholder: "subcategory — optional" });
  const slugI = el("input", { className: "text-input", placeholder: "slug" });
  const pathWrap = el("div", { className: "af-path" }, catI, el("span", { className: "sep", textContent: "/" }), subI, el("span", { className: "sep", textContent: "/" }), slugI);
  form.append(el("div", { className: "af-row" },
    el("label", { textContent: "Path" }), pathWrap,
    el("span", { className: "hint", textContent: "subcategory is optional — omit for e.g. tools/claude-code" })));

  const titleI = el("input", { className: "text-input", placeholder: "Short descriptive title" });
  form.append(el("div", { className: "af-row" }, el("label", { textContent: "Title" }), titleI));

  const bodyTa = el("textarea", { className: "text-input sec-edit-ta", placeholder: "## Heading\nBody text…" });
  form.append(el("div", { className: "af-row" }, el("label", { textContent: "First section (markdown)" }), bodyTa));
  autoGrow(bodyTa);

  const errLine = el("div", { className: "state-err" });
  errLine.hidden = true;
  const cancel = el("button", { className: "btn af-cancel", type: "button", textContent: "Cancel" });
  const commit = el("button", { className: "btn btn--primary af-commit", type: "button", textContent: "Create memory" });
  form.append(errLine, el("div", { className: "af-actions" }, cancel, commit));

  const showErr = (m) => { errLine.textContent = m; errLine.hidden = false; };
  wireAddToggle(toggle, form);
  commit.addEventListener("click", async () => {
    errLine.hidden = true;
    const category = catI.value.trim(), slug = slugI.value.trim(), title = titleI.value.trim();
    // The API derives the document title from the content's first H1 (else the
    // slug), so fold the Title field in as a leading heading; the first-section
    // markdown follows. There is no separate title field on the endpoint.
    const bodyText = bodyTa.value.trim();
    const content = title ? `# ${title}\n\n${bodyText}` : bodyText;
    if (!category || !slug) { showErr("Category and slug are required."); return; }
    if (!content) { showErr("Add a title or some content."); return; }
    if (!tenantValue()) { showErr("No tenant you can write to is selected."); return; }
    commit.disabled = true;
    try {
      const created = await apiFetch("/documents", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          tenant_id: tenantValue(),
          category,
          subcategory: subI.value.trim(),
          slug,
          content,
        }),
      });
      form.hidden = true; toggle.classList.remove("open");
      if (created && created.id) showDocument(created.id);
      else renderMemories().catch(showError);
    } catch (err) {
      commit.disabled = false;
      showErr(err.status === 409
        ? "A similar memory already exists in that tenant."
        : "Create failed: " + err.message);
    }
  });

  return [head, form];
}

// renderMemories is the default view: the live search sits in the persistent
// #memsearch bar (shown by route only here); results render into #view as
// browse (empty query) or search (non-empty), both color-coded by tenant.
async function renderMemories() {
  navStack.length = 0;
  const q = document.getElementById("q");
  const term = q ? q.value.trim() : "";
  if (term) await runSearch(term);
  else await renderBrowse();
}

// slashFocus focuses the Memories search on "/" when Memories is active and the
// user isn't already typing in a field.
function slashFocus(e) {
  if (e.key !== "/") return;
  const h = location.hash;
  if (!(h === "" || h === "#memories")) return;
  const a = document.activeElement;
  if (a && (a.tagName === "INPUT" || a.tagName === "TEXTAREA" || a.isContentEditable)) return;
  const q = document.getElementById("q");
  if (q) { e.preventDefault(); q.focus(); }
}

// ── Error helper ──────────────────────────────────────────────────────────────

// showError surfaces a clean, human-readable banner to the user and keeps the
// technical detail in the console. Errors thrown by apiFetch carry an HTTP
// `status` and a server-provided message — those are safe and useful to show.
// Unexpected throws (e.g. a TypeError like "X is not iterable") have no status
// and are meaningless to a user, so we show a generic sentence instead of the
// raw exception string.
function showError(err) {
  console.error("memory UI error:", err);
  const msg = err && err.status
    ? `Couldn't load this view: ${err.message}`
    : "Something went wrong loading this view. Try reloading the page; if it persists, check the server logs.";
  view.replaceChildren(el("p", { className: "state-msg state-err", textContent: msg }));
}

// ── Admin gate ────────────────────────────────────────────────────────────────
// isAdmin is probed once on init and gates admin-only affordances in the Tenants
// tab (system admins see every tenant plus the create-tenant control). A 403 on
// the probe means "not an admin" and is swallowed (distinct from 401, which
// apiFetch already turns into a re-login).

let isAdmin = false;

// checkAdmin probes /admin/whoami and sets the module-level isAdmin. Returns true
// when the caller is an admin; returns false silently on 403 or any other
// failure, so non-admins never receive admin affordances.
async function checkAdmin() {
  try {
    const r = await apiFetch("/admin/whoami");
    if (!r || !r.admin) return false;
  } catch (err) {
    // 403 => not an admin: do not surface admin, do not re-login. apiFetch has
    // already handled 401 via re-login. Any other error: also stay silent.
    return false;
  }
  isAdmin = true;
  return true;
}

// writableTenants caches the last /tenants/writable result (design.md §9):
// empty for a caller with no delegated tenant, non-empty for a system admin
// (every tenant) or a tenant#manager (their managed tenants). route() uses its
// length to gate the Tenants tab / #tenants routes for non-admins (admins get
// the tab via isAdmin).
let writableTenants = [];
// storableTenants caches /tenants/storable: where the caller can create memories (member+).
let storableTenants = [];

// checkWritable probes GET /tenants/writable — not adminOnly, so every
// logged-in caller can reach it. Its result (empty for a plain user, non-empty
// for a system admin or a delegated manager) gates the Tenants tab and the
// #tenants routes for non-admins (admins get them via isAdmin).
async function checkWritable() {
  try {
    writableTenants = (await apiFetch("/tenants/writable")) || [];
  } catch (err) {
    writableTenants = [];
  }
  try {
    storableTenants = (await apiFetch("/tenants/storable")) || [];
  } catch (err) {
    storableTenants = [];
  }
}

// route renders the top-level view for the current hash and refreshes the tab
// bar's active state. Routes: #memories (default), #tenants, #tenants/<id>,
// #connect. The superseded #admin/#acl/#import routes silently redirect to
// #tenants (the Tenants tab now owns all tenant management). It is the single
// source of truth for view switching — registered once on hashchange (see init),
// so every tab and back control just sets the hash.
function route() {
  _renderSeq++;               // invalidate any in-flight renderer from the prior view (B7)
  clearTimeout(_searchTimer); // a queued debounced search must not fire against the new view (B7)
  const h = location.hash;
  if (h === "#admin" || h === "#acl" || h === "#import") { location.hash = "tenants"; return; } // redirect superseded routes
  renderTabBar();
  const memsearch = document.getElementById("memsearch");
  const onMemories = h === "" || h === "#memories";
  if (memsearch) memsearch.hidden = !onMemories;
  if (h === "#tenants") {
    (isAdmin || writableTenants.length ? renderTenants() : renderMemories()).catch(showError);
  } else if (h.startsWith("#tenants/")) {
    const id = decodeURIComponent(h.slice("#tenants/".length));
    (isAdmin || writableTenants.length ? renderTenantPanel(id) : renderMemories()).catch(showError);
  } else if (h === "#config") {
    (isAdmin ? renderConfig() : renderMemories()).catch(showError);
  } else if (h === "#metrics") {
    (isAdmin ? renderMetrics() : renderMemories()).catch(showError);
  } else if (h === "#connect") {
    renderConnect();
  } else {
    renderMemories().catch(showError);
  }
}

// renderTabBar (re)builds the persistent centered tab bar into #tabbar and marks
// the active tab from the current hash. Visibility reuses the existing role
// signals: Memories always; Tenants when the caller is an admin or manages at
// least one tenant. Connect is a corner link for everyone. Every tab just sets
// the hash — route() does the rendering.
function renderTabBar() {
  const bar = document.getElementById("tabbar");
  if (!bar) return;
  bar.replaceChildren();
  const h = location.hash;
  const tabs = [{ label: "Memories", view: "memories", hash: "memories", active: h === "" || h === "#memories" }];
  if (isAdmin || writableTenants.length) {
    tabs.push({ label: "Tenants", view: "tenants", hash: "tenants", active: h === "#tenants" || h.startsWith("#tenants/") });
  }
  if (isAdmin) {
    tabs.push({ label: "Config", view: "config", hash: "config", active: h === "#config" });
    tabs.push({ label: "Metrics", view: "metrics", hash: "metrics", active: h === "#metrics" });
  }
  for (const t of tabs) {
    const b = el("button", { type: "button", textContent: t.label, className: t.active ? "active" : "" });
    b.dataset.view = t.view;
    b.addEventListener("click", () => { location.hash = t.hash; });
    bar.append(b);
  }

  // Inject the admin role badge + the Connect ghost-btn into .top-right, left of
  // the static theme button. Rebuilt each route; clear prior injections first.
  const tr = document.querySelector(".top-right");
  if (!tr) return;
  tr.querySelectorAll(".role, .ghost-btn").forEach((n) => n.remove());
  const themeBtn = document.getElementById("theme");
  if (isAdmin) {
    const role = el("span", { className: "role", title: "You have system-admin privileges" });
    role.append(icon(ICON_SHIELD), document.createTextNode("system admin"));
    tr.insertBefore(role, themeBtn);
  }
  const connect = el("button", { className: "ghost-btn", type: "button", textContent: "Connect", title: "Connection instructions" });
  connect.addEventListener("click", () => { location.hash = "connect"; });
  tr.insertBefore(connect, themeBtn);
}

// ── Connect an MCP client (Task 5 / D5) ───────────────────────────────────────
// A header entry point mounted for every logged-in user. It renders a static
// panel explaining how to point an MCP client at this server — the OAuth path
// (no token) and the static-key path. It never fetches or persists a secret.

// mcpURL returns this instance's MCP endpoint (<origin>/mcp), preferring the
// server-published `resource` from config.json (equals <base>/mcp) and falling
// back to the current origin when config has not been loaded.
function mcpURL() {
  return (CONFIG && CONFIG.resource) || (window.location.origin + "/mcp");
}

// mcpConfigJSON returns a generic `mcpServers` config block for an MCP client.
// Most coding agents (Claude Code, Cursor, Windsurf, …) share this shape; field
// names vary slightly (type/transport), but the URL — and, for key auth, the
// Authorization header — are the constants. withKey uses a placeholder, never a
// real secret.
function mcpConfigJSON(url, withKey) {
  const server = withKey
    ? { type: "http", url, headers: { Authorization: "Bearer <admin key>" } }
    : { type: "http", url };
  return JSON.stringify({ mcpServers: { memory: server } }, null, 2);
}

// renderConnect shows how to connect an MCP client: the server URL, the OAuth
// path, and the static API-key path. Values are copy-pasteable; nothing here
// reads or stores a secret.
function renderConnect() {
  navStack.length = 0; // root-ish view — clear history
  view.replaceChildren();

  view.append(backButton("← Memories", () => { location.hash = ""; }));
  view.append(el("div", { className: "view-head" }, el("h1", { textContent: "Connect a client" })));
  view.append(el("p", { className: "lede", textContent: "Point any MCP client at this server. Use OAuth for interactive work — it opens a browser once and needs no secret. Use an API key for headless agents and CI." }));

  const url = mcpURL();
  view.append(el("div", { className: "endpoint" },
    el("span", { className: "eyebrow", textContent: "mcp endpoint" }),
    el("code", { textContent: url }),
    el("span", { className: "spacer" }),
    copyIdBtn(url, "copy", "Copy endpoint")));

  const seg = el("div", { className: "segmented", id: "connect-method" },
    el("button", { type: "button", className: "active", textContent: "OAuth" }),
    el("button", { type: "button", textContent: "API key" }));
  view.append(seg);

  // OAuth
  const oauthBody = el("div", { className: "method-body" });
  oauthBody.dataset.method = "oauth";
  oauthBody.append(el("p", {}, "Add this to your client config (e.g. ", el("code", { textContent: "~/.claude.json" }), "). On first call the client opens a browser to authorize this instance."));
  const oauthWrap = el("div", { className: "codewrap" });
  oauthWrap.append(copyCodeBtn(), el("pre", {}, el("code", { textContent: mcpConfigJSON(url, false) })));
  oauthBody.append(oauthWrap);
  const oauthCallout = el("div", { className: "callout" }, icon(ICON_INFO));
  oauthCallout.append(el("span", {}, el("b", { textContent: "First time here? " }), document.createTextNode("Authorizing provisions your personal tenant automatically — no setup needed. You land on it as owner.")));
  oauthBody.append(oauthCallout);
  view.append(oauthBody);

  // API key
  const keyBody = el("div", { className: "method-body" });
  keyBody.dataset.method = "key";
  keyBody.hidden = true;
  const keyLink = el("a", { textContent: "Tenants → API keys" });
  keyLink.addEventListener("click", () => { location.hash = "tenants"; });
  keyBody.append(el("p", {}, "Create a key under ", keyLink, ", then send it as a bearer token. The key is scoped to the tenant it was minted on."));
  const keyWrap = el("div", { className: "codewrap" });
  keyWrap.append(copyCodeBtn(), el("pre", {}, el("code", { textContent: mcpConfigJSON(url, true) })));
  keyBody.append(keyWrap);
  const keyCallout = el("div", { className: "callout" }, icon(ICON_SHIELD));
  keyCallout.append(el("span", { textContent: "Treat the key like a password — it grants full read/write on its tenant. Rotate it from the same panel if it leaks." }));
  keyBody.append(keyCallout);
  view.append(keyBody);

  initRockers(seg, (btn) => {
    const m = btn.textContent.trim().toLowerCase().includes("oauth") ? "oauth" : "key";
    view.querySelectorAll(".method-body").forEach((mb) => { mb.hidden = mb.dataset.method !== m; });
  });
  placeThumbsIn(view, false);
}

// ── Admin global-config tab (Task 8.3) ────────────────────────────────────────
// Admin-only page over GET/PATCH /api/admin/config: booleans → switch, 3–4-option
// enums → segmented, strings/numbers → .infield. No Save button (commit on change).

// CONFIG_SCHEMA mirrors the server's GlobalConfig grouped into panels. Client
// bounds (min/max/exclmin) match the shared validator; `depends` gates a row on a
// switch; `env`/`desc`/`def` are static labels ported from the approved design.
const CONFIG_SCHEMA = [
  { title: "Retrieval & ranking", tc: "var(--accent)", note: "hybrid search", fields: [
    { key: "mmr_lambda", label: "MMR lambda", env: "MEMORY_MMR_LAMBDA", desc: "Diversity ↔ relevance weight for the re-rank. 1.0 = pure relevance", def: "default 0.5", ctl: "num", type: "float", min: 0, max: 1, exclmin: true },
    { key: "candidate_pool", label: "Candidate pool", env: "MEMORY_CANDIDATE_POOL", desc: "Per-list SQL LIMIT feeding fusion; its half sets the tier cut.", def: "default 20 · max 1000", ctl: "num", type: "int", min: 1, max: 1000, unit: "/ list" },
    { key: "fallback_threshold", label: "Dormant fallback", env: "MEMORY_FALLBACK_THRESHOLD", desc: "Hot-result count below which a cold pass appends archived (dormant) hits. 0 disables it.", def: "default 3 · 0 = off", ctl: "num", type: "int", min: 0, unit: "hits" },
    { key: "snippet_chars", label: "Snippet window", env: "MEMORY_SNIPPET_CHARS", desc: "Match-centered window returned when snippet=true.", def: "default 400", ctl: "num", type: "int", min: 1, unit: "chars" },
  ] },
  { title: "Instance", tc: "var(--cool)", note: "DB-stored toggles", fields: [
    { key: "history_enabled", label: "Mutation history", desc: "Record edit/overwrite history for every document section. Shared tenants only.", ctl: "seg", options: ["off", "on"], bool: true },
    { key: "history_retention_days", label: "History retention", env: "MEMORY_HISTORY_RETENTION_DAYS", desc: "Sweep prunes mutation_history rows older than this. 0 = keep full history.", def: "default 90 · 0 = keep all", ctl: "num", type: "int", min: 0, unit: "days", depends: "history_enabled" },
  ] },
  { title: "New-tenant defaults", tc: "var(--violet)", note: "MEMORY_DEFAULT_OPTS", fields: [
    { key: "duplicate_guard_default", label: "Duplicate guard", desc: "Refuse near-duplicate writes above the similarity threshold.", ctl: "seg", options: ["off", "on"], bool: true },
    { key: "duplicate_threshold", label: "Duplicate threshold", env: "MEMORY_DUPLICATE_THRESHOLD", desc: "Cosine similarity above which a write is rejected (global write-guard threshold).", def: "default 0.85", ctl: "num", type: "float", min: 0, max: 1, exclmin: true },
    { key: "cleanup_scan_default", label: "Cleanup scan", desc: "Run the nightly near-duplicate scan populating cleanup_queue.", ctl: "seg", options: ["off", "on"], bool: true },
  ] },
  { title: "Access & self-service", tc: "var(--ok)", fields: [
    { key: "self_service_policy", label: "Self-service policy", env: "MEMORY_SELF_SERVICE_POLICY", desc: "Who may edit tenant toggles & self-create API keys.", def: "default open", ctl: "seg", options: ["open", "admin_only"] },
    { key: "signup_domains", label: "Signup allowed domains", env: "SIGNUP_ALLOWED_DOMAINS", desc: "Comma-separated email domains that may self-provision a tenant.", def: "empty = public", ctl: "str", width: "wide", placeholder: "example.com, acme.org" },
    { key: "admin_emails", label: "Admin emails", env: "ADMIN_ALLOWED_EMAILS", desc: "Comma-separated emails granted admin at startup. Applied on restart; live grant/revoke lives in Tenants.", def: "restart-applied", ctl: "str", width: "wide", placeholder: "admin@example.com" },
  ] },
  { title: "Maintenance sweeps", tc: "var(--warn)", note: "nightly", fields: [
    { key: "cleanup_enabled", label: "Cleanup pipeline", env: "CLEANUP_ENABLED", desc: "Nightly lint scan populating cleanup_queue with near-duplicate candidates.", ctl: "seg", options: ["off", "on"], bool: true },
    { key: "cleanup_interval_hours", label: "Cleanup interval", env: "CLEANUP_INTERVAL_HOURS", def: "default 24", ctl: "num", type: "int", min: 1, unit: "hours" },
    { key: "retention_sweep_enabled", label: "Retention sweep", env: "RETENTION_SWEEP_ENABLED", desc: "Hard-delete expired, unpinned perishables at their doc_type expiration age. Off leaves staleness intact.", def: "default on", ctl: "seg", options: ["off", "on"], bool: true },
    { key: "metrics_retention_days", label: "Metrics retention", env: "METRICS_RETENTION_DAYS", desc: "Sweep prunes metric_events older than this.", def: "default 90 · min 1", ctl: "num", type: "int", min: 1, unit: "days" },
  ] },
  { title: "HTTP hardening", tc: "var(--cool)", fields: [
    { key: "rate_limit_rps", label: "Rate limit", env: "RATE_LIMIT_RPS", desc: "Token-bucket over the auth+write surface.", def: "≤0 disables · default 20", ctl: "num", type: "float", min: 0, unit: "req/s" },
    { key: "rate_limit_burst", label: "Burst", env: "RATE_LIMIT_BURST", def: "default 40 · min 1", ctl: "num", type: "int", min: 1 },
    { key: "trusted_proxy_depth", label: "Trusted proxy depth", env: "RATE_LIMIT_TRUSTED_PROXY_DEPTH", desc: "Trusted reverse-proxy hops in front.", def: "0 = key on RemoteAddr", ctl: "num", type: "int", min: 0, unit: "hops" },
    { key: "max_request_bytes", label: "Max request body", env: "MAX_REQUEST_BYTES", def: "0 disables · default 1048576", ctl: "num", type: "int", min: 0, width: "num-wide", unit: "bytes" },
  ] },
  { title: "Logging & notifications", tc: "var(--accent)", fields: [
    { key: "log_level", label: "Log level", env: "LOG_LEVEL", def: "default info", ctl: "seg", options: ["debug", "info", "warn", "error"] },
    { key: "webhook_url", label: "Webhook URL", env: "WEBHOOK_URL", desc: "Cleanup/sweep summaries are POSTed here as JSON.", def: "empty = disabled", ctl: "str", width: "wide", placeholder: "https://… (empty = disabled)" },
  ] },
];

// configValidate mirrors the server's bound checks; returns {ok,val} or {ok:false,msg}.
function configValidate(f, raw) {
  if (f.ctl === "str" || f.type === "string") return { ok: true, val: raw };
  raw = String(raw).trim();
  if (raw === "") return { ok: false, msg: "required" };
  const v = f.type === "int" ? (/^-?\d+$/.test(raw) ? parseInt(raw, 10) : NaN) : parseFloat(raw);
  if (Number.isNaN(v)) return { ok: false, msg: "not a number" };
  if (f.min !== undefined && (f.exclmin ? v <= f.min : v < f.min)) return { ok: false, msg: `must be ${f.exclmin ? ">" : "≥"} ${f.min}` };
  if (f.max !== undefined && v > f.max) return { ok: false, msg: `must be ≤ ${f.max}` };
  return { ok: true, val: v };
}

// renderConfig draws the admin global-config page from GET /admin/config; each
// control commits only its own field via PATCH, with a per-field flash + savebar.
async function renderConfig() {
  const seq = ++_renderSeq;
  navStack.length = 0;
  view.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  let cfg;
  try {
    cfg = await apiFetch("/admin/config");
  } catch (err) {
    if (seq === _renderSeq) showError(err);
    return;
  }
  if (seq !== _renderSeq) return; // navigated away during the fetch (B7)
  view.replaceChildren();

  const barTxt = el("span", { textContent: "all changes saved" });
  const savebar = el("span", { className: "savebar" }, el("span", { className: "led" }), barTxt);
  savebar.dataset.state = "idle";
  view.append(el("div", { className: "view-head" },
    el("h1", { className: "mem-title" }, document.createTextNode("Global config "),
      el("span", { className: "pill pill--cool", textContent: "admins only" })),
    savebar));

  let inflight = 0;
  const stamp = () => new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  const beginSave = () => { inflight++; savebar.dataset.state = "saving"; barTxt.textContent = "saving…"; };
  const endSave = (ok) => { if (--inflight <= 0) { inflight = 0; savebar.dataset.state = "idle"; barTxt.textContent = ok ? "saved " + stamp() : "save failed"; } };
  const patch = (key, value) => {
    beginSave();
    return apiFetch("/admin/config", { method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ [key]: value }) })
      .then(() => { endSave(true); }).catch((err) => { endSave(false); throw err; });
  };
  const errMsg = (err) => (err && err.status === 403 ? "not allowed" : "save failed");
  const showFlash = (flash, ok, msg) => {
    flash.classList.toggle("err", !ok);
    flash.textContent = ok ? "saved" : msg;
    flash.classList.add("show");
    clearTimeout(flash._t);
    flash._t = setTimeout(() => flash.classList.remove("show", "err"), ok ? 1400 : 2600);
  };

  const gates = {}; // key → gate rocker el, for dependent gating
  const syncDeps = () => view.querySelectorAll("[data-depends]").forEach((row) => {
    const gate = gates[row.dataset.depends];
    const active = gate && gate.querySelector("button.active");
    const on = !!active && active.textContent.trim() === "on";
    row.classList.toggle("dim", !on);
    row.querySelectorAll("input").forEach((i) => { i.disabled = !on; });
  });
  const setSegActive = (seg, label) => {
    seg.querySelectorAll("button").forEach((b) => b.classList.toggle("active", b.textContent.trim() === label));
    placeThumb(seg, true);
  };

  const panels = el("div", { className: "config-panels" });
  for (const panel of CONFIG_SCHEMA) {
    const p = el("div", { className: "panel" });
    p.style.setProperty("--tc", panel.tc); // CSSOM (CSP forbids inline style attrs)
    const phead = el("div", { className: "panel-head" }, el("span", { className: "dot" }), el("h2", { textContent: panel.title }));
    if (panel.note) phead.append(el("span", { className: "eyebrow ph-note", textContent: panel.note }));
    p.append(phead);
    const sec = el("div", { className: "section" });
    for (const f of panel.fields) sec.append(configRow(f));
    p.append(sec);
    panels.append(p);
  }
  view.append(panels);

  // Segmented rockers commit on click; initRockers has already flipped .active, so
  // revert restores the last saved label from data-val on failure.
  initRockers(view, (btn, seg) => {
    const flash = seg.closest(".ctl").querySelector(".flash");
    const label = btn.textContent.trim();
    const val = seg.dataset.bool ? label === "on" : label;
    if (seg.dataset.bool) syncDeps();
    patch(seg.dataset.key, val)
      .then(() => { seg.dataset.val = label; showFlash(flash, true); })
      .catch((err) => { setSegActive(seg, seg.dataset.val); if (seg.dataset.bool) syncDeps(); showFlash(flash, false, errMsg(err)); });
  });
  placeThumbsIn(view, false);
  syncDeps();

  // Per-doc_type policy editor over GET/PATCH /admin/doc-type-policies: view/edit
  // prunable + expiration_age_days, reusing the panel/rocker/infield patterns.
  const policyHintText = (prunable) => prunable ? "perishable — auto-deleted at its expiration age" : "never auto-deleted";
  const policyPatch = (docType, body) => {
    beginSave();
    return apiFetch("/admin/doc-type-policies", { method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ doc_type: docType, ...body }) })
      .then(() => { endSave(true); }).catch((err) => { endSave(false); throw err; });
  };
  let pol = null;
  try {
    pol = await apiFetch("/admin/doc-type-policies");
  } catch (_err) {
    pol = null; // non-fatal: the global-config page still stands without the editor
  }
  if (seq !== _renderSeq) return;
  if (pol && Array.isArray(pol.rows)) {
    const eff = pol.effective || {};
    const panel = el("div", { className: "panel" });
    panel.style.setProperty("--tc", "var(--violet)");
    const phead = el("div", { className: "panel-head" }, el("span", { className: "dot" }), el("h2", { textContent: "Document type policies" }));
    phead.append(el("span", { className: "eyebrow ph-note", textContent: "prunable + expiration" }));
    panel.append(phead);
    const psec = el("div", { className: "section" });
    for (const r of pol.rows) psec.append(policyRow(r.doc_type, eff[r.doc_type] || {}));
    panel.append(psec);
    panels.append(panel);
    initRockers(panel, (btn, seg) => {
      const prow = seg.closest(".toggle-row");
      const flash = prow.querySelector(".flash");
      const label = btn.textContent.trim();
      policyPatch(seg.dataset.docType, { prunable: label === "on" })
        .then(() => { seg.dataset.val = label; if (prow._hint) prow._hint.textContent = policyHintText(label === "on"); showFlash(flash, true); })
        .catch((err) => { setSegActive(seg, seg.dataset.val); showFlash(flash, false, errMsg(err)); });
    });
    placeThumbsIn(panel, false);
  }

  function policyRow(dt, eff) {
    const prunable = !!eff.Prunable;
    const k = el("span", { className: "k" }, document.createTextNode(dt));
    const hint = el("small", { textContent: policyHintText(prunable) });
    const lbl = el("div", { className: "lbl" }, k, hint);
    const flash = el("span", { className: "flash", textContent: "saved" });
    const ctl = el("div", { className: "ctl" }, flash);
    const row = el("div", { className: "toggle-row" }, lbl, ctl);
    row._hint = hint;

    const inp = el("input", {});
    inp.inputMode = "numeric";
    inp.value = String(eff.ExpirationAgeDays == null ? 0 : eff.ExpirationAgeDays);
    const box = el("div", { className: "infield" }, inp, el("span", { className: "unit", textContent: "days" }));

    const seg = el("div", { className: "segmented seg-inline" });
    seg.dataset.docType = dt;
    seg.dataset.val = prunable ? "on" : "off";
    for (const opt of ["off", "on"]) {
      const b = el("button", { type: "button", textContent: opt });
      if ((opt === "on") === prunable) b.classList.add("active");
      seg.append(b);
    }
    ctl.append(box, seg);

    let last = inp.value;
    const commit = () => {
      if (inp.value === last) return;
      const raw = String(inp.value).trim();
      if (!/^\d+$/.test(raw)) { box.classList.add("err"); showFlash(flash, false, "not a number"); return; }
      box.classList.remove("err");
      policyPatch(dt, { expiration_age_days: parseInt(raw, 10) }).then(() => {
        last = inp.value;
        box.classList.add("saved"); setTimeout(() => box.classList.remove("saved"), 900); showFlash(flash, true);
      }).catch((err) => { inp.value = last; box.classList.add("err"); showFlash(flash, false, errMsg(err)); });
    };
    inp.addEventListener("change", commit);
    inp.addEventListener("blur", commit);
    inp.addEventListener("keydown", (e) => {
      if (e.key === "Enter") { e.preventDefault(); inp.blur(); }
      else if (e.key === "Escape") { inp.value = last; box.classList.remove("err"); flash.classList.remove("show", "err"); inp.blur(); }
    });
    inp.addEventListener("input", () => { box.classList.remove("err"); flash.classList.remove("show", "err"); });
    return row;
  }

  function configRow(f) {
    const value = cfg ? cfg[f.key] : undefined;
    const k = el("span", { className: "k" }, document.createTextNode(f.label + " "));
    if (f.env) k.append(el("span", { className: "env", textContent: f.env }));
    const lbl = el("div", { className: "lbl" }, k);
    if (f.desc || f.def) {
      const small = el("small", { textContent: f.desc || "" });
      if (f.def) small.append(document.createTextNode(f.desc ? " · " : ""), el("b", { textContent: f.def }));
      lbl.append(small);
    }
    const flash = el("span", { className: "flash", textContent: "saved" });
    const ctl = el("div", { className: "ctl" }, flash);
    const row = el("div", { className: "toggle-row" }, lbl, ctl);
    if (f.depends) row.dataset.depends = f.depends;

    if (f.ctl === "seg") {
      const seg = el("div", { className: "segmented seg-inline" });
      seg.dataset.key = f.key;
      const cur = f.bool ? (value ? "on" : "off") : (value == null ? "" : String(value));
      seg.dataset.val = cur;
      if (f.bool) { seg.dataset.bool = "1"; gates[f.key] = seg; }
      for (const opt of f.options) {
        const b = el("button", { type: "button", textContent: opt });
        if (opt === cur) b.classList.add("active");
        seg.append(b);
      }
      ctl.append(seg); // initRockers(view,…) wires the thumb + commit
    } else {
      const inp = el("input", {});
      if (f.type === "int") inp.inputMode = "numeric";
      else if (f.type === "float") inp.inputMode = "decimal";
      if (f.width === "wide") inp.className = "wide";
      else if (f.width === "num-wide") inp.className = "num-wide";
      if (f.placeholder) inp.placeholder = f.placeholder;
      inp.value = value == null ? "" : String(value);
      const box = el("div", { className: "infield" }, inp);
      if (f.unit) box.append(el("span", { className: "unit", textContent: f.unit }));
      ctl.append(box);
      let last = inp.value;
      const commit = () => {
        if (inp.value === last) return;
        const r = configValidate(f, inp.value);
        if (!r.ok) { box.classList.add("err"); showFlash(flash, false, r.msg); return; }
        box.classList.remove("err");
        patch(f.key, r.val).then(() => {
          last = inp.value;
          box.classList.add("saved"); setTimeout(() => box.classList.remove("saved"), 900); showFlash(flash, true);
        }).catch((err) => { inp.value = last; box.classList.add("err"); showFlash(flash, false, errMsg(err)); });
      };
      inp.addEventListener("change", commit);
      inp.addEventListener("blur", commit);
      inp.addEventListener("keydown", (e) => {
        if (e.key === "Enter") { e.preventDefault(); inp.blur(); }
        else if (e.key === "Escape") { inp.value = last; box.classList.remove("err"); flash.classList.remove("show", "err"); inp.blur(); }
      });
      inp.addEventListener("input", () => { box.classList.remove("err"); flash.classList.remove("show", "err"); });
    }
    return row;
  }
}

// ── Metrics dashboard ─────────────────────────────────────────────────────────
// Admin-only page over GET /api/admin/metrics: event counts + live flagged/archived
// gauges + top-accessed docs over a selectable window. Read-only, no external libs.

// mShortId renders a UUID as a short {text,title} cell (full id on hover).
function mShortId(id) { return id ? { text: String(id).slice(0, 8), title: String(id) } : { text: "—" }; }

// mTable builds an .admin-table from headers + rows (each cell a string or a
// {text,title} tooltip cell); an empty rows list renders the `empty` message.
function mTable(headers, rows, empty) {
  if (!rows.length) return el("p", { className: "state-msg", textContent: empty });
  const td = (c) => (c && typeof c === "object" && "node" in c)
    ? el("td", {}, c.node)
    : (c && typeof c === "object" && "text" in c)
      ? el("td", { textContent: c.text, title: c.title || "" })
      : el("td", { textContent: String(c) });
  const thead = el("thead", {}, el("tr", {}, ...headers.map((hd) => el("th", { textContent: hd }))));
  const tbody = el("tbody", {}, ...rows.map((cells) => el("tr", {}, ...cells.map(td))));
  return el("div", { className: "admin-table-wrap" }, el("table", { className: "admin-table" }, thead, tbody));
}

async function renderMetrics(days = 30) {
  const seq = ++_renderSeq;
  navStack.length = 0;
  view.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  let m;
  try {
    m = await apiFetch(`/admin/metrics?days=${days}&top=10`);
  } catch (err) {
    if (seq === _renderSeq) showError(err);
    return;
  }
  if (seq !== _renderSeq) return; // navigated away during the fetch (B7)
  view.replaceChildren();

  const winSeg = el("div", { className: "segmented seg-inline" },
    ...[7, 30, 90].map((d) => {
      const b = el("button", { type: "button", textContent: d + "d" });
      if (d === days) b.classList.add("active");
      return b;
    }));
  view.append(el("div", { className: "view-head" },
    el("h1", { className: "mem-title" }, document.createTextNode("Metrics "),
      el("span", { className: "pill pill--cool", textContent: "admins only" })),
    winSeg));

  const totals = { access: 0, verify: 0, cleanup: 0 };
  for (const c of (m.counts || [])) totals[c.event_type] = (totals[c.event_type] || 0) + c.count;
  view.append(el("div", { className: "legend" },
    el("span", { className: "pill pill--cool", textContent: "access " + totals.access }),
    el("span", { className: "pill pill--ok", textContent: "verify " + totals.verify }),
    el("span", { className: "pill pill--warn", textContent: "cleanup " + totals.cleanup }),
    el("span", { className: "count", textContent: `window ${m.window_days}d · since ${fmtDate(m.since)}` })));

  const panel = (title, tc, note, body) => {
    const p = el("div", { className: "panel" });
    p.style.setProperty("--tc", tc); // CSSOM (CSP forbids inline style attrs)
    const phead = el("div", { className: "panel-head" }, el("span", { className: "dot" }), el("h2", { textContent: title }));
    if (note) phead.append(el("span", { className: "eyebrow ph-note", textContent: note }));
    p.append(phead, el("div", { className: "section" }, body));
    return p;
  };

  const countRows = (m.counts || []).map((c) => [mShortId(c.tenant_id), c.doc_type, c.event_type, c.count]);
  const gauges = new Map();
  const gkey = (g) => g.tenant_id + "|" + g.doc_type;
  const gget = (g) => gauges.get(gkey(g)) || { t: g.tenant_id, dt: g.doc_type, flagged: 0, soon: 0, archived: 0 };
  for (const g of (m.flagged_sections || [])) { const e = gget(g); e.flagged = g.count; gauges.set(gkey(g), e); }
  for (const g of (m.soon_sections || [])) { const e = gget(g); e.soon = g.count; gauges.set(gkey(g), e); }
  for (const g of (m.archived_documents || [])) { const e = gget(g); e.archived = g.count; gauges.set(gkey(g), e); }
  const gaugeRows = [...gauges.values()].map((g) => [mShortId(g.t), g.dt, g.flagged, g.soon, g.archived]);
  const topRows = (m.top_accessed || []).map((d) => [
    { text: d.title || d.path || String(d.doc_id).slice(0, 8), title: d.path || String(d.doc_id) },
    d.doc_type, mShortId(d.tenant_id), d.count,
  ]);

  const panels = el("div", { className: "config-panels" });
  panels.append(
    panel("Event counts", "var(--accent)", "over the window", mTable(["Tenant", "Doc type", "Event", "Count"], countRows, "No events recorded in this window.")),
    panel("Liveness gauges", "var(--warn)", "live", mTable(["Tenant", "Doc type", "Flagged", "Soon", "Archived"], gaugeRows, "No flagged sections or archived documents.")),
    panel("Top accessed", "var(--cool)", "from the event log", mTable(["Document", "Doc type", "Tenant", "Accesses"], topRows, "No access events in this window.")),
  );
  view.append(panels);

  initRockers(view, (btn, seg) => { if (seg === winSeg) renderMetrics(parseInt(btn.textContent, 10)); });
  placeThumbsIn(view, false);
}

// ── Tenants tab ───────────────────────────────────────────────────────────────
// The Tenants tab lists the tenants the caller may manage, split into Shared and
// Personal sub-tabs (GET /api/tenants?type=), with a client-side live filter and
// an admin-only create affordance. Selecting a tenant opens its type-aware panel
// (#tenants/<id>). This replaces the old standalone ACL and Import pages.

let tenantsType = "shared"; // active sub-tab; Shared is the default
const tenantCache = {}; // id → {id,name,type,relation}, populated as lists load

async function renderTenants() {
  const seq = ++_renderSeq;
  navStack.length = 0;
  view.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  let personal, shared;
  try {
    [personal, shared] = await Promise.all([
      apiFetch(`/tenants?type=personal`),
      apiFetch(`/tenants?type=shared`),
    ]);
  } catch (err) { showError(err); return; }
  if (seq !== _renderSeq) return; // discard stale render (B7)
  const rowsByType = { personal: personal || [], shared: shared || [] };
  for (const t of [...rowsByType.personal, ...rowsByType.shared]) tenantCache[t.id] = t;
  view.replaceChildren();

  const head = el("div", { className: "view-head" }, el("h1", { textContent: "Tenants" }));
  view.append(head);
  if (isAdmin) {
    const toggle = el("button", { className: "add-toggle", type: "button", textContent: "+ new tenant" });
    head.append(toggle);
    view.append(newTenantTypeForm(toggle));
  }

  // Personal ⇄ Shared scope rocker (replaces the old #tenant-subtabs)
  const scope = el("div", { className: "segmented", id: "tenant-scope" },
    el("button", { type: "button", className: tenantsType === "personal" ? "active" : "", textContent: "Personal" }),
    el("button", { type: "button", className: tenantsType === "shared" ? "active" : "", textContent: "Shared" }));
  view.append(scope);

  // client-side live filter (name substring / UUID substring), preserved
  const filter = el("input", { className: "text-input tenant-filter", type: "text", placeholder: "filter by name or UUID…", autocomplete: "off" });
  view.append(el("div", { className: "admin-form-fields" }, filter));

  const grid = el("div", { className: "tenant-grid" });
  view.append(grid);

  function draw() {
    const f = filter.value.trim().toLowerCase();
    grid.replaceChildren();
    const shown = rowsByType[tenantsType].filter((t) =>
      !f || (t.name || "").toLowerCase().includes(f) || (t.id || "").toLowerCase().includes(f));
    if (!shown.length) {
      grid.append(el("p", { className: "state-msg", textContent: tenantsType === "personal" ? "No personal tenants." : "No tenants." }));
      return;
    }
    for (const t of shown) {
      const card = el("div", { className: "tenant-card" });
      card.style.setProperty("--tc", tenantColor(t.id));
      card.append(
        el("span", { className: "dot" }),
        el("div", {},
          el("div", { className: "nm", textContent: t.name || "(unnamed)" })),
        el("span", { className: "spacer" }));
      card.addEventListener("click", () => { location.hash = "tenants/" + t.id; });
      grid.append(card);
    }
  }
  filter.addEventListener("input", draw);
  draw();

  initRockers(scope, (btn) => {
    const ty = btn.textContent.trim().toLowerCase() === "shared" ? "shared" : "personal";
    if (ty !== tenantsType) { tenantsType = ty; draw(); }
  });
  placeThumbsIn(view, false);
}

// newTenantTypeForm — admin-only inline create .addform on the Tenants tab: a
// type rocker (personal/shared, pre-picked from the active scope), a name, and
// an owner-email row shown only for personal tenants. POST /api/admin/tenants
// (body { name, type }, plus owner_email when a personal owner is provided).
function newTenantTypeForm(toggle) {
  const form = el("div", { className: "addform" });
  form.hidden = true;

  const typeSeg = el("div", { className: "segmented seg-inline", id: "new-tenant-type" },
    el("button", { type: "button", className: "active", textContent: "personal" }),
    el("button", { type: "button", textContent: "shared" }));
  form.append(el("div", { className: "af-row" }, el("label", { textContent: "Type" }), typeSeg));

  const nameI = el("input", { className: "text-input", placeholder: "e.g. jdoe, platform" });
  form.append(el("div", { className: "af-row" }, el("label", { textContent: "Name" }), nameI));

  const emailRow = el("div", { className: "af-row" });
  emailRow.dataset.type = "personal";
  const emailI = el("input", { className: "text-input", type: "email", placeholder: "person@example.com" });
  emailRow.append(
    el("label", {}, document.createTextNode("Owner email "), el("span", { className: "desc", textContent: "— whom this personal tenant is for; they become its owner (one per tenant)" })),
    emailI);
  form.append(emailRow);

  const cancel = el("button", { className: "btn af-cancel", type: "button", textContent: "Cancel" });
  const commit = el("button", { className: "btn btn--primary af-commit", type: "button", textContent: "Create tenant" });
  form.append(el("div", { className: "af-actions" }, cancel, commit));

  const currentType = () => (segActive(typeSeg) === "shared" ? "shared" : "personal");
  const applyType = (t) => { emailRow.hidden = t !== "personal"; };

  wireAddToggle(toggle, form, { onOpen: () => {
    const scope = document.querySelector("#tenant-scope button.active");
    const t = scope && scope.textContent.trim().toLowerCase() === "shared" ? "shared" : "personal";
    typeSeg.querySelectorAll("button").forEach((b) => b.classList.toggle("active", b.textContent.trim().toLowerCase() === t));
    applyType(t);
    placeThumb(typeSeg, false);
  } });
  initRockers(typeSeg, (btn) => applyType(btn.textContent.trim().toLowerCase()));
  applyType(currentType());

  commit.addEventListener("click", async () => {
    const name = nameI.value.trim();
    const type = currentType();
    if (!name) { alert("Name is required."); return; }
    commit.disabled = true;
    const body = { name, type };
    if (type === "personal" && emailI.value.trim()) body.owner_email = emailI.value.trim();
    try {
      await apiFetch("/admin/tenants", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      form.hidden = true; toggle.classList.remove("open");
      renderTenants();
    } catch (err) {
      commit.disabled = false;
      alert("Create tenant failed: " + err.message);
    }
  });

  return form;
}

// lookupTenant resolves a tenant by id — from the cache first, else by fetching
// both type lists (a manager sees only their managed shared tenants; an admin
// sees all of each type) and searching them. Returns null if not manageable.
async function lookupTenant(id) {
  if (tenantCache[id]) return tenantCache[id];
  const lists = await Promise.all(
    ["shared", "personal"].map((ty) => apiFetch(`/tenants?type=${ty}`).catch(() => [])),
  );
  for (const list of lists) for (const t of (list || [])) tenantCache[t.id] = t;
  return tenantCache[id] || null;
}

// renderTenantPanel draws the type-aware per-tenant panel for #tenants/<id>. All
// sections target the route tenant (never a picker). Shared tenants get
// Members/ACL + per-doc sharing + Import; personal tenants get API keys + Import
// (keys are refused for shared tenants; personal tenants have a single owner and
// no members). Both get a "view this tenant's memories" link. No document browser.
async function renderTenantPanel(id) {
  const seq = ++_renderSeq;
  navStack.length = 0;
  view.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
  let t;
  try { t = await lookupTenant(id); } catch (err) { showError(err); return; }
  if (seq !== _renderSeq) return; // discard stale render (B7)
  if (!t) {
    view.replaceChildren(el("p", { className: "state-msg state-err", textContent: "Tenant not found or not manageable." }));
    return;
  }
  view.replaceChildren();

  view.append(backButton("← Tenants", () => { location.hash = "tenants"; }));

  const panel = el("div", { className: "panel" });

  const phead = el("div", { className: "panel-head" });
  phead.style.setProperty("--tc", tenantColor(t.id));
  const viewMem = el("button", { className: "btn", type: "button", textContent: "View memories" });
  viewMem.addEventListener("click", () => { memFilter = { id: t.id, name: t.name, type: t.type }; location.hash = "memories"; });
  phead.append(
    el("span", { className: "dot" }),
    tenantNameHead(t),
    el("span", { className: "spacer" }),
    viewMem,
    copyIdBtn(t.id, shortId(t.id), "Copy full tenant ID"));
  panel.append(phead);

  // Settings rockers: self-service lock + enforcement toggles. tenantSettingsSection
  // loads current values and persists changes (reveals only to a manager/admin).
  panel.append(tenantSettingsSection(t));

  if (t.type === "personal") {
    // Personal: API keys + Import. No member management (single-owner tenant).
    let keys;
    try { keys = (await apiFetch(`/admin/tenants/${id}/keys`)) || []; }
    catch (err) { keys = null; panel.append(el("div", { className: "section" }, el("p", { className: "state-msg state-err", textContent: "Failed to load keys: " + err.message }))); }
    if (keys) panel.append(keysSection(t, keys, () => renderTenantPanel(id)));
    // Incoming grants belong to the signed-in user: only their own tenant shows them.
    if (storableTenants.some((x) => x.tenant.id === t.id && x.relation === "owner")) {
      // Started together so both share one in-flight loadShared fetch.
      panel.append(...(await Promise.all([incomingAccessSection(t), outgoingAccessSection(t)])));
    }
    panel.append(importSection(id));
  } else {
    // Shared: Members/ACL + per-doc guest sharing + Import. No API keys (refused
    // for shared tenants by the backend).
    panel.append(tenantMembersSection(id));
    panel.append(aclDocumentSection());
    panel.append(importSection(id));
  }

  if (seq !== _renderSeq) return; // discard: navigated away during the keys fetch (B7)
  view.append(panel);
  initRockers(view);          // wire settings + addform rockers in this panel
  placeThumbsIn(view, false); // position the visible ones
}

// tenantNameHead renders the panel's tenant name. Admins get click-to-rename
// (PATCH /admin/tenants/{id}, reusing inlineEdit + a hover pencil cue); on commit
// the new name propagates to viewMem/memFilter via the mutated t and the cache.
// Non-admins get a static heading.
function tenantNameHead(t) {
  const h2 = el("h2", { textContent: t.name || "(unnamed)" });
  if (!isAdmin) return h2;
  inlineEdit(h2, t.name || "", async (name) => {
    const next = name.trim();
    if (!next) throw new Error("name cannot be empty");
    await apiFetch("/admin/tenants/" + t.id, {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name: next }),
    });
    t.name = next;
    if (tenantCache[t.id]) tenantCache[t.id].name = next;
    return next;
  });
  const pencil = el("button", { className: "pencil", type: "button", title: "Rename tenant" }, icon(ICON_PENCIL));
  pencil.addEventListener("click", () => { if (h2.isConnected) h2.click(); });
  return el("span", { className: "name-edit" }, h2, pencil);
}

// tenantMembersSection — the tenant-membership grants (viewer/member/manager)
// for a fixed tenant id, extracted from the old renderAcl so it renders bound to
// the route tenant with no dropdown. Same /acl/tenants/{id}/grants endpoints.
function tenantMembersSection(tenantID) {
  const sec = el("div", { className: "section" });
  const eyebrow = el("span", { className: "eyebrow", textContent: "members" });
  const toggle = el("button", { className: "add-toggle", type: "button", textContent: "+ invite" });
  sec.append(el("div", { className: "sec-head-row" }, eyebrow, toggle));

  // invite addform (email + role rocker) → POST grant
  const form = el("div", { className: "addform" });
  form.hidden = true;
  const emailI = el("input", { className: "text-input", type: "email", placeholder: "name@example.com" });
  const roleSeg = el("div", { className: "segmented seg-inline" },
    el("button", { type: "button", className: "active", textContent: "viewer" }),
    el("button", { type: "button", textContent: "member" }));
  if (canGrantManager()) roleSeg.append(el("button", { type: "button", textContent: "manager" }));
  form.append(el("div", { className: "af-inline" },
    el("div", { className: "af-row" }, el("label", { textContent: "Email" }), emailI),
    el("div", { className: "af-row af-compact" }, el("label", { textContent: "Role" }), roleSeg)));
  const cancel = el("button", { className: "btn af-cancel", type: "button", textContent: "Cancel" });
  const commit = el("button", { className: "btn btn--primary af-commit", type: "button", textContent: "Send invite" });
  form.append(el("div", { className: "af-actions" }, cancel, commit));
  sec.append(form);
  wireAddToggle(toggle, form);

  const body = el("div");
  sec.append(body);

  async function load() {
    body.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
    let grants;
    try {
      grants = await apiFetch(`/acl/tenants/${tenantID}/grants`);
    } catch (err) {
      body.replaceChildren(el("p", { className: "state-msg state-err", textContent: "Failed to load grants: " + err.message }));
      return;
    }
    body.replaceChildren();
    const list = grants || [];
    eyebrow.textContent = "members · " + list.length;
    if (!list.length) { body.append(el("p", { className: "meta", textContent: "no members" })); return; }
    for (const g of list) body.append(memberRow(tenantID, g, load));
  }

  commit.addEventListener("click", async () => {
    const email = emailI.value.trim();
    if (!email) { alert("Email is required."); return; }
    commit.disabled = true;
    const relation = segActive(roleSeg) || "member";
    try {
      await apiFetch(`/acl/tenants/${tenantID}/grants`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ email, relation }),
      });
      emailI.value = ""; form.hidden = true; toggle.classList.remove("open");
      await load();
    } catch (err) {
      alert("Invite failed: " + err.message);
    } finally {
      commit.disabled = false;
    }
  });

  load().catch(showError);
  return sec;
}

// memberRow renders one tenant grant as a .member-row: avatar (initials, tinted
// via --av), name/email, role tag (mgr accent for managers), and a hover Remove
// (DELETE /acl/tenants/{id}/grants).
function memberRow(tenantID, g, onRevoked) {
  const email = g.email || "";
  const local = email.replace(/@.*/, "");
  const isWildcard = g.subject_id === "*";
  let avatar, nm, sub;
  if (isWildcard) {
    avatar = el("span", { className: "avatar wild" });
    avatar.innerHTML = ICON_PUBLIC;
    nm = "Public";
    sub = "anyone (user:*)";
  } else {
    avatar = el("span", { className: "avatar", textContent: (local.slice(0, 2) || "?").toUpperCase() });
    avatar.style.setProperty("--av", tenantColor(email || g.relation));
    nm = local || email;
    sub = email;
  }
  const who = el("div", { className: "who" },
    el("div", { className: "nm", textContent: nm }),
    el("small", { textContent: sub }));
  const roleTag = el("span", { className: "role-tag" + (g.relation === "manager" ? " mgr" : ""), textContent: g.relation || "" });
  const revoke = el("button", { className: "btn btn--danger", type: "button", textContent: "Remove" });
  wireDestructiveAction(revoke, {
    confirm: `Revoke ${g.relation} for ${email}?`,
    request: {
      path: `/acl/tenants/${tenantID}/grants`,
      opts: { method: "DELETE", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email: g.email, relation: g.relation }) },
    },
    onDone: onRevoked,
    errorPrefix: "Revoke failed",
  });
  return el("div", { className: "member-row" + (isWildcard ? " wild" : "") }, avatar, who, roleTag, el("div", { className: "row-actions" }, revoke));
}

// importSection — the upload/poll import flow (dropzone) with the target tenant
// fixed to a passed id. Same /import + /import/{id} endpoints (multipart
// "archive" + "tenant_id").
function importSection(tenantID) {
  const sec = el("div", { className: "section" });
  sec.append(el("span", { className: "eyebrow", textContent: "import archive" }));

  const fileInput = el("input", { type: "file", accept: ".zip" });
  fileInput.hidden = true;
  const dz = el("label", { className: "dropzone" },
    icon(ICON_UPLOAD),
    el("span", { className: "dz-hint" }, el("b", { textContent: "Choose a file" }), document.createTextNode(" or drop it here")),
    el("span", { className: "dz-sub", textContent: "markdown archive · .zip" }),
    fileInput);
  sec.append(dz);

  sec.append(el("div", { className: "import-note" }, icon(ICON_INFO),
    el("span", {},
      document.createTextNode("Each file's path inside the zip decides where it lands: "),
      el("code", { textContent: "category/slug.md" }),
      document.createTextNode(" or "),
      el("code", { textContent: "category/subcategory/slug.md" }),
      document.createTextNode(" (subcategory optional). Put those category folders at the top level of the zip — don't wrap them in a parent folder, or that folder becomes the category and everything lands under "),
      el("code", { textContent: "misc/" }),
      document.createTextNode(". Importing "),
      el("b", { textContent: "overwrites" }),
      document.createTextNode(" a document whose path matches, creates one at a new path, and leaves documents not in the zip untouched."))));

  const importBtn = el("button", { className: "btn btn--primary", type: "button", textContent: "Import" });
  importBtn.disabled = true;
  const actions = el("div", { className: "import-actions" }, importBtn);
  // Delete tenant — admin-only, right-aligned on the Import row; the default pool can't be deleted.
  if (isAdmin && tenantID !== DEFAULT_TENANT_ID) {
    const delTenant = el("button", { className: "btn btn--danger", type: "button", textContent: "Delete tenant" });
    wireDestructiveAction(delTenant, {
      confirm: "Permanently delete this tenant and ALL its memories, API keys, and grants? This cannot be undone.",
      request: { path: `/admin/tenants/${tenantID}`, opts: { method: "DELETE" } },
      onDone: () => { location.hash = "tenants"; },
      errorPrefix: "Delete tenant failed",
    });
    actions.append(el("span", { className: "spacer" }), delTenant);
  }
  sec.append(actions);

  const progress = el("div", { className: "import-progress" });
  sec.append(progress);

  let activeTimer = null; // guards against overlapping polls
  let chosen = null;
  const dzHint = () => dz.querySelector(".dz-hint");
  function setChosen(file) {
    chosen = file || null;
    importBtn.disabled = !chosen;
    dzHint().replaceChildren(chosen
      ? el("b", { textContent: chosen.name })
      : el("b", { textContent: "Choose a file" }));
  }
  fileInput.addEventListener("change", () => setChosen(fileInput.files[0]));

  // A hidden file input isn't a drop target, so wire drag/drop on the label
  // itself — otherwise a dropped file triggers the browser default (navigate to
  // the file) and unloads the SPA.
  dz.addEventListener("dragover", (e) => { e.preventDefault(); dz.classList.add("dz--over"); });
  dz.addEventListener("dragleave", () => dz.classList.remove("dz--over"));
  dz.addEventListener("drop", (e) => {
    e.preventDefault();
    dz.classList.remove("dz--over");
    const f = e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0];
    if (f) setChosen(f);
  });

  importBtn.addEventListener("click", async () => {
    if (!chosen) return;
    if (activeTimer) { clearInterval(activeTimer); activeTimer = null; }
    importBtn.disabled = true;
    progress.replaceChildren();
    try {
      const body = new FormData();
      body.append("archive", chosen);
      body.append("tenant_id", tenantID);
      // No Content-Type header: the browser sets the multipart boundary itself.
      const job = await apiFetch("/import", { method: "POST", body });
      fileInput.value = ""; chosen = null;
      dzHint().replaceChildren(el("b", { textContent: "Choose a file" }), document.createTextNode(" or drop it here"));
      renderImportProgress(progress, job);
      activeTimer = pollImportJob(progress, job.id, job.tenant_id || tenantID, () => { activeTimer = null; });
    } catch (err) {
      progress.replaceChildren(el("p", { className: "state-msg state-err", textContent: "Upload failed: " + err.message }));
    } finally {
      importBtn.disabled = !chosen;
    }
  });

  return sec;
}

// ── ACL grant helpers (shared by the per-tenant panel) ───────────────────────

// canGrantManager gates the "manager" option in a tenant grant-relation
// <select> (design.md §6 ceiling: appointing a manager requires tenant#admin
// or system admin). /tenants/writable cannot tell a real tenant#admin apart
// from a plain tenant#manager for a non-system-admin caller — WritableTenants
// labels both relations "manager" — so the UI conservatively offers this
// option only to system admins. A genuine tenant#admin can still grant it
// directly against the API; the backend enforces the real ceiling regardless
// of what this UI offers.
function canGrantManager() {
  return isAdmin;
}

// ── Import job progress (shared by importSection) ─────────────────────────────
// Upload a .zip archive -> POST /import (multipart: "archive" + "tenant_id") ->
// 202 {id, status, tenant_id}; poll GET /import/{id}?tenant_id=<t> until a
// terminal state (succeeded/failed), rendering the running counts.

const IMPORT_POLL_MS = 1500;

// renderImportProgress renders one job's state + counts into `container`,
// replacing whatever was there before — each poll tick calls this fresh.
function renderImportProgress(container, job) {
  container.replaceChildren();
  const badge = el("span", {
    className: `import-status-badge import-status-${job.status}`,
    textContent: job.status,
  });
  container.append(el("p", {}, "Job ", el("code", { textContent: job.id }), " — ", badge));
  container.append(el("div", { className: "import-counts" },
    el("span", { textContent: `total ${job.total ?? 0}` }),
    el("span", { textContent: `imported ${job.imported ?? 0}` }),
    el("span", { textContent: `skipped ${job.skipped ?? 0}` }),
    el("span", { textContent: `failed ${job.failed ?? 0}` }),
  ));
  if (job.status === "failed" && job.error) {
    container.append(el("p", { className: "state-msg state-err", textContent: job.error }));
  }
}

// pollImportJob polls GET /import/{id}?tenant_id=<t> on an interval until
// the job reaches a terminal state (succeeded/failed), then stops polling and
// calls onDone. tenantID scopes the lookup to the tenant the job was targeted at
// (an admin may import into a tenant other than their key's own). Returns the
// interval id so the caller can cancel it early (e.g. a new upload superseding
// this one).
function pollImportJob(container, id, tenantID, onDone) {
  const timer = setInterval(async () => {
    // Self-cancel once our target node is detached (route() replaced the panel):
    // stops an orphaned interval writing to a dead node, and a duplicate interval
    // spawning on return. isConnected is false once replaceChildren detached it. (R12)
    if (!container.isConnected) { clearInterval(timer); onDone(); return; }
    let job;
    try {
      const q = tenantID ? "?tenant_id=" + encodeURIComponent(tenantID) : "";
      job = await apiFetch("/import/" + id + q);
    } catch (err) {
      clearInterval(timer);
      onDone();
      if (container.isConnected) container.append(el("p", { className: "state-msg state-err", textContent: "Status check failed: " + err.message }));
      return;
    }
    if (!container.isConnected) { clearInterval(timer); onDone(); return; } // detached during the await
    renderImportProgress(container, job);
    if (job.status === "succeeded" || job.status === "failed") {
      clearInterval(timer);
      onDone();
    }
  }, IMPORT_POLL_MS);
  return timer;
}

// ── Tenant membership grants (used by tenantMembersSection) ───────────────────

// tenantSettingsSection renders the enforcement toggles as segmented rockers: the
// self-service lock (admin-only, PATCH /admin/tenants/{id}) plus duplicate_guard /
// cleanup_scan_enabled / metrics (manager-level, PATCH /tenants/{id}/settings).
function tenantSettingsSection(t) {
  const shared = t.type === "shared";
  const frag = document.createDocumentFragment();

  // Both sections stay hidden until GET settings confirms the caller may manage
  // them (a plain member never sees settings).
  const lockSec = el("div", { className: "section" });
  lockSec.hidden = true;
  const lockSeg = el("div", { className: "segmented seg-inline" },
    el("button", { type: "button", textContent: "open" }),
    el("button", { type: "button", textContent: "admin-only" }));
  lockSec.append(el("div", { className: "toggle-row lock-row" },
    el("span", { className: "lk" }, icon(ICON_LOCK)),
    el("div", { className: "lbl" },
      el("b", { textContent: "Self-service lock" }),
      el("small", { textContent: shared ? "admin-only: only managers & system admins change settings or make keys" : "who may change settings & create keys on this tenant" })),
    lockSeg));
  frag.append(lockSec);

  const enf = el("div", { className: "section" });
  enf.hidden = true;
  enf.append(el("span", { className: "eyebrow", textContent: "enforcement" }));
  const dupSeg = el("div", { className: "segmented seg-inline" },
    el("button", { type: "button", textContent: "off" }),
    el("button", { type: "button", textContent: "on" }));
  enf.append(el("div", { className: "toggle-row" },
    el("div", { className: "lbl" }, document.createTextNode("Duplicate guard "), el("small", { textContent: "refuse near-duplicate memories on write" })),
    dupSeg));
  const cleanSeg = el("div", { className: "segmented seg-inline" },
    el("button", { type: "button", textContent: "off" }),
    el("button", { type: "button", textContent: "on" }));
  enf.append(el("div", { className: "toggle-row" },
    el("div", { className: "lbl" }, document.createTextNode("Cleanup scan "), el("small", { textContent: "nightly near-duplicate sweep" })),
    cleanSeg));
  const metricsSeg = el("div", { className: "segmented seg-inline" },
    el("button", { type: "button", textContent: "off" }),
    el("button", { type: "button", textContent: "on" }));
  enf.append(el("div", { className: "toggle-row" },
    el("div", { className: "lbl" }, document.createTextNode("Metrics "), el("small", { textContent: "record access/verify/cleanup usage events" })),
    metricsSeg));
  const errLine = el("div", { className: "state-err" });
  errLine.hidden = true;
  enf.append(errLine);
  frag.append(enf);

  const setActive = (seg, label) =>
    seg.querySelectorAll("button").forEach((b) => b.classList.toggle("active", b.textContent.trim().toLowerCase() === label));
  const showErr = (m) => { errLine.textContent = m; errLine.hidden = false; setTimeout(() => { errLine.hidden = true; }, 4000); };

  let current = null; // last saved settings, for optimistic revert-on-error

  function applyState(s) {
    if (!s) return;
    setActive(lockSeg, s.effective_self_service_policy === "admin_only" ? "admin-only" : "open");
    setActive(dupSeg, s.duplicate_guard ? "on" : "off");
    setActive(cleanSeg, s.cleanup_scan_enabled ? "on" : "off");
    setActive(metricsSeg, s.metrics_enabled ? "on" : "off");
    placeThumbsIn(lockSec, false);
    placeThumbsIn(enf, false);
  }
  async function save(path, patch) {
    try {
      current = await apiFetch(path, { method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify(patch) });
    } catch (err) {
      showErr(err.status === 403 ? "Not allowed to change that here." : "Couldn't save: " + err.message);
      applyState(current); // revert the rocker to the last saved value
    }
  }

  // Persist on toggle. The three enforcement toggles hit the self-service settings
  // surface (manager-level, honoring the self-service lock); the lock itself is
  // admin-only and goes through the admin tenant patch. initRockers here marks the
  // rockers ready, so the panel's later global initRockers(view) skips them.
  initRockers(frag, (btn, seg) => {
    const val = btn.textContent.trim().toLowerCase();
    if (seg === dupSeg) save(`/tenants/${t.id}/settings`, { duplicate_guard: val === "on" });
    else if (seg === cleanSeg) save(`/tenants/${t.id}/settings`, { cleanup_scan_enabled: val === "on" });
    else if (seg === metricsSeg) save(`/tenants/${t.id}/settings`, { metrics_enabled: val === "on" });
    else if (seg === lockSeg) save(`/admin/tenants/${t.id}`, { self_service_policy: val === "admin-only" ? "admin_only" : "open" });
  });

  // Load current settings; reveal only to a caller who may manage them. The lock
  // is admin-only to CHANGE, so non-admins see it read-only (still informative).
  apiFetch(`/tenants/${t.id}/settings`).then((s) => {
    current = s;
    lockSec.hidden = false; enf.hidden = false;
    applyState(s);
    if (!isAdmin) { lockSeg.style.pointerEvents = "none"; lockSeg.style.opacity = "0.55"; }
  }).catch(() => { /* not manageable by this caller: leave settings hidden */ });

  return frag;
}

// aclDocumentSection renders the per-document guest-sharing section of the
// shared-tenant panel (design.md §9): a document-id input, the doc's current
// guest viewer/editor grants (GET /acl/documents/{id}/grants), and a "share
// with user, read or write" form.
//
// Document-selection UX choice: an id input rather than a list picker. There is
// no cross-tenant document-list endpoint; GET /documents/{id} resolves against
// the caller's readable tenants. A plain id input (paste the UUID from the doc's
// URL or the API) is the simplest picker that doesn't imply a capability the
// backend doesn't have.
// aclDocumentSection — per-document guest sharing for a shared tenant. There is
// no tenant-wide grant-list endpoint (lookup is by document id), so a "+ grant"
// addform (email + document id + access rocker → POST /acl/documents/{id}/grants)
// sits above a document-id loader that renders that doc's grants as .grant-rows.
function aclDocumentSection() {
  const sec = el("div", { className: "section" });
  const toggle = el("button", { className: "add-toggle", type: "button", textContent: "+ grant" });
  sec.append(el("div", { className: "sec-head-row" },
    el("span", { className: "eyebrow", textContent: "access beyond members · single documents" }), toggle));

  const form = el("div", { className: "addform" });
  form.hidden = true;
  const gEmail = el("input", { className: "text-input", type: "email", placeholder: "name@example.com" });
  const gDocId = el("input", { className: "text-input", placeholder: "document id (from its URL or the API)" });
  const accessSeg = el("div", { className: "segmented seg-inline" },
    el("button", { type: "button", className: "active", textContent: "read" }),
    el("button", { type: "button", textContent: "read + write" }));
  form.append(
    el("div", { className: "af-row" }, el("label", { textContent: "User email" }), gEmail),
    el("div", { className: "af-row" }, el("label", { textContent: "Document" }), gDocId, el("span", { className: "hint", textContent: "a single document in this tenant, by id" })),
    el("div", { className: "af-row" }, el("label", { textContent: "Access" }), accessSeg));
  const gCancel = el("button", { className: "btn af-cancel", type: "button", textContent: "Cancel" });
  const gCommit = el("button", { className: "btn btn--primary af-commit", type: "button", textContent: "Grant" });
  form.append(el("div", { className: "af-actions" }, gCancel, gCommit));
  sec.append(form);
  wireAddToggle(toggle, form);

  const idInput = el("input", { className: "text-input", type: "text", placeholder: "document id — grants load as you type" });
  sec.append(el("div", { className: "admin-form-fields" },
    el("span", { className: "admin-form-label", textContent: "Document:" }), idInput));

  const body = el("div");
  sec.append(body);

  async function load(docID) {
    docID = (docID || idInput.value).trim();
    if (!docID) return;
    idInput.value = docID;
    body.replaceChildren(el("p", { className: "state-msg", textContent: "loading…" }));
    let doc, grants;
    try {
      [doc, grants] = await Promise.all([
        apiFetch(`/documents/${docID}`),
        apiFetch(`/acl/documents/${docID}/grants`),
      ]);
    } catch (err) {
      body.replaceChildren(el("p", { className: "state-msg state-err", textContent: "Failed to load document: " + err.message }));
      return;
    }
    body.replaceChildren();
    const path = [doc.category, doc.subcategory, doc.slug].filter(Boolean).join("/");
    body.append(el("div", { className: "meta", textContent: `${doc.title || doc.slug}  ·  ${path}` }));
    const list = grants || [];
    if (!list.length) { body.append(el("p", { className: "meta", textContent: "no guest grants" })); return; }
    for (const g of list) body.append(grantRow(docID, doc, g, () => load(docID)));
  }

  // No button: typing/pasting a document id loads its grants (debounced).
  let loadTimer;
  idInput.addEventListener("input", () => { clearTimeout(loadTimer); loadTimer = setTimeout(() => load().catch(showError), 350); });
  idInput.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); load().catch(showError); } });

  gCommit.addEventListener("click", async () => {
    const email = gEmail.value.trim(), docID = gDocId.value.trim();
    if (!email || !docID) { alert("Email and document id are required."); return; }
    gCommit.disabled = true;
    const relation = segActive(accessSeg).includes("write") ? "editor" : "viewer";
    try {
      await apiFetch(`/acl/documents/${docID}/grants`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ email, relation }),
      });
      gEmail.value = ""; form.hidden = true; toggle.classList.remove("open");
      await load(docID);
    } catch (err) {
      alert("Grant failed: " + err.message);
    } finally {
      gCommit.disabled = false;
    }
  });

  return sec;
}

// grantRow renders one per-document guest grant as a .grant-row: the subject on
// the left, the document→access chain on the right, and a hover-overlaid Revoke
// (DELETE /acl/documents/{id}/grants).
function grantRow(docID, doc, g, onRevoked) {
  const prefix = [doc.category, doc.subcategory].filter(Boolean).join("/");
  const chain = el("span", { className: "gchain" });
  if (prefix) chain.append(document.createTextNode(prefix + " · "));
  chain.append(el("b", { textContent: doc.slug || "" }), document.createTextNode(" · "), el("span", { className: "gacc", textContent: g.relation === "editor" ? "rw" : "r" }));
  const revoke = el("button", { className: "btn btn--danger", type: "button", textContent: "Revoke" });
  // A folded row (viewer+editor) holds several relations: Revoke removes them all.
  const relations = g.relations && g.relations.length ? g.relations : [g.relation];
  wireDestructiveAction(revoke, {
    confirm: `Revoke access for ${g.email}?`,
    request: relations.map((relation) => ({
      path: `/acl/documents/${docID}/grants`,
      opts: { method: "DELETE", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email: g.email, relation }) },
    })),
    onDone: onRevoked,
    errorPrefix: "Revoke failed",
  });
  return el("div", { className: "grant-row" }, el("span", { className: "subj", textContent: g.email || "" }), chain, el("div", { className: "row-actions" }, revoke));
}

// incomingAccessSection lists the documents shared with the signed-in user
// (GET /acl/shared-with-me): document link, owner and access level.
async function incomingAccessSection(t) {
  const sec = el("div", { className: "section" });
  sec.append(el("div", { className: "sec-head-row" }, el("span", { className: "eyebrow", textContent: "access · documents shared with you" })));
  await loadShared();
  const rows = sharedDocs.map((d) => {
    const link = el("a", { href: "#memories", textContent: [d.category, d.subcategory, d.slug].filter(Boolean).join("/"), title: d.title || "" });
    link.addEventListener("click", (e) => {
      e.preventDefault();
      navStack.push(() => renderTenantPanel(t.id));
      showDocument(d.document_id);
    });
    return [{ node: link }, d.tenant_name || d.tenant_id, d.relation];
  });
  sec.append(mTable(["Document", "Shared by", "Access"], rows, "no documents shared with you"));
  return sec;
}

// outgoingAccessSection lists the single-document grants the signed-in user has
// given on their own documents (loadShared, shared with a concurrent caller),
// each with Revoke. Empty state when nothing is shared.
async function outgoingAccessSection(t) {
  const sec = el("div", { className: "section" });
  sec.append(el("div", { className: "sec-head-row" }, el("span", { className: "eyebrow", textContent: "access · documents you share" })));
  await loadShared();
  const mine = outgoingShares.filter((d) => d.tenant_id === t.id);
  if (!mine.length) {
    sec.append(el("p", { className: "state-msg", textContent: "you have not shared any document" }));
    return sec;
  }
  for (const d of mine) {
    for (const g of d.grants) sec.append(grantRow(d.document_id, d, g, () => renderTenantPanel(t.id)));
  }
  return sec;
}

function keysSection(t, keys, refresh) {
  refresh = refresh || (() => renderTenantPanel(t.id)); // default re-renders the tenant panel
  const sec = el("div", { className: "section" });
  const toggle = el("button", { className: "add-toggle", type: "button", textContent: "+ create key" });
  sec.append(el("div", { className: "sec-head-row" }, el("span", { className: "eyebrow", textContent: "api keys" }), toggle));

  // create addform: .key-config collects label/TTL; .key-create swaps in the
  // .key-reveal that shows the plaintext exactly once.
  const form = el("div", { className: "addform" });
  form.hidden = true;
  const labelI = el("input", { className: "text-input", placeholder: "e.g. laptop, ci" });
  const ttlI = el("input", { type: "number", min: "1", inputMode: "numeric" });
  const ttlField = el("div", { className: "infield" }, ttlI, el("span", { className: "unit", textContent: "days" }));
  const kcCancel = el("button", { className: "btn af-cancel", type: "button", textContent: "Cancel" });
  const kcCreate = el("button", { className: "btn btn--primary key-create", type: "button", textContent: "Create key" });
  const cfg = el("div", { className: "key-config" },
    el("div", { className: "af-row" }, el("label", { textContent: "Label" }), labelI, el("span", { className: "hint", textContent: "names the key so you can tell them apart later" })),
    el("div", { className: "af-row" }, el("label", { textContent: "TTL" }), ttlField, el("span", { className: "hint", textContent: "optional — blank never expires" })),
    el("div", { className: "af-actions" }, kcCancel, kcCreate));
  form.append(cfg);

  // The secret shows once: it lives only in this closure and the visible code
  // node — never in a data-* attribute, sessionStorage, or elsewhere.
  let secret = null;
  const secretCode = el("code", { textContent: "" });
  const copyBtn = el("button", { className: "copy-id", type: "button", title: "Copy key" },
    el("span", { className: "idtext", textContent: "copy" }), icon(ICON_COPY));
  const doneBtn = el("button", { className: "btn btn--primary af-commit", type: "button", textContent: "Done" });
  const reveal = el("div", { className: "key-reveal" },
    el("div", { className: "af-title", textContent: "copy it now — shown once" }),
    el("div", { className: "kv" }, secretCode, copyBtn),
    el("div", { className: "warn-line" }, icon(ICON_WARN), document.createTextNode("Store it in your secret manager — you won't be able to see it again. Rotate to replace.")),
    el("div", { className: "af-actions" }, doneBtn));
  reveal.hidden = true;
  form.append(reveal);
  sec.append(form);
  wireAddToggle(toggle, form);

  // key list
  const list = el("div");
  sec.append(list);
  if (!keys.length) list.append(el("p", { className: "meta", textContent: "no keys" }));
  else for (const k of keys) list.append(keyRow(t, k, refresh));

  flashCopy(copyBtn, () => secret || null);
  kcCreate.addEventListener("click", async () => {
    const label = labelI.value.trim();
    if (!label) { alert("Label is required."); return; }
    kcCreate.disabled = true;
    const body = { label };
    if (ttlI.value) body.expires_in_days = parseInt(ttlI.value, 10);
    try {
      const result = await apiFetch(`/admin/tenants/${t.id}/keys`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      secret = (result && result.key) || "";
      secretCode.textContent = secret;
      cfg.hidden = true; reveal.hidden = false;
    } catch (err) {
      kcCreate.disabled = false;
      alert("Issue key failed: " + err.message);
    }
  });
  doneBtn.addEventListener("click", () => {
    secret = null; secretCode.textContent = ""; // drop the plaintext before rebuilding
    form.hidden = true; toggle.classList.remove("open");
    refresh();
  });

  return sec;
}

function keyRow(t, k, refresh) {
  refresh = refresh || (() => renderTenantPanel(t.id)); // safe default
  const revoked = !!k.revoked_at;
  const expired = !revoked && !!k.expires_at && new Date(k.expires_at).getTime() <= Date.now();
  const dead = revoked || expired;
  const row = el("div", { className: "key-row" + (dead ? " revoked" : "") }); // .revoked = the dead-key visual (dim + strike)

  const label = el("span", { className: "k" }, el("b", { textContent: k.prefix || "key" }));
  if (k.label) label.append(document.createTextNode(" · " + k.label));
  row.append(label);

  if (dead) {
    const status = revoked ? "revoked " + (fmtDate(k.revoked_at) || "") : "expired " + (fmtDate(k.expires_at) || "");
    row.append(el("span", { className: "pill pill--danger", textContent: status }));
    const del = el("button", { className: "btn btn--danger", type: "button", textContent: "Delete" });
    wireDestructiveAction(del, {
      confirm: `Permanently delete this ${revoked ? "revoked" : "expired"} key "${k.label || ""}" (${k.prefix || ""})? This cannot be undone.`,
      request: { path: `/admin/keys/${k.id}/purge`, opts: { method: "DELETE" } },
      onDone: refresh,
      errorPrefix: "Delete key failed",
    });
    row.append(el("div", { className: "row-actions" }, del));
    return row;
  }

  const rotate = el("button", { className: "btn", type: "button", textContent: "Rotate" });
  rotate.addEventListener("click", async () => {
    const g = prompt("Rotate key. Optional grace period in hours (blank = none):", "");
    if (g === null) return; // cancelled
    const body = {};
    const gh = parseInt(g, 10);
    if (g.trim() !== "" && !Number.isNaN(gh)) body.grace_hours = gh;
    rotate.disabled = true;
    try {
      const result = await apiFetch(`/admin/keys/${k.id}/rotate`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      showKeyModal(result);
      refresh();
    } catch (err) {
      rotate.disabled = false;
      alert("Rotate failed: " + err.message);
    }
  });
  const revoke = el("button", { className: "btn btn--danger", type: "button", textContent: "Revoke" });
  wireDestructiveAction(revoke, {
    confirm: `Revoke key "${k.label || ""}" (${k.prefix || ""})?`,
    request: { path: `/admin/keys/${k.id}`, opts: { method: "DELETE" } },
    onDone: refresh,
    errorPrefix: "Revoke key failed",
  });
  row.append(el("div", { className: "row-actions" }, rotate, revoke));
  return row;
}

// showKeyModal displays a freshly minted plaintext key exactly once. The secret
// lives only in this closure variable and the visible field — it is never written
// to sessionStorage/localStorage or a data-* attribute, and it becomes
// unreachable when the overlay is removed on close. Backdrop clicks do NOT close
// the modal, so the key can't be dismissed accidentally before it's copied.
function showKeyModal(result) {
  const key = result && result.key;
  if (!key) return;

  const overlay = el("div", { className: "modal-overlay" });
  const modal = el("div", { className: "modal" });

  modal.append(el("h2", { className: "modal-title", textContent: "API key created" }));
  modal.append(el("p", { className: "modal-warn", textContent: "Shown only once — copy and store it now. You will not be able to see it again." }));

  const meta = [result.label, result.prefix, result.expires_at ? `expires ${fmtDate(result.expires_at)}` : ""].filter(Boolean).join(" · ");
  if (meta) modal.append(el("div", { className: "meta", textContent: meta }));

  modal.append(el("code", { className: "modal-key", textContent: key }));

  const row = el("div", { className: "modal-actions" });
  const copyBtn = el("button", { textContent: "Copy", className: "sec-btn sec-btn-primary", type: "button" });
  flashCopy(copyBtn, () => key, {
    done: "Copied!",
    revert: "Copy",
    ms: 1500,
    addClass: null,
    onError: () => alert("Copy failed — select the key above and copy it manually."),
  });
  const closeBtn = el("button", { textContent: "Done", className: "sec-btn", type: "button" });
  closeBtn.addEventListener("click", () => overlay.remove());
  row.append(copyBtn, closeBtn);
  modal.append(row);

  overlay.append(modal);
  document.body.append(overlay);
  copyBtn.focus();
}

// ── Entry point ───────────────────────────────────────────────────────────────

(async function init() {
  try {
    await handleAuthRedirect();
    if (!sessionStorage.getItem("access_token")) {
      await beginLogin();
      return;
    }
    wireSearch();
    wireChrome();
    await checkAdmin();
    await checkWritable();
    renderTabBar();
    // Single hash router for all top-level views; also renders the initial view.
    window.addEventListener("hashchange", route);
    document.addEventListener("keydown", slashFocus);
    route();
  } catch (err) {
    // beginLogin() throws "redirecting to login" — that's expected; ignore it.
    if (err.message !== "redirecting to login") showError(err);
  }
}());
