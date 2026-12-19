// Helpers, persistent workspace shell, Evidence Inspector, and reusable
// streaming answer view shared across signed-in pages.
const $ = (id) => document.getElementById(id);

function el(tag, attrs, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === "class") node.className = v;
    else if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v === true ? "" : v);
  }
  for (const child of children.flat(Infinity)) {
    if (child != null && child !== false) node.append(child);
  }
  return node;
}

function confirmInline(button, question, yesLabel = "yes") {
  return new Promise((resolve) => {
    const done = (ok) => {
      box.remove();
      button.hidden = false;
      if (!ok) button.focus();
      resolve(ok);
    };
    const yes = el("button", { type: "button", class: "link danger", onclick: () => done(true) }, yesLabel);
    const box = el("span", { class: "confirm", role: "group", "aria-label": question,
      onkeydown: (e) => { if (e.key === "Escape") done(false); } },
      el("span", { class: "confirm-q" }, question), yes, el("button", { type: "button", class: "link", onclick: () => done(false) }, "no"));
    button.hidden = true;
    button.after(box);
    yes.focus();
  });
}

function showError(next, message) {
  const e = el("span", { class: "error inline-error", role: "alert" }, message);
  next.after(e);
  setTimeout(() => e.remove(), 8000);
}

function toLogin() {
  location.assign("/login?next=" + encodeURIComponent(location.pathname + location.search + location.hash));
}

async function call(path, options) {
  const res = await fetch(path, options);
  if (res.status === 401) {
    toLogin();
    throw new Error("signed out");
  }
  return res;
}

async function api(path, options) {
  const res = await call(path, options);
  const body = res.status === 204 ? null : await res.json().catch(() => ({}));
  if (!res.ok) throw new Error((body && body.error) || res.statusText);
  return body;
}

const send = (method, path, data) => api(path, {
  method,
  headers: data === undefined ? {} : { "Content-Type": "application/json" },
  body: data === undefined ? undefined : JSON.stringify(data),
});

const atMost = (e) => `at most about ${Math.round(e.share * 100)}%` +
  (e.share_high ? ` (${Math.round(e.share_low * 100)}–${Math.round(e.share_high * 100)}%)` : "");

const plural = (n, word) => `${Number(n).toLocaleString()} ${word}${n === 1 ? "" : "s"}`;

function ago(iso) {
  const s = Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  if (s < 60) return Math.round(s) + " s ago";
  if (s < 3600) return Math.round(s / 60) + " min ago";
  if (s < 86400) return Math.round(s / 3600) + " h ago";
  return Math.round(s / 86400) + " d ago";
}

function agoShort(iso) {
  const s = Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  if (s < 60) return Math.max(1, Math.round(s)) + "s";
  if (s < 3600) return Math.round(s / 60) + "m";
  if (s < 86400) return Math.round(s / 3600) + "h";
  return Math.round(s / 86400) + "d";
}

const historyKindGlyph = { answer: "✦", web: "◎", search: "⌕" };
const historyKindLabel = { answer: "answer", web: "web", search: "search" };

function hostOf(url) {
  try { return new URL(url).hostname.replace(/^www\./, ""); } catch (_) { return ""; }
}

const glyphs = { queued: "○", running: "●", indexing: "◐", finished: "✓", dropped: "✕", stalled: "!" };
const active = (status) => status === "queued" || status === "running" || status === "indexing";

function stateOf(status) {
  return el("span", { class: "state " + status },
    el("span", { class: "state-glyph", "aria-hidden": "true" }, glyphs[status] || "·"), status);
}

function segValue(name) {
  const on = document.querySelector(`.segmented[data-name="${name}"] .seg[aria-pressed="true"]`);
  return on ? on.dataset.value : "";
}

function setSeg(name, value) {
  const buttons = document.querySelectorAll(`.segmented[data-name="${name}"] .seg`);
  if (![...buttons].some((b) => b.dataset.value === value)) return;
  buttons.forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.value === value)));
}

document.querySelectorAll(".segmented").forEach((group) => {
  group.addEventListener("click", (e) => {
    const button = e.target.closest(".seg");
    if (button) setSeg(group.dataset.name, button.dataset.value);
  });
});

const uploadsPrefix = "https://uploads.arachne.invalid/";
const isUpload = (url) => typeof url === "string" && url.startsWith(uploadsPrefix);
const pageHref = (url) => (isUpload(url) ? "/uploads/" + url.slice(uploadsPrefix.length) : url);

const maxUploadBytes = 32 << 20;

function fileSize(bytes) {
  return bytes < 1 << 20 ? Math.max(1, Math.round(bytes / 1024)) + " KiB" : (bytes / (1 << 20)).toFixed(1) + " MiB";
}

function tooBig(files) {
  return [...files].filter((f) => f.size > maxUploadBytes).map((f) => f.name);
}

async function uploadFiles(labID, files) {
  const form = new FormData();
  for (const file of files) form.append("files", file, file.name);
  return api(`/api/labs/${labID}/uploads`, { method: "POST", body: form });
}

const verdictMarks = { supported: "✓", partly: "~", unsupported: "✗", unchecked: "?" };
const verdictNames = {
  supported: "supported by the cited excerpts",
  partly: "partly supported: some of it is not in the cited excerpts",
  unsupported: "not supported by the cited excerpts",
  unchecked: "not checked",
};

function agreeMark(mark, claim) {
  if (!mark || !(claim.agree > 1)) return;
  mark.textContent = (verdictMarks[claim.verdict] || "?") + claim.agree;
  mark.title = `${verdictNames[claim.verdict] || claim.verdict} · stated by ${claim.agree} pages`;
}

const agreeNote = (claim) => (claim.agree > 1 ? el("span", { class: "agree-note" }, `stated by ${claim.agree} independent texts`) : null);

const fragmentWords = 5;

