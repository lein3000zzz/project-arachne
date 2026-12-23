// Helpers and the Evidence Inspector shared across signed-in pages.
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

function hostOf(url) {
  try { return new URL(url).hostname.replace(/^www\./, ""); } catch (_) { return ""; }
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

  return { openClaim };
})();