function textFragment(url, quote) {
  const words = quote.replaceAll("...", "…").split("…").map((piece) => piece.split(/\s+/).filter(Boolean))
    .reduce((best, piece) => (piece.length > best.length ? piece : best), []);
  if (!words.length) return "";
  const escape = (list) => encodeURIComponent(list.join(" ")).replace(/[-!'()*]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase());
  const directive = words.length > 2 * fragmentWords
    ? escape(words.slice(0, fragmentWords)) + "," + escape(words.slice(-fragmentWords)) : escape(words);
  const hash = url.indexOf("#");
  const fragment = hash < 0 ? "" : url.slice(hash + 1);
  if (fragment.includes(":~:")) return url + "&text=" + directive;
  return (hash < 0 ? url : url.slice(0, hash)) + "#" + fragment + ":~:text=" + directive;
}

function quoteLinks(claim, sources) {
  if (!claim.quote || (claim.verdict !== "supported" && claim.verdict !== "partly")) return null;
  const pages = [...new Set(claim.cites || [])].map((n) => sources.find((s) => s.n === n)).filter((s) => s && !isUpload(s.url));
  if (!pages.length) return null;
  return el("span", {}, pages.map((s, i) => [i ? " · " : null,
    el("a", { class: "link", href: textFragment(s.url, claim.quote), target: "_blank", rel: "noopener noreferrer", title: s.title || s.url },
      pages.length > 1 ? `open at quote in [${s.n}] ↗` : "open at exact quote ↗")]));
}

const isID = (s) => /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(s);

// ---- Persistent Left Sidebar Hydration ----
let sidebarActiveLab = "";
let sidebarActiveHistory = "";

function renderSidebarLabs(list) {
  const ul = $("sidebarLabs");
  if (!ul) return;
  if (!list || !list.length) {
    ul.replaceChildren(el("li", { class: "sidebar-empty" }, "No labs yet."));
    return;
  }
  ul.replaceChildren(...list.map((l) => el("li", {},
    el("a", {
      class: "sidebar-lab-link",
      href: "/labs/" + l.id,
      "aria-current": sidebarActiveLab && l.id.toLowerCase() === sidebarActiveLab.toLowerCase() ? "page" : null,
      title: l.topic || l.name,
    },
      el("span", { class: "sidebar-lab-name" }, l.name),
      el("span", { class: "sidebar-lab-count" }, String(l.pages || 0))))));
}

function renderSidebarHistory(list) {
  const ul = $("sidebarRecent");
  if (!ul) return;
  if (!list || !list.length) {
    ul.replaceChildren(el("li", { class: "sidebar-empty" }, "No history yet."));
    return;
  }
  ul.replaceChildren(...list.map((item) => el("li", {},
    el("a", {
      class: "sidebar-recent-link",
      href: "/?history=" + item.id,
      "data-history-id": item.id,
      "aria-current": sidebarActiveHistory && item.id.toLowerCase() === sidebarActiveHistory.toLowerCase() ? "page" : null,
      title: item.query,
    },
      el("span", { class: "sidebar-recent-ico", "aria-hidden": "true" }, historyKindGlyph[item.kind] || "·"),
      el("span", { class: "sidebar-recent-query" }, item.query),
      el("span", { class: "sidebar-recent-time" }, agoShort(item.created_at))))));
}

function setSidebarActiveHistory(id) {
  sidebarActiveHistory = id || "";
  document.querySelectorAll(".sidebar-recent-link[data-history-id]").forEach((a) => {
    if (sidebarActiveHistory && a.dataset.historyId.toLowerCase() === sidebarActiveHistory.toLowerCase()) {
      a.setAttribute("aria-current", "page");
    } else {
      a.removeAttribute("aria-current");
    }
  });
}

async function refreshSidebarHistory() {
  if (!$("sidebarRecent")) return;
  try {
    const body = await api("/api/history?limit=6");
    renderSidebarHistory(body.entries || []);
  } catch (_) {}
}

window.refreshSidebarHistory = refreshSidebarHistory;

function initSidebar(opts = {}) {
  sidebarActiveLab = opts.labID || "";
  sidebarActiveHistory = opts.historyID || "";
  const closeNav = () => document.body.classList.remove("nav-open");
  if ($("menuBtn")) $("menuBtn").addEventListener("click", () => document.body.classList.toggle("nav-open"));
  if ($("sidebarClose")) $("sidebarClose").addEventListener("click", closeNav);
  if ($("sidebarBackdrop")) $("sidebarBackdrop").addEventListener("click", closeNav);

  api("/api/me").then((me) => {
    if ($("who")) $("who").textContent = me.username;
  }).catch(() => {});

  if ($("logout")) {
    $("logout").addEventListener("click", async () => {
      try { await fetch("/api/logout", { method: "POST" }); } finally { location.assign("/login"); }
    });
  }

  if (!opts.skipLabsFetch && $("sidebarLabs")) {
    api("/api/labs").then((body) => renderSidebarLabs(body.labs || [])).catch(() => {});
  }

  if (!opts.skipHistoryFetch && $("sidebarRecent")) {
    refreshSidebarHistory();
  }
}

// ---- Slide-over Split-Pane Evidence Inspector ----
const inspector = (() => {
  let root, backdrop, titleEl, bodyEl, footEl;

  function ensure() {
    if (root) return;
    backdrop = el("div", { class: "inspector-backdrop", onclick: close });
    titleEl = el("span", { class: "inspector-title" }, "Evidence");
    bodyEl = el("div", { class: "inspector-body" });
    footEl = el("div", { class: "inspector-foot", hidden: true });
    root = el("aside", { class: "inspector", role: "dialog", "aria-label": "Evidence inspector" },
      el("div", { class: "inspector-head" },
        titleEl,
        el("button", { type: "button", class: "inspector-close", onclick: close, "aria-label": "Close inspector" }, "Esc ✕")),
      bodyEl,
      footEl);
    document.body.append(backdrop, root);
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && root.classList.contains("open")) close();
    });
  }

  function show() {
    ensure();
    backdrop.classList.add("open");
    root.classList.add("open");
  }

  function close() {
    if (!root) return;
    backdrop.classList.remove("open");
    root.classList.remove("open");
    document.querySelectorAll(".mark.current").forEach((m) => m.classList.remove("current"));
  }

  function openClaim(claim, sources, opts = {}) {
    ensure();
    const sList = sources || [];
    titleEl.textContent = opts.total ? `Claim ${opts.index + 1} of ${opts.total}` : "Claim evidence";

    if (!claim || !claim.verdict) {
      bodyEl.replaceChildren(...[
        el("div", { class: "inspector-verdict unchecked" }, "? Verifying against cited sources…"),
        claim && claim.text ? el("div", { class: "inspector-block" },
          el("span", { class: "inspector-label" }, "Claim"),
          el("p", { class: "inspector-claim" }, claim.text)) : null,
      ].filter(Boolean));
      footEl.hidden = true;
      show();
      return;
    }

    const citedSources = [...new Set(claim.cites || [])].map((n) => sList.find((s) => s.n === n)).filter(Boolean);
    const drift = opts.drift;
    const driftBanner = drift ? el("div", { class: "drift-note" },
      el("p", {}, drift.gone
        ? "This cited source is no longer in the lab, so these words can no longer be verified."
        : `The cited source changed${drift.changed_at ? " " + ago(drift.changed_at) : ""} and no longer contains these words.`)) : null;

    const nodes = [
      el("div", { class: "buttons" },
        el("span", { class: "inspector-verdict " + claim.verdict },
          `${verdictMarks[claim.verdict] || "?"} ${verdictNames[claim.verdict] || claim.verdict}`),
        claim.agree > 1 ? el("span", { class: "inspector-agree" }, `✓ ${claim.agree} independent texts agree`) : null),
      driftBanner,
      el("div", { class: "inspector-block" },
        el("span", { class: "inspector-label" }, "Claim"),
        el("p", { class: "inspector-claim" }, claim.text)),
      claim.quote ? el("div", { class: "inspector-block" },
        el("span", { class: "inspector-label" }, "Verbatim source evidence"),
        el("blockquote", { class: "inspector-quote" }, `“${claim.quote}”`),
        quoteLinks(claim, sList)) : null,
      claim.note ? el("div", { class: "inspector-block" },
        el("span", { class: "inspector-label" }, "Verifier note"),
        el("p", { class: "note" }, claim.note)) : null,
      citedSources.length ? el("div", { class: "inspector-block" },
        el("span", { class: "inspector-label" }, citedSources.length === 1 ? "Cited source" : "Cited sources"),
        el("ul", { class: "inspector-sources" }, citedSources.map((s) => el("li", {},
          el("a", { href: pageHref(s.url), target: "_blank", rel: "noopener noreferrer" },
            `[${s.n}] ${s.title || (isUpload(s.url) ? "Uploaded file" : s.url)}`),
          el("span", { class: "meta" },
            [isUpload(s.url) ? "uploaded file" : (s.host || hostOf(s.url)), s.published ? s.published.slice(0, 10) : null].filter(Boolean).join(" · ")))))) : null,
      claim.text ? counterEvidenceBlock(claim.text, citedSources[0] ? citedSources[0].url : "", opts.labID || "") : null,
    ].filter(Boolean);

    bodyEl.replaceChildren(...nodes);

    if (opts.onPrev || opts.onNext) {
      footEl.hidden = false;
      footEl.replaceChildren(
        el("button", { type: "button", class: "action small", disabled: !opts.onPrev, onclick: opts.onPrev }, "‹ Prev claim"),
        el("button", { type: "button", class: "action small", disabled: !opts.onNext, onclick: opts.onNext }, "Next claim ›"));
    } else {
      footEl.hidden = true;
    }
    show();
  }

  function openSource(source, opts = {}) {
    ensure();
    titleEl.textContent = `Source [${source.n}]`;
    const related = (opts.claims || []).filter((c) => (c.cites || []).includes(source.n));
    const nodes = [
      el("div", { class: "inspector-block" },
        el("span", { class: "inspector-label" }, isUpload(source.url) ? "Uploaded document" : (source.host || hostOf(source.url))),
        el("p", { class: "inspector-claim" }, source.title || source.url),
        source.published ? el("span", { class: "note" }, "Published: " + source.published.slice(0, 10)) : null,
        el("div", { class: "buttons" },
          el("a", { class: "action small primary", href: pageHref(source.url), target: "_blank", rel: "noopener noreferrer" }, "Open source ↗"))),
      related.length ? el("div", { class: "inspector-block" },
        el("span", { class: "inspector-label" }, `Claims citing [${source.n}] (${related.length})`),
        el("ul", { class: "inspector-sources" }, related.map((c) => el("li", {},
          el("span", { class: "meta" }, `${verdictMarks[c.verdict] || "?"} ${c.verdict || "checking"}` + (c.agree > 1 ? ` · ${c.agree} texts` : "")),
          el("span", {}, c.text),
          c.quote ? el("span", { class: "meta" }, `“${c.quote}”`) : null)))) : el("p", { class: "note" }, "No individual claims verified against this source yet."),
    ].filter(Boolean);
    bodyEl.replaceChildren(...nodes);
    footEl.hidden = true;
    show();
  }

  const stanceGlyphs = { challenges: "△", nuances: "◐", supports: "✓", unclear: "·" };

  function counterEvidenceBlock(claimText, excludeURL, labID) {
    const out = el("div", { class: "counter-results" });
    const btn = el("button", { type: "button", class: "action small" }, "◎ Find counter-evidence");
    btn.addEventListener("click", async () => {
      btn.disabled = true;
      btn.textContent = "Searching counter-evidence…";
      out.replaceChildren();
      try {
        const payload = { claim: claimText };
        if (excludeURL && !isUpload(excludeURL)) payload.exclude_url = excludeURL;
        if (labID) payload.lab_id = labID;
        const res = await send("POST", "/api/counter-evidence", payload);
        const findings = res.findings || [];
        const parts = [];
        if (res.queries && res.queries.length) {
          parts.push(el("p", { class: "meta counter-queries" }, "Queries: " + res.queries.join(" · ")));
        }
        if (!findings.length) {
          parts.push(el("p", { class: "note" }, "No external counter-evidence results found."));
        } else {
          parts.push(el("ul", { class: "counter-list" }, findings.slice(0, 6).map((f) => el("li", { class: "counter-item " + (f.stance || "unclear") },
            el("div", { class: "counter-item-head" },
              el("span", { class: "stance-pill " + (f.stance || "unclear") }, `${stanceGlyphs[f.stance] || "·"} ${f.stance || "unclear"}`),
              el("span", { class: "meta" }, hostOf(f.url) || f.engine || "")),
            el("a", { href: f.url, target: "_blank", rel: "noopener noreferrer", class: "counter-link" }, f.title || f.url),
            f.reason ? el("p", { class: "note counter-reason" }, f.reason) : null))));
        }
        out.replaceChildren(...parts.filter(Boolean));
        btn.textContent = "↻ Search again";
      } catch (err) {
        out.replaceChildren(el("p", { class: "error" }, err.message));
        btn.textContent = "◎ Find counter-evidence";
      } finally {
        btn.disabled = false;
      }
    });
    return el("div", { class: "inspector-block counter-box" },
      el("span", { class: "inspector-label" }, "Counter-evidence check"),
      el("div", { class: "buttons" }, btn),
      out);
  }

  return { openClaim, openSource, close };
})();

// ---- Reusable Streaming Answer View (used on Look up AND inline inside Labs) ----
const scopeNames = { labs: "from your labs", "labs+shared": "labs and the shared base", shared: "from the shared base" };
const endedWeb = (state) => ["known", "failed", "finished", "dropped", "stalled"].includes(state);
const readingNames = { known: ["✓", "finished", "in the index"], failed: ["✕", "dropped", "not started"] };

function readingStateBadge(r) {
  if (!r) return el("span", { class: "state queued" }, el("span", { class: "state-glyph", "aria-hidden": "true" }, "○"), "picked");
  if (!readingNames[r.state]) return stateOf(r.state);
  const [glyph, look, name] = readingNames[r.state];
  return el("span", { class: "state " + look }, el("span", { class: "state-glyph", "aria-hidden": "true" }, glyph), name);
}

function createAnswerView(hostEl, opts = {}) {
  let stream = null;
  let checked = [];
  let cited = [];
  let jumped = {};
  const measures = new Map();

  const savedBar = el("div", { class: "saved-bar", hidden: true });
  const stepsBox = el("div", { class: "steps-box", hidden: true });
  const stepsSummary = el("span", { class: "steps-summary" });
  const stepsToggle = el("button", { type: "button", class: "link", onclick: () => {
    const open = stepList.hidden;
    stepList.hidden = !open;
    stepsToggle.textContent = open ? "hide steps" : "show steps";
  } }, "hide steps");
  const stepList = el("ul", { class: "step-list" });
  stepsBox.append(el("div", { class: "steps-head" }, stepsSummary, stepsToggle), stepList);

  const coverageBox = el("div", { class: "coverage", "aria-live": "polite", hidden: true });
  const webBox = el("div", { class: "section-card", hidden: true });
  const webMeta = el("p", { class: "note", "aria-live": "polite" });
  const webFound = el("ol", { class: "web-found" });
  webBox.append(el("h2", {}, "From the web"), webMeta, webFound);

  const sourceStripWrap = el("div", { hidden: true });
  const sourceStripHead = el("div", { class: "source-strip-head" }, el("h2", {}, "Sources read"));
  const sourceStrip = el("ul", { class: "source-strip" });
  sourceStripWrap.append(sourceStripHead, sourceStrip);

  const answerCard = el("div", { class: "answer-card", hidden: true });
  const abstainBox = el("div", { class: "abstain-note", hidden: true });
  const answerText = el("div", { class: "answer md" });
  const conflictsBox = el("div", { class: "conflicts", hidden: true });
  const answerMeta = el("span", {});
  const verifyPills = el("div", { class: "verify-pills" });
  const verifyBar = el("div", { class: "verify-bar" }, verifyPills, answerMeta);

  const saveAnswer = el("div", { class: "save-answer", hidden: true });
  const webOffer = el("div", { class: "web-offer", hidden: true });
  const actionsRow = el("div", { class: "answer-actions", hidden: true }, saveAnswer, webOffer);

  const measureText = el("p", { class: "note" });
  const measureDetails = el("details", { class: "measure", hidden: true }, el("summary", {}, "timings & model details"), measureText);

  answerCard.append(sourceStripWrap, abstainBox, answerText, conflictsBox, verifyBar, actionsRow, measureDetails);

  const earlyWebOffer = el("div", { class: "web-offer", hidden: true });

  hostEl.replaceChildren(savedBar, stepsBox, coverageBox, earlyWebOffer, webBox, answerCard);

  const stepsState = [];
  function resetSteps() {
    stepsState.length = 0;
    stepList.hidden = false;
    stepsToggle.textContent = "hide steps";
    renderSteps("Starting…", "busy");
  }
  function setStep(key, text, state) {
    let row = stepsState.find((s) => s.key === key);
    if (!row) {
      row = { key, text, state };
      stepsState.push(row);
    } else {
      row.text = text;
      row.state = state;
    }
    renderSteps(null, null);
  }
  function renderSteps(summaryText, boxClass) {
    if (boxClass) stepsBox.className = "steps-box " + boxClass;
    if (summaryText != null) {
      stepsSummary.replaceChildren(el("span", { class: "step-dot", "aria-hidden": "true" }), summaryText);
    }
    const glyphFor = (st) => (st === "done" ? "✓" : st === "failed" ? "✕" : "●");
    stepList.replaceChildren(...stepsState.map((s) => el("li", { class: s.state },
      el("span", { class: "st-glyph", "aria-hidden": "true" }, glyphFor(s.state)),
      s.text)));
  }

  function setMeasure(key, text) {
    if (text == null) measures.delete(key);
    else measures.set(key, text);
    measureDetails.hidden = measures.size === 0;
    measureText.textContent = [...measures.values()].join(" · ");
  }

  function flashSource(n) {
    const card = sourceStrip.querySelector(`[data-src="${n}"]`);
    if (!card) return;
    card.scrollIntoView({ block: "nearest", behavior: "smooth" });
    card.classList.add("flash");
    setTimeout(() => card.classList.remove("flash"), 1100);
  }

  function openClaimAt(idx) {
    const c = checked[idx];
    if (!c) return;
    answerText.querySelectorAll(".mark.current").forEach((m) => m.classList.remove("current"));
    const mark = answerText.querySelector(`.mark[data-claim="0-${idx}"]`);
    if (mark) mark.classList.add("current");
    inspector.openClaim(c, cited, {
      index: idx,
      total: checked.length,
      onPrev: idx > 0 ? () => openClaimAt(idx - 1) : null,
      onNext: idx + 1 < checked.length ? () => openClaimAt(idx + 1) : null,
    });
  }

  function jumpVerdict(verdict) {
    const marks = [...answerText.querySelectorAll(`.mark.${verdict}`)];
    if (!marks.length) return;
    jumped[verdict] = ((jumped[verdict] ?? -1) + 1) % marks.length;
    const mark = marks[jumped[verdict]];
    mark.scrollIntoView({ block: "center", behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
    mark.focus({ preventScroll: true });
    openClaimAt(Number(mark.dataset.claim.split("-")[1]));
  }

  answerText.addEventListener("click", (e) => {
    const mark = e.target.closest(".mark");
    if (mark) {
      openClaimAt(Number(mark.dataset.claim.split("-")[1]));
      return;
    }
    const link = e.target.closest('a[href^="#src-"]');
    if (link) {
      e.preventDefault();
      const n = Number(link.getAttribute("href").slice(5));
      flashSource(n);
      const src = cited.find((s) => s.n === n);
      if (src) inspector.openSource(src, { claims: checked });
    }
  });

  function renderSources(sources, tagged, fromWeb) {
    sourceStripWrap.hidden = !sources.length;
    const whence = (s) => (fromWeb.has(s.url) ? "web" : s.in_lab ? "lab" : "shared");
    sourceStrip.replaceChildren(...sources.map((s) => {
      const w = whence(s);
      return el("li", {},
        el("div", {
          class: "source-card",
          "data-src": String(s.n),
          role: "button",
          tabindex: "0",
          onclick: () => inspector.openSource(s, { claims: checked }),
          onkeydown: (ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); inspector.openSource(s, { claims: checked }); } },
        },
          el("div", { class: "source-card-top" },
            el("span", { class: "source-num" }, `[${s.n}]`),
            tagged ? el("span", { class: "tag " + w }, w) : null),
          el("div", { class: "source-card-title" }, s.title || (isUpload(s.url) ? "Uploaded file" : s.url)),
          el("div", { class: "source-card-meta" },
            [isUpload(s.url) ? "your file" : (s.host || hostOf(s.url)), s.published ? s.published.slice(0, 10) : null].filter(Boolean).join(" · "))));
    }));
  }

  function renderCoverage(fits) {
    const lines = [];
    for (const f of fits) {
      if (!f.researched) {
        lines.push(el("li", { class: "note" }, `${f.lab_name}: not researched yet, so coverage is unknown.`));
        continue;
      }
      if (!f.subtopics.length) {
        lines.push(el("li", {}, el("b", {}, f.lab_name), ": no subtopic matches closely" +
          (f.share != null ? `; overall ${atMost(f)} found.` : ".")));
        continue;
      }
      for (const sub of f.subtopics) {
        const found = sub.share != null ? `at most about ${Math.round(sub.share * 100)}% found` : "too little found to estimate";
        const research = el("button", { type: "button", class: "action small", onclick: async (e) => {
          e.target.disabled = true;
          try {
            await send("POST", `/api/labs/${f.lab_id}/research`, { subtopic: sub.id });
            e.target.replaceWith(el("a", { href: `/labs/${f.lab_id}#research` }, "researching now →"));
          } catch (err) {
            e.target.replaceWith(el("span", { class: "error" }, err.message));
          }
        } }, "Research it");
        lines.push(el("li", { class: sub.thin ? "thin" : null },
          el("b", {}, `“${sub.name}”`), ` in ${f.lab_name}: ${found}, ${plural(sub.in, "doc")} read`,
          sub.thin ? [el("span", { class: "tag bad" }, "thin"), " ", research] : null));
      }
    }
    coverageBox.replaceChildren(el("span", { class: "control-label" }, "Lab coverage"), el("ul", {}, lines));
    coverageBox.hidden = lines.length === 0;
  }

  const abstainReasonText = {
    weak_retrieval: "weak retrieval match",
    low_term_coverage: "low question-term coverage",
    low_verification: "fewer than half of claims verified",
    no_citations: "no sources cited",
    unresolved_conflict: "unresolved source contradiction",
  };

  function renderAbstain(abstain) {
    if (!abstain || !abstain.recommend) {
      abstainBox.hidden = true;
      abstainBox.replaceChildren();
      return;
    }
    const reasons = (abstain.reasons || []).map((r) => abstainReasonText[r] || r.replaceAll("_", " "));
    const metrics = [];
    if (typeof abstain.verified_share === "number") metrics.push(`${Math.round(abstain.verified_share * 100)}% claims verified`);
    if (typeof abstain.term_coverage === "number") metrics.push(`${Math.round(abstain.term_coverage * 100)}% query terms covered`);
    abstainBox.replaceChildren(...[
      el("div", { class: "abstain-head" },
        el("span", { class: "abstain-badge" }, "▲ Low evidence confidence"),
        metrics.length ? el("span", { class: "abstain-metrics" }, metrics.join(" · ")) : null),
      reasons.length ? el("p", { class: "abstain-reasons" }, "Signals: " + reasons.join(" · ") + ".") : null,
    ].filter(Boolean));
    abstainBox.hidden = false;
  }

  function renderConflicts(list) {
    conflictsBox.hidden = !list.length;
    const srcTitle = (n) => {
      const s = cited.find((x) => x.n === n);
      return s ? (s.title || s.host || hostOf(s.url)) : `Source ${n}`;
    };
    const sideCard = (n, quote) => el("div", { class: "conflict-side" },
      el("div", { class: "conflict-side-head" },
        el("a", { class: "cite", href: "#src-" + n, onclick: (ev) => {
          ev.preventDefault();
          flashSource(n);
          const s = cited.find((x) => x.n === n);
          if (s) inspector.openSource(s, { claims: checked });
        } }, `[${n}]`),
        el("span", { class: "clamp-1" }, srcTitle(n))),
      el("q", {}, quote));

    conflictsBox.replaceChildren(...list.map((c) => el("div", { class: "conflict-card" },
      el("div", { class: "conflict-head" },
        el("span", { class: "conflict-badge" }, "▲ Contradiction detected"),
        el("span", { class: "conflict-about" }, c.about)),
      el("div", { class: "conflict-grid" },
        sideCard(c.a, c.quote_a),
        sideCard(c.b, c.quote_b)))));
  }

  function renderVerifySummary() {
    if (!checked.length) {
      verifyPills.replaceChildren(el("span", { class: "note" }, "no claims to verify"));
      return;
    }
    const counts = {};
    for (const c of checked) counts[c.verdict || "unchecked"] = (counts[c.verdict || "unchecked"] || 0) + 1;
    const parts = [["supported", "supported"], ["partly", "partly"], ["unsupported", "not supported"], ["unchecked", "unchecked"]]
      .filter(([v]) => counts[v])
      .map(([v, name]) => el("button", {
        type: "button",
        class: "jump " + v,
        title: `Inspect ${name} claims`,
        onclick: () => jumpVerdict(v),
      }, `${verdictMarks[v]} ${counts[v]} ${name}`));
    verifyPills.replaceChildren(...parts);
  }

  function offerActions(answerID, question, weak, web) {
    const labsList = opts.getLabs ? opts.getLabs() : [];
    const fixedLab = opts.fixedLabID || "";
    const canWeb = opts.canWebLookup ? opts.canWebLookup() : false;

    if (answerID) {
      saveAnswer.hidden = false;
      const note = el("span", { class: "note", "aria-live": "polite" });
      if (fixedLab) {
        const saveBtn = el("button", { type: "button", class: "action small" }, "Save to Reports");
        saveBtn.addEventListener("click", async () => {
          saveBtn.disabled = true;
          try {
            const a = await send("POST", `/api/labs/${fixedLab}/artifacts/answers`, { answer: answerID });
            note.replaceChildren("Saved: ", el("a", { href: `/labs/${fixedLab}/artifacts/${a.id}` }, a.title));
          } catch (err) {
            note.replaceChildren(el("span", { class: "error" }, err.message));
            saveBtn.disabled = false;
          }
        });
        const repBtn = el("button", { type: "button", class: "action small" }, "Turn into full report");
        repBtn.addEventListener("click", () => {
          if (opts.onMakeReport) opts.onMakeReport(question);
        });
        saveAnswer.replaceChildren(saveBtn, repBtn, note);
      } else if (labsList.length) {
        const tickedSet = opts.getTicked ? opts.getTicked() : new Set();
        const pick = el("select", { "aria-label": "Lab" },
          [...labsList].sort((a, b) => tickedSet.has(b.id) - tickedSet.has(a.id)).map((l) => el("option", { value: String(l.id) }, l.name)));
        const saveBtn = el("button", { type: "button", class: "action small" }, "Save to lab");
        saveBtn.addEventListener("click", async () => {
          saveBtn.disabled = true;
          try {
            const a = await send("POST", `/api/labs/${pick.value}/artifacts/answers`, { answer: answerID });
            note.replaceChildren("Saved: ", el("a", { href: `/labs/${pick.value}/artifacts/${a.id}` }, a.title));
          } catch (err) {
            note.replaceChildren(el("span", { class: "error" }, err.message));
            saveBtn.disabled = false;
          }
        });
        const repLink = el("a", { class: "action small", href: "#" }, "Make a report");
        repLink.addEventListener("click", (e) => {
          e.preventDefault();
          location.assign(`/labs/${pick.value}?report=${encodeURIComponent(question)}#artifacts`);
        });
        saveAnswer.replaceChildren(pick, saveBtn, repLink, note);
      } else {
        saveAnswer.replaceChildren(el("span", { class: "note" }, "Create a lab to save answers."));
      }
    } else {
      saveAnswer.hidden = true;
    }

    if (!web && canWeb) {
      const btn = el("button", { type: "button", class: "action small" + (weak ? " primary" : "") },
        weak ? "Search the web instead" : "Also search the web");
      btn.addEventListener("click", () => ask(question, { web: true }));
      if (weak && !answerID) {
        earlyWebOffer.hidden = false;
        earlyWebOffer.replaceChildren(el("span", { class: "note" }, "Nothing clearly relevant in the index."), btn);
        webOffer.hidden = true;
      } else {
        earlyWebOffer.hidden = true;
        webOffer.hidden = false;
        webOffer.replaceChildren(btn);
      }
    } else {
      earlyWebOffer.hidden = true;
      webOffer.hidden = true;
    }

    actionsRow.hidden = saveAnswer.hidden && webOffer.hidden;
  }

  function renderWebFound(found, reading) {
    const by = new Map(reading.map((r) => [r.url, r]));
    webFound.replaceChildren(...found.map((f, i) => {
      const r = by.get(f.url);
      return el("li", { class: f.read ? "picked" : "skipped" },
        el("span", { class: "n" }, String(i + 1).padStart(2, "0")),
        el("span", {},
          el("a", { href: f.url, target: "_blank", rel: "noopener noreferrer" }, f.title || f.url),
          el("span", { class: "host" }, hostOf(f.url)),
          f.read ? el("span", { class: "reading" }, readingStateBadge(r),
            r && r.indexed ? ` · ${r.indexed} indexed` : null,
            r && r.rejected ? " · set aside on review" : null,
            r && r.note ? el("span", { class: "note" }, r.note) : null) : null));
    }));
  }

  function ask(q, runOpts = {}) {
    if (stream) stream.close();
    inspector.close();
    const web = Boolean(runOpts.web);
    const params = runOpts.params ? new URLSearchParams(runOpts.params) : new URLSearchParams({ q });
    if (!params.has("q")) params.set("q", q);
    if (opts.fixedLabID) params.set("labs", opts.fixedLabID);
    const withLabs = params.has("labs") && params.get("labs").length > 0;

    const started = performance.now();
    let text = "", count = 0, first = null, checking = false, answerID = null, rendered = false, weak = false;
    let sources = [], fromWeb = new Set(), found = [], searched = "";

    checked = [];
    cited = [];
    jumped = {};
    measures.clear();
    setMeasure("reset", null);

    savedBar.hidden = true;
    savedBar.replaceChildren();
    stepsBox.hidden = false;
    resetSteps();
    coverageBox.hidden = true;
    earlyWebOffer.hidden = true;
    webBox.hidden = true;
    webFound.replaceChildren();
    webMeta.textContent = "";
    answerCard.hidden = true;
    abstainBox.hidden = true;
    abstainBox.replaceChildren();
    sourceStripWrap.hidden = true;
    sourceStrip.replaceChildren();
    answerText.replaceChildren();
    conflictsBox.hidden = true;
    answerMeta.textContent = "";
    verifyPills.replaceChildren();
    actionsRow.hidden = true;

    setStep("retrieve", web ? "Searching external web engines…" : "Searching indexed sources and facts…", "active");
    renderSteps(web ? "Searching the web…" : "Searching knowledge base…", "busy");

    if (opts.onStart) opts.onStart();

    stream = new EventSource((web ? "/answer/web/stream?" : "/answer/stream?") + params);

    stream.addEventListener("searched", (e) => {
      const s = JSON.parse(e.data);
      found = s.results || [];
      const picked = found.filter((f) => f.read).length;
      const failed = Object.keys(s.failed || {});
      searched = `searched “${s.query}” · ${found.length} results · ${picked} picked` + (failed.length ? ` · ${failed.join(", ")} failed` : "");
      webMeta.textContent = searched;
      webBox.hidden = false;
      renderWebFound(found, []);
      setStep("retrieve", `Found ${found.length} web results, reading ${picked} pages…`, "active");
      renderSteps(`Reading ${picked} web pages…`, "busy");
    });

    stream.addEventListener("reading", (e) => {
      const reading = JSON.parse(e.data) || [];
      renderWebFound(found, reading);
      const doneN = reading.filter((r) => endedWeb(r.state)).length;
      setStep("retrieve", `Crawling & reviewing web pages (${doneN}/${reading.length})…`, "active");
      renderSteps(`Reading web pages (${doneN}/${reading.length})…`, "busy");
    });

    stream.addEventListener("looked", (e) => {
      const { pages, error } = JSON.parse(e.data);
      fromWeb = new Set(pages || []);
      webBox.hidden = false;
      webMeta.textContent = [searched, error || (fromWeb.size ? `${fromWeb.size} pages read` : "nothing could be read"),
        fromWeb.size ? "" : "answering from the index"].filter(Boolean).join(" · ");
      setStep("retrieve", fromWeb.size ? `Read ${fromWeb.size} pages from the web` : "Falling back to indexed pages", "done");
      setStep("rank", "Retrieving & reranking relevant evidence…", "active");
      renderSteps("Retrieving evidence…", "busy");
    });

    stream.addEventListener("results", (e) => {
      if (opts.onResults) opts.onResults(JSON.parse(e.data) || []);
    });

    stream.addEventListener("coverage", (e) => {
      const fits = JSON.parse(e.data);
      renderCoverage(fits);
      setStep("coverage", "Checked lab topic coverage", "done");
    });

    stream.addEventListener("sources", (e) => {
      const list = JSON.parse(e.data) || [];
      sources = cited = list;
      count = list.length;
      if (!count) return;
      answerCard.hidden = false;
      renderSources(list, withLabs || fromWeb.size > 0, fromWeb);
      setStep("retrieve", `Selected ${plural(count, "source")}`, "done");
      setStep("write", "Synthesizing cited answer…", "active");
      renderSteps(`Reading ${plural(count, "source")}…`, "busy");
    });

    stream.addEventListener("delta", (e) => {
      if (first === null) {
        first = performance.now();
        renderSteps("Writing cited answer…", "busy");
      }
      text += JSON.parse(e.data).text;
      if (!rendered) answerText.textContent = text;
    });

    stream.addEventListener("html", (e) => {
      rendered = true;
      answerText.innerHTML = JSON.parse(e.data).html;
    });

    stream.addEventListener("done", (e) => {
      const done = JSON.parse(e.data);
      const total = ((performance.now() - started) / 1000).toFixed(1);
      const wait = first ? ((first - started) / 1000).toFixed(1) : "–";
      answerMeta.textContent = (done.weak ? "weak context · " : "") +
        `${scopeNames[done.scope] || ""} · ${done.cited.length}/${count} cited`;
      setMeasure("answer", `${done.model} · ${done.usage.output_tokens} tok · first token ${wait}s · ${total}s`);
      if (done.read) {
        const readDesc = `read ${plural(done.read.facts, "fact")}` +
          (done.read.selected ? `, ${plural(done.read.selected, "sentence")}` : "") +
          (done.read.excerpts ? ` & ${plural(done.read.excerpts, "excerpt")}` : "");
        setMeasure("read", readDesc);
        setStep("write", `Answered (${readDesc})`, "done");
      } else {
        setStep("write", `Answered in ${total}s`, "done");
      }
      checking = done.verifying;
      answerID = done.id;
      weak = done.weak;
      if (done.history_id) setSidebarActiveHistory(done.history_id);
      if (window.refreshSidebarHistory) window.refreshSidebarHistory();
      if (!checking) {
        stream.close();
        stepList.hidden = true;
        stepsToggle.textContent = "show steps";
        renderSteps(`Answered · ${plural(count, "source")} · ${total}s`, "done");
        offerActions(answerID, q, weak, web);
        if (opts.onDone) opts.onDone(done);
        return;
      }
      setStep("verify", "Verifying claims against source quotes…", "active");
      renderSteps("Verifying claims…", "busy");
    });

    stream.addEventListener("claims", (e) => {
      const { claims, html } = JSON.parse(e.data);
      checked = claims;
      answerText.innerHTML = html;
      verifyPills.replaceChildren(el("span", { class: "note" }, claims.length ? `verifying ${claims.length} claims…` : ""));
    });

    stream.addEventListener("claim", (e) => {
      const { i, claim } = JSON.parse(e.data);
      checked[i] = claim;
      const mark = answerText.querySelector(`.mark[data-claim="0-${i}"]`);
      if (mark) {
        mark.className = "mark " + claim.verdict;
        mark.textContent = verdictMarks[claim.verdict] || "?";
        mark.setAttribute("aria-label", verdictNames[claim.verdict] || claim.verdict);
        mark.title = verdictNames[claim.verdict] || claim.verdict;
        agreeMark(mark, claim);
      }
      const left = checked.filter((c) => !c.verdict).length;
      verifyPills.replaceChildren(el("span", { class: "note" }, left ? `verifying ${checked.length - left}/${checked.length} claims…` : ""));
      setStep("verify", `Verifying claims (${checked.length - left}/${checked.length})…`, "active");
    });

    stream.addEventListener("conflicts", (e) => {
      const list = JSON.parse(e.data) || [];
      renderConflicts(list);
      if (list.length) setStep("conflicts", `Flagged ${plural(list.length, "source contradiction")}`, "done");
    });

    stream.addEventListener("verified", (e) => {
      const v = JSON.parse(e.data);
      stream.close();
      checking = false;
      renderAbstain(v.abstain);
      renderVerifySummary();
      const total = ((performance.now() - started) / 1000).toFixed(1);
      setMeasure("check", `verified by ${v.model} in ${v.seconds.toFixed(1)}s`);
      setMeasure("total", `${total}s total`);
      setStep("verify", `Verified ${plural(checked.length, "claim")} in ${v.seconds.toFixed(1)}s`, "done");
      stepList.hidden = true;
      stepsToggle.textContent = "show steps";
      renderSteps(`Answered & verified · ${plural(count, "source")} · ${total}s`, "done");
      offerActions(answerID, q, weak, web);
      if (window.refreshSidebarHistory) window.refreshSidebarHistory();
      if (opts.onDone) opts.onDone();
    });

    stream.addEventListener("error", (e) => {
      stream.close();
      let message = "the connection was lost";
      try { message = JSON.parse(e.data).error; } catch (_) {}
      if (!e.data) call("/api/me").catch(() => {});
      if (!text) answerCard.hidden = true;
      if (checking) {
        checking = false;
        setStep("verify", "Verification interrupted: " + message, "failed");
        renderSteps("Verification interrupted: " + message, "failed");
      } else {
        setStep("retrieve", message, "failed");
        renderSteps(text ? "Answer interrupted: " + message : "No answer: " + message, "failed");
        if (!text && !web && e.data) offerActions(null, q, true, false);
      }
      if (opts.onDone) opts.onDone();
    });
  }

  function renderSnapshot(detail, snapOpts = {}) {
    if (stream) stream.close();
    inspector.close();

    checked = [];
    cited = [];
    jumped = {};
    measures.clear();
    setMeasure("reset", null);

    stepsBox.hidden = true;
    coverageBox.hidden = true;
    earlyWebOffer.hidden = true;
    webBox.hidden = true;
    saveAnswer.hidden = true;
    webOffer.hidden = true;
    actionsRow.hidden = true;
    conflictsBox.hidden = true;
    abstainBox.hidden = true;
    abstainBox.replaceChildren();

    const kindTitle = detail.kind === "web" ? "Saved web answer" : "Saved answer";
    const delBtn = el("button", { type: "button", class: "action small danger" }, "Delete");
    delBtn.addEventListener("click", async () => {
      if (!(await confirmInline(delBtn, "Delete this saved entry?", "delete"))) return;
      delBtn.disabled = true;
      try {
        await send("DELETE", "/api/history/" + detail.id);
        if (window.refreshSidebarHistory) window.refreshSidebarHistory();
        if (snapOpts.onDeleted) snapOpts.onDeleted(detail);
      } catch (err) {
        delBtn.disabled = false;
        showError(delBtn, err.message);
      }
    });

    const rerunBtn = el("button", { type: "button", class: "action small primary", onclick: () => {
      if (snapOpts.onRerun) snapOpts.onRerun(detail);
    } }, "Re-run fresh");

    savedBar.replaceChildren(
      el("div", { class: "saved-bar-meta" },
        el("span", { class: "saved-bar-kind" },
          el("span", { class: "sb-ico", "aria-hidden": "true" }, historyKindGlyph[detail.kind] || "✦"),
          kindTitle),
        el("span", { class: "note", title: new Date(detail.created_at).toLocaleString() }, "· " + ago(detail.created_at))),
      el("div", { class: "buttons" }, rerunBtn, delBtn));
    savedBar.hidden = false;

    const res = detail.result || {};
    cited = res.sources || [];
    checked = (res.verification && res.verification.claims) ? res.verification.claims : [];
    const fromWeb = new Set(res.web_pages || []);
    const tagged = (detail.lab_ids && detail.lab_ids.length > 0) || fromWeb.size > 0 || Boolean(res.web);

    if (res.coverage && res.coverage.length) renderCoverage(res.coverage);
    renderSources(cited, tagged, fromWeb);

    if (res.html) {
      answerText.innerHTML = res.html;
    } else if (res.answer) {
      answerText.textContent = res.answer;
    } else {
      answerText.replaceChildren(el("p", { class: "note" }, "No saved answer content."));
    }

    checked.forEach((c, i) => {
      const mark = answerText.querySelector(`.mark[data-claim="0-${i}"]`);
      if (!mark || !c.verdict) return;
      mark.className = "mark " + c.verdict;
      mark.textContent = verdictMarks[c.verdict] || "?";
      mark.setAttribute("aria-label", verdictNames[c.verdict] || c.verdict);
      mark.title = verdictNames[c.verdict] || c.verdict;
      agreeMark(mark, c);
    });

    if (res.verification && res.verification.abstain) {
      renderAbstain(res.verification.abstain);
    } else if (detail.abstain) {
      renderAbstain({ recommend: true, reasons: [] });
    } else {
      renderAbstain(null);
    }

    renderConflicts((res.verification && res.verification.conflicts) || []);

    if (res.verification) {
      renderVerifySummary();
    } else {
      verifyPills.replaceChildren(el("span", { class: "note" }, "not verified"));
    }

    const citedLen = Array.isArray(res.cited) ? res.cited.length : (detail.cited_count || 0);
    const scopeText = scopeNames[res.scope || detail.scope] || "";
    answerMeta.textContent = [
      (res.weak || detail.weak) ? "weak context" : null,
      scopeText || null,
      `${citedLen}/${cited.length} cited`,
    ].filter(Boolean).join(" · ");

    if (res.model) {
      const tok = res.usage && res.usage.output_tokens ? ` · ${res.usage.output_tokens} tok` : "";
      setMeasure("answer", res.model + tok);
    }
    if (res.read) {
      const readDesc = `read ${plural(res.read.facts, "fact")}` +
        (res.read.selected ? `, ${plural(res.read.selected, "sentence")}` : "") +
        (res.read.excerpts ? ` & ${plural(res.read.excerpts, "excerpt")}` : "");
      setMeasure("read", readDesc);
    }
    if (res.verification && res.verification.model) {
      const sec = typeof res.verification.seconds === "number" ? ` in ${res.verification.seconds.toFixed(1)}s` : "";
      setMeasure("check", `verified by ${res.verification.model}${sec}`);
    }

    answerCard.hidden = false;
    if (res.results && res.results.length && opts.onResults) opts.onResults(res.results);
  }

  function clear() {
    if (stream) stream.close();
    savedBar.hidden = true;
    savedBar.replaceChildren();
    stepsBox.hidden = true;
    coverageBox.hidden = true;
    earlyWebOffer.hidden = true;
    webBox.hidden = true;
    abstainBox.hidden = true;
    abstainBox.replaceChildren();
    answerCard.hidden = true;
  }

  return { ask, clear, renderSnapshot };
}

// ---- Pagination + Filter ListView ----
const ui = { listSize: 15 };
const listsDrawn = new Set();
fetch("/api/ui").then((res) => (res.ok ? res.json() : {})).then((settings) => {
  if (settings.list_size > 0) ui.listSize = settings.list_size;
  listsDrawn.forEach((draw) => draw());
}).catch(() => {});

function listView({ filters, text, row, empty = "None yet.", wrap = (rows) => el("ol", { class: "rows" }, rows) }) {
  const state = { page: 0, filter: filters ? filters[0][0] : "", query: "", items: [] };
  const counts = new Map();

  const search = el("input", { type: "search", class: "list-search", placeholder: "filter…", "aria-label": "Search the list" });
  search.addEventListener("input", () => { state.query = search.value.trim().toLowerCase(); state.page = 0; draw(); });

  const pick = (value) => {
    state.filter = value;
    state.page = 0;
    buttons.forEach((x, i) => x.setAttribute("aria-pressed", String(filters[i][0] === value)));
    draw();
  };

  const buttons = (filters || []).map(([value, label]) => {
    const b = el("button", { type: "button", class: "seg", "aria-pressed": String(value === state.filter) }, label);
    b.addEventListener("click", () => pick(value));
    counts.set(value, b);
    return b;
  });

  const body = el("div", { class: "list-body" });
  const box = el("div", { class: "listview" },
    el("div", { class: "list-tools" }, filters ? el("div", { class: "segmented", role: "group", "aria-label": "Show" }, buttons) : null, search),
    body);

  function draw() {
    const keep = (filters || []).find(([value]) => value === state.filter);
    for (const [value, label, pred] of filters || []) {
      counts.get(value).textContent = `${label} ${state.items.filter(pred).length}`;
    }
    const shown = state.items.filter((it) => (!keep || keep[2](it)) && (!state.query || text(it).toLowerCase().includes(state.query)));
    const size = ui.listSize;
    const pages = Math.max(1, Math.ceil(shown.length / size));
    state.page = Math.min(state.page, pages - 1);
    const slice = shown.slice(state.page * size, (state.page + 1) * size);

    const go = (to) => { state.page = to; draw(); box.scrollIntoView({ block: "nearest" }); };
    const pager = pages > 1 ? el("div", { class: "pager" },
      el("button", { type: "button", class: "action small", disabled: state.page === 0, onclick: () => go(state.page - 1) }, "‹ prev"),
      el("span", { class: "note" }, `${state.page * size + 1}–${state.page * size + slice.length} of ${shown.length}`),
      el("button", { type: "button", class: "action small", disabled: state.page === pages - 1, onclick: () => go(state.page + 1) }, "next ›")) : null;

    body.replaceChildren(...[slice.length ? wrap(slice.map(row)) : el("p", { class: "note empty" }, state.items.length ? "Nothing matches." : empty), pager]
      .filter(Boolean));
  }

  listsDrawn.add(draw);

  return {
    el: box,
    set(items) { state.items = items; draw(); },
    redraw: draw,
    show(value) {
      search.value = "";
      state.query = "";
      pick(value);
    },
  };
}
