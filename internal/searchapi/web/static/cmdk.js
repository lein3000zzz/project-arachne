// Shared global Command Palette (⌘K / Ctrl+K) and Personal Bookmarks (★ Saved) drawer.
// Uses helpers from /static/common.js ($, el, api, send, call, agoShort, hostOf, pageHref).
// Zero inline styles (strict CSP style-src 'self').
(function () {
  if (window.__arachneCmdkLoaded) return;
  window.__arachneCmdkLoaded = true;

  // ---- Bookmarks State & Cache ----
  let bookmarks = [];
  let collections = [];
  let bmLoaded = false;
  let bmLoadingPromise = null;
  let bmKindFilter = ""; // "" | "topic" | "source" | "claim" | "thread"
  let bmCollectionFilter = "";
  let bmSearchQuery = "";
  let bmEditingId = "";

  function bmKey(kind, targetId) {
    return String(kind || "").trim().toLowerCase() + "\0" + String(targetId || "").trim();
  }

  function findBookmark(kind, targetId) {
    const k = bmKey(kind, targetId);
    for (let i = 0; i < bookmarks.length; i++) {
      if (bmKey(bookmarks[i].kind, bookmarks[i].target_id) === k) return bookmarks[i];
    }
    return null;
  }

  function notifyBookmarksChanged() {
    syncAllBookmarkButtons();
    if (!$("arachneBmDrawer").hidden) renderBookmarksDrawer();
    window.dispatchEvent(new CustomEvent("arachne:bookmarks-changed", { detail: { bookmarks } }));
  }

  function syncBookmarkButton(btn) {
    if (!btn) return;
    const kind = btn.dataset.bmKind || "";
    const targetId = btn.dataset.bmTarget || "";
    const saved = Boolean(findBookmark(kind, targetId));
    btn.classList.toggle("is-saved", saved);
    btn.setAttribute("aria-pressed", String(saved));
    btn.textContent = saved ? "★" : "☆";
    btn.title = saved ? "Remove from Saved bookmarks" : "Save to personal bookmarks";
  }

  function syncAllBookmarkButtons() {
    const btns = document.querySelectorAll("button.v2-bm-btn[data-bm-kind][data-bm-target]");
    btns.forEach(syncBookmarkButton);
    const topBtn = $("topSavedBtn");
    if (topBtn) {
      topBtn.classList.toggle("has-saved", bookmarks.length > 0);
      topBtn.title = bookmarks.length > 0 ? `Saved bookmarks (${bookmarks.length})` : "Saved bookmarks";
    }
  }

  async function refreshBookmarks() {
    if (bmLoadingPromise) return bmLoadingPromise;
    bmLoadingPromise = (async () => {
      try {
        const res = await call("/api/bookmarks");
        if (!res.ok) {
          if (res.status === 404 || res.status === 503) {
            bookmarks = [];
            collections = [];
            bmLoaded = true;
            syncAllBookmarkButtons();
            return bookmarks;
          }
          throw new Error(res.statusText);
        }
        const data = await res.json().catch(() => ({}));
        bookmarks = Array.isArray(data.bookmarks) ? data.bookmarks : [];
        collections = Array.isArray(data.collections) ? data.collections : [];
        bmLoaded = true;
        syncAllBookmarkButtons();
        if (!$("arachneBmDrawer").hidden) renderBookmarksDrawer();
        return bookmarks;
      } catch (_) {
        return bookmarks;
      } finally {
        bmLoadingPromise = null;
      }
    })();
    return bmLoadingPromise;
  }

  async function toggleBookmark(item, triggerBtn) {
    if (!item || !item.kind || !item.target_id) return null;
    if (!bmLoaded) await refreshBookmarks();
    const existing = findBookmark(item.kind, item.target_id);
    if (triggerBtn) triggerBtn.disabled = true;
    try {
      if (existing) {
        await send("DELETE", "/api/bookmarks/" + encodeURIComponent(existing.id));
        bookmarks = bookmarks.filter((b) => b.id !== existing.id);
        notifyBookmarksChanged();
        return null;
      }
      const saved = await send("POST", "/api/bookmarks", {
        kind: item.kind,
        target_id: String(item.target_id),
        title: String(item.title || "").trim() || String(item.target_id),
        url: String(item.url || "").trim(),
        note: String(item.note || "").trim(),
        collection: String(item.collection || "").trim(),
      });
      if (saved && saved.id) {
        bookmarks = [saved, ...bookmarks.filter((b) => b.id !== saved.id)];
        if (saved.collection && !collections.includes(saved.collection)) {
          collections = [...collections, saved.collection].sort();
        }
      }
      notifyBookmarksChanged();
      return saved;
    } catch (err) {
      if (triggerBtn) showError(triggerBtn, err.message || "Bookmark failed");
      return null;
    } finally {
      if (triggerBtn) triggerBtn.disabled = false;
    }
  }

  function makeBookmarkButton(item, opts) {
    const o = opts || {};
    const cls = "v2-bm-btn" + (o.size === "xs" ? " xs" : "") + (o.extraClass ? " " + o.extraClass : "");
    const btn = el("button", {
      type: "button",
      class: cls,
      "data-bm-kind": item.kind || "",
      "data-bm-target": String(item.target_id || ""),
      "aria-label": o.ariaLabel || "Toggle bookmark",
      onclick: (e) => {
        e.preventDefault();
        e.stopPropagation();
        toggleBookmark(item, btn);
      },
    }, "☆");
    syncBookmarkButton(btn);
    return btn;
  }

  function bookmarkHref(b) {
    if (!b) return "#";
    if (b.kind === "topic") return "/topics/" + encodeURIComponent(b.target_id);
    if (b.kind === "thread") return "/?thread=" + encodeURIComponent(b.target_id);
    if (b.url) return pageHref(b.url);
    if (b.kind === "source" && /^https?:\/\//i.test(b.target_id || "")) return pageHref(b.target_id);
    return "";
  }

  function isExternalBookmark(b) {
    return b && (b.kind === "source" || b.kind === "claim") && Boolean(bookmarkHref(b));
  }

  // ---- Mount Bookmarks Drawer DOM ----
  const bmBackdrop = el("div", { class: "v2-backdrop", id: "arachneBmBackdrop", hidden: true });
  const bmSearchInput = el("input", {
    type: "search",
    id: "arachneBmSearch",
    class: "v2-input",
    placeholder: "Filter saved items, notes, collections…",
    autocomplete: "off",
    "aria-label": "Filter saved bookmarks",
  });
  const bmKindBar = el("div", { class: "v2-mode-pills", id: "arachneBmKindBar", role: "group", "aria-label": "Filter bookmarks by kind" });
  const bmColBar = el("div", { class: "v2-bm-cols", id: "arachneBmColBar", hidden: true });
  const bmList = el("div", { class: "v2-bm-list", id: "arachneBmList" });
  const bmDrawer = el("aside", {
    class: "v2-drawer",
    id: "arachneBmDrawer",
    role: "dialog",
    "aria-modal": "true",
    "aria-labelledby": "arachneBmTitle",
    hidden: true,
  },
    el("div", { class: "v2-drawer-head" },
      el("h2", { class: "v2-drawer-title", id: "arachneBmTitle" }, "★ Saved Bookmarks"),
      el("button", {
        type: "button",
        class: "v2-btn subtle xs",
        id: "arachneBmClose",
        "aria-label": "Close saved bookmarks",
        onclick: () => closeBookmarksDrawer(),
      }, "Esc ✕")),
    el("div", { class: "v2-drawer-body" },
      el("div", { class: "v2-bm-filters" }, bmSearchInput, bmKindBar, bmColBar),
      bmList));

  bmBackdrop.addEventListener("click", () => closeBookmarksDrawer());
  bmSearchInput.addEventListener("input", () => {
    bmSearchQuery = bmSearchInput.value.trim().toLowerCase();
    renderBookmarksDrawer();
  });

  function renderBookmarksDrawer() {
    const kinds = [
      ["", "All"],
      ["topic", "Topics"],
      ["source", "Sources"],
      ["claim", "Claims"],
      ["thread", "Threads"],
    ];
    bmKindBar.replaceChildren(...kinds.map(([val, lbl]) => el("button", {
      type: "button",
      class: "v2-mode-pill",
      "aria-pressed": String(bmKindFilter === val),
      onclick: () => {
        bmKindFilter = val;
        renderBookmarksDrawer();
      },
    }, lbl)));

    const derivedCols = new Set(collections);
    for (const b of bookmarks) {
      if (b.collection) derivedCols.add(b.collection);
    }
    const sortedCols = [...derivedCols].sort();
    bmColBar.hidden = sortedCols.length === 0;
    if (sortedCols.length) {
      bmColBar.replaceChildren(
        el("button", {
          type: "button",
          class: "v2-tag-pill" + (bmCollectionFilter === "" ? " is-include" : ""),
          onclick: () => {
            bmCollectionFilter = "";
            renderBookmarksDrawer();
          },
        }, "All collections"),
        ...sortedCols.map((col) => el("button", {
          type: "button",
          class: "v2-tag-pill" + (bmCollectionFilter === col ? " is-include" : ""),
          onclick: () => {
            bmCollectionFilter = bmCollectionFilter === col ? "" : col;
            renderBookmarksDrawer();
          },
        }, col)));
    } else {
      bmColBar.replaceChildren();
    }

    let list = bookmarks.slice();
    if (bmKindFilter) list = list.filter((b) => b.kind === bmKindFilter);
    if (bmCollectionFilter) list = list.filter((b) => b.collection === bmCollectionFilter);
    if (bmSearchQuery) {
      list = list.filter((b) =>
        (b.title || "").toLowerCase().includes(bmSearchQuery) ||
        (b.note || "").toLowerCase().includes(bmSearchQuery) ||
        (b.collection || "").toLowerCase().includes(bmSearchQuery) ||
        (b.url || "").toLowerCase().includes(bmSearchQuery) ||
        (b.target_id || "").toLowerCase().includes(bmSearchQuery));
    }

    if (!list.length) {
      bmList.replaceChildren(el("div", { class: "v2-empty" },
        bookmarks.length
          ? "No saved bookmarks match this filter."
          : "No saved bookmarks yet. Click ☆ on any topic, thread, source, or claim to save it here."));
      return;
    }

    bmList.replaceChildren(...list.map((b) => {
      const href = bookmarkHref(b);
      const ext = isExternalBookmark(b);
      const isEditing = bmEditingId === b.id;

      const titleNode = href
        ? el("a", {
          class: "v2-source-title",
          href,
          target: ext ? "_blank" : null,
          rel: ext ? "noopener noreferrer" : null,
        }, b.title || b.target_id)
        : el("span", { class: "v2-source-title" }, b.title || b.target_id);

      let editForm = null;
      if (isEditing) {
        const colInput = el("input", {
          type: "text",
          class: "v2-input",
          placeholder: "Collection (e.g. reading-list)",
          value: b.collection || "",
          maxlength: "40",
          "aria-label": "Bookmark collection",
        });
        const noteInput = el("textarea", {
          class: "v2-textarea",
          placeholder: "Personal note…",
          maxlength: "4000",
          "aria-label": "Bookmark note",
        }, b.note || "");
        const saveBtn = el("button", { type: "submit", class: "v2-btn primary xs" }, "Save");
        const statusEl = el("span", { class: "v2-inline-status" }, "");
        editForm = el("form", {
          class: "v2-bm-edit-form",
          onsubmit: async (e) => {
            e.preventDefault();
            saveBtn.disabled = true;
            statusEl.textContent = "Saving…";
            try {
              const saved = await send("POST", "/api/bookmarks", {
                kind: b.kind,
                target_id: b.target_id,
                title: b.title,
                url: b.url || "",
                collection: colInput.value.trim(),
                note: noteInput.value.trim(),
              });
              bookmarks = bookmarks.map((x) => (x.id === b.id || bmKey(x.kind, x.target_id) === bmKey(b.kind, b.target_id) ? saved : x));
              if (saved.collection && !collections.includes(saved.collection)) {
                collections = [...collections, saved.collection].sort();
              }
              bmEditingId = "";
              notifyBookmarksChanged();
            } catch (err) {
              saveBtn.disabled = false;
              statusEl.className = "v2-inline-status error";
              statusEl.textContent = err.message || "Failed";
            }
          },
        },
          colInput,
          noteInput,
          el("div", { class: "v2-form-row" },
            saveBtn,
            el("button", {
              type: "button",
              class: "v2-btn subtle xs",
              onclick: () => {
                bmEditingId = "";
                renderBookmarksDrawer();
              },
            }, "Cancel"),
            statusEl));
      }

      const dom = b.url ? (hostOf(b.url) || "") : "";
      const metaParts = [dom, b.created_at ? agoShort(b.created_at) : ""].filter(Boolean).join(" · ");

      return el("article", { class: "v2-bm-item" },
        el("div", { class: "v2-bm-item-head" },
          el("div", { class: "v2-form-row" },
            el("span", { class: "v2-pill" }, b.kind),
            b.collection ? el("span", { class: "v2-pill solid" }, b.collection) : null,
            metaParts ? el("span", { class: "v2-mono v2-muted" }, metaParts) : null),
          el("div", { class: "v2-form-row" },
            el("button", {
              type: "button",
              class: "v2-link-btn",
              onclick: () => {
                bmEditingId = isEditing ? "" : b.id;
                renderBookmarksDrawer();
              },
            }, isEditing ? "Close" : "Note"),
            el("button", {
              type: "button",
              class: "v2-inline-tag-x",
              title: "Remove bookmark",
              "aria-label": "Remove bookmark " + (b.title || b.target_id),
              onclick: async () => {
                try {
                  await send("DELETE", "/api/bookmarks/" + encodeURIComponent(b.id));
                  bookmarks = bookmarks.filter((x) => x.id !== b.id);
                  if (bmEditingId === b.id) bmEditingId = "";
                  notifyBookmarksChanged();
                } catch (_) {}
              },
            }, "×"))),
        titleNode,
        !isEditing && b.note ? el("p", { class: "v2-bm-item-note" }, b.note) : null,
        editForm);
    }));
  }

  async function openBookmarksDrawer() {
    closeCmdK();
    bmBackdrop.hidden = false;
    bmDrawer.hidden = false;
    bmList.replaceChildren(el("p", { class: "v2-muted v2-mono" }, "Loading saved bookmarks…"));
    await refreshBookmarks();
    renderBookmarksDrawer();
    bmSearchInput.focus();
  }

  function closeBookmarksDrawer() {
    bmBackdrop.hidden = true;
    bmDrawer.hidden = true;
    bmEditingId = "";
  }

  // ---- Command Palette (⌘K / Ctrl+K) ----
  let cmdkOpen = false;
  let cmdkEntries = [];
  let cmdkFiltered = [];
  let cmdkActiveIdx = 0;
  let cmdkBgPaused = false;

  const cmdkBackdrop = el("div", { class: "v2-backdrop", id: "arachneCmdkBackdrop", hidden: true });
  const cmdkInput = el("input", {
    type: "search",
    id: "arachneCmdkInput",
    class: "v2-cmdk-input",
    placeholder: "Jump to topic, thread, bookmark, #tag, or action…",
    autocomplete: "off",
    "aria-label": "Command palette search",
  });
  const cmdkList = el("div", { class: "v2-cmdk-list", id: "arachneCmdkList", role: "listbox" });
  const cmdkModal = el("div", {
    class: "v2-cmdk-modal",
    id: "arachneCmdkModal",
    role: "dialog",
    "aria-modal": "true",
    "aria-label": "Command palette",
    hidden: true,
  },
    el("div", { class: "v2-cmdk-head" },
      el("span", { class: "v2-kbd" }, "⌘K"),
      cmdkInput,
      el("button", {
        type: "button",
        class: "v2-btn subtle xs",
        "aria-label": "Close command palette",
        onclick: () => closeCmdK(),
      }, "Esc")),
    cmdkList,
    el("div", { class: "v2-cmdk-foot" },
      el("span", {}, "↑↓ navigate · Enter open · Esc close")));

  cmdkBackdrop.addEventListener("click", () => closeCmdK());

  function fuzzyScore(text, query) {
    if (!query) return 1;
    const hay = String(text || "").toLowerCase();
    const tokens = query.toLowerCase().split(/\s+/).filter(Boolean);
    let score = 0;
    for (const tok of tokens) {
      const idx = hay.indexOf(tok);
      if (idx === -1) return -1;
      score += idx === 0 ? 5 : 2;
    }
    return score;
  }

  function buildCmdKEntries(topics, threads, bms, tags) {
    const entries = [];

    // Quick Actions
    entries.push({
      group: "Actions",
      title: "Home · Research Threads",
      meta: "/",
      keywords: "home ask threads landing workspace",
      run: () => location.assign("/"),
    });
    entries.push({
      group: "Actions",
      title: "Global Atlas",
      meta: "/atlas",
      keywords: "atlas graph constellation tree timeline",
      run: () => location.assign("/atlas"),
    });
    entries.push({
      group: "Actions",
      title: "★ Saved Bookmarks",
      meta: `${bms.length} saved`,
      keywords: "bookmarks saved star reading list favorites",
      run: () => openBookmarksDrawer(),
    });
    entries.push({
      group: "Actions",
      title: "Settings",
      meta: "/settings",
      keywords: "settings model api key mcp tokens zotero usage",
      run: () => location.assign("/settings"),
    });
    entries.push({
      group: "Actions",
      title: "Export Obsidian Vault",
      meta: ".zip",
      keywords: "export obsidian vault markdown download",
      run: () => location.assign("/api/export/obsidian"),
    });
    entries.push({
      group: "Actions",
      title: cmdkBgPaused ? "Resume Background LLM" : "Pause Background LLM",
      meta: cmdkBgPaused ? "currently paused" : "currently active",
      keywords: "pause resume background llm usage budget",
      run: async () => {
        try {
          const res = await send("POST", "/api/usage/background", { paused: !cmdkBgPaused });
          cmdkBgPaused = Boolean(res && res.background_paused);
          const bgBtn = $("usageBgBtn");
          if (bgBtn) bgBtn.textContent = cmdkBgPaused ? "Resume" : "Pause";
          const pill = $("usagePill");
          if (pill) pill.classList.toggle("is-paused", cmdkBgPaused);
        } catch (_) {}
      },
    });

    for (const t of topics) {
      const tagsTxt = Array.isArray(t.tags) ? t.tags.map((x) => "#" + x).join(" ") : "";
      entries.push({
        group: "Topics",
        title: t.name || "Untitled Topic",
        meta: [tagsTxt, `${t.page_count || 0} sources`].filter(Boolean).join(" · "),
        keywords: `${t.name || ""} ${t.description || ""} ${tagsTxt}`,
        run: () => location.assign("/topics/" + encodeURIComponent(t.id)),
      });
    }

    for (const th of threads) {
      const title = (th.title || "").trim() || "Untitled thread";
      const cnt = Number(th.turn_count || 0);
      entries.push({
        group: "Threads",
        title,
        meta: `${cnt} ${cnt === 1 ? "turn" : "turns"}`,
        keywords: `${title} ${(th.include_tags || []).map((x) => "#" + x).join(" ")}`,
        run: () => location.assign("/?thread=" + encodeURIComponent(th.id)),
      });
    }

    for (const b of bms) {
      const href = bookmarkHref(b);
      entries.push({
        group: "Bookmarks",
        title: "★ " + (b.title || b.target_id),
        meta: [b.kind, b.collection].filter(Boolean).join(" · "),
        keywords: `${b.title || ""} ${b.note || ""} ${b.collection || ""} ${b.kind || ""}`,
        run: () => {
          if (href) {
            if (isExternalBookmark(b)) window.open(href, "_blank", "noopener,noreferrer");
            else location.assign(href);
          } else {
            openBookmarksDrawer();
          }
        },
      });
    }

    for (const tg of tags) {
      const tagName = tg.tag || "";
      if (!tagName) continue;
      entries.push({
        group: "Tags",
        title: "#" + tagName,
        meta: `${tg.topic_count || 0} topics · ${tg.page_count || 0} sources`,
        keywords: `#${tagName} ${tagName}`,
        run: () => location.assign("/atlas?include_tags=" + encodeURIComponent(tagName)),
      });
    }

    return entries;
  }

  function renderCmdKList() {
    const q = cmdkInput.value.trim();
    const scored = [];
    for (const entry of cmdkEntries) {
      const s = fuzzyScore(entry.title + " " + entry.meta + " " + (entry.keywords || ""), q);
      if (s >= 0) scored.push({ entry, s });
    }
    if (q) scored.sort((a, b) => b.s - a.s);
    cmdkFiltered = scored.slice(0, 40).map((x) => x.entry);
    if (cmdkActiveIdx >= cmdkFiltered.length) cmdkActiveIdx = 0;

    if (!cmdkFiltered.length) {
      cmdkList.replaceChildren(el("div", { class: "v2-empty" }, q ? `No matches for “${q}”.` : "Type to jump…"));
      return;
    }

    const nodes = [];
    let lastGroup = "";
    cmdkFiltered.forEach((entry, idx) => {
      if (entry.group !== lastGroup) {
        lastGroup = entry.group;
        nodes.push(el("div", { class: "v2-cmdk-group" }, lastGroup));
      }
      const btn = el("button", {
        type: "button",
        role: "option",
        class: "v2-cmdk-item" + (idx === cmdkActiveIdx ? " is-active" : ""),
        "aria-selected": String(idx === cmdkActiveIdx),
        onmouseenter: () => {
          cmdkActiveIdx = idx;
          updateCmdKActiveVisual();
        },
        onclick: () => executeCmdKIndex(idx),
      },
        el("span", { class: "v2-cmdk-item-title" }, entry.title),
        entry.meta ? el("span", { class: "v2-cmdk-item-meta" }, entry.meta) : null);
      btn.dataset.cmdkIdx = String(idx);
      nodes.push(btn);
    });

    cmdkList.replaceChildren(...nodes);
  }

  function updateCmdKActiveVisual() {
    const items = cmdkList.querySelectorAll(".v2-cmdk-item");
    items.forEach((node) => {
      const active = Number(node.dataset.cmdkIdx) === cmdkActiveIdx;
      node.classList.toggle("is-active", active);
      node.setAttribute("aria-selected", String(active));
      if (active) node.scrollIntoView({ block: "nearest" });
    });
  }

  function executeCmdKIndex(idx) {
    const entry = cmdkFiltered[idx];
    if (!entry) return;
    closeCmdK();
    entry.run();
  }

  cmdkInput.addEventListener("input", () => {
    cmdkActiveIdx = 0;
    renderCmdKList();
  });

  cmdkInput.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      if (!cmdkFiltered.length) return;
      cmdkActiveIdx = (cmdkActiveIdx + 1) % cmdkFiltered.length;
      updateCmdKActiveVisual();
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      if (!cmdkFiltered.length) return;
      cmdkActiveIdx = (cmdkActiveIdx - 1 + cmdkFiltered.length) % cmdkFiltered.length;
      updateCmdKActiveVisual();
    } else if (e.key === "Enter") {
      e.preventDefault();
      executeCmdKIndex(cmdkActiveIdx);
    } else if (e.key === "Escape") {
      e.preventDefault();
      closeCmdK();
    }
  });

  async function openCmdK() {
    closeBookmarksDrawer();
    cmdkOpen = true;
    cmdkActiveIdx = 0;
    cmdkInput.value = "";
    cmdkBackdrop.hidden = false;
    cmdkModal.hidden = false;
    cmdkList.replaceChildren(el("p", { class: "v2-muted v2-mono v2-cmdk-loading" }, "Loading…"));
    cmdkInput.focus();

    let topics = [];
    let threads = [];
    let tags = [];
    await Promise.all([
      api("/api/brain/topics").then((r) => { topics = (r && r.topics) || []; }).catch(() => {}),
      api("/api/threads?limit=50").then((r) => { threads = (r && r.threads) || []; }).catch(() => {}),
      api("/api/brain/tags").then((r) => { tags = (r && r.tags) || []; }).catch(() => {}),
      refreshBookmarks(),
      api("/api/usage").then((u) => { cmdkBgPaused = Boolean(u && u.background_paused); }).catch(() => {}),
    ]);

    if (!cmdkOpen) return;
    cmdkEntries = buildCmdKEntries(topics, threads, bookmarks, tags);
    renderCmdKList();
  }

  function closeCmdK() {
    cmdkOpen = false;
    cmdkBackdrop.hidden = true;
    cmdkModal.hidden = true;
  }

  // ---- Mount Overlays & Global Listeners ----
  document.body.append(bmBackdrop, bmDrawer, cmdkBackdrop, cmdkModal);

  document.addEventListener("keydown", (e) => {
    if ((e.metaKey || e.ctrlKey) && !e.altKey && e.key.toLowerCase() === "k") {
      e.preventDefault();
      if (cmdkOpen) closeCmdK();
      else openCmdK();
      return;
    }
    if (e.key === "Escape") {
      if (cmdkOpen) {
        e.stopPropagation();
        closeCmdK();
      } else if (!bmDrawer.hidden) {
        e.stopPropagation();
        closeBookmarksDrawer();
      }
    }
  });

  document.addEventListener("click", (e) => {
    if (e.target.closest("[data-cmdk-open]")) {
      e.preventDefault();
      openCmdK();
    } else if (e.target.closest("[data-bookmarks-open]")) {
      e.preventDefault();
      openBookmarksDrawer();
    }
  });

  // Expose Clean Global Helpers
  window.ArachneBookmarks = {
    isSaved: (kind, targetId) => Boolean(findBookmark(kind, targetId)),
    get: findBookmark,
    toggle: toggleBookmark,
    makeButton: makeBookmarkButton,
    syncButtons: syncAllBookmarkButtons,
    openDrawer: openBookmarksDrawer,
    closeDrawer: closeBookmarksDrawer,
    refresh: refreshBookmarks,
  };

  window.ArachneCmdK = {
    open: openCmdK,
    close: closeCmdK,
  };

  // Initial silent hydration so ☆/★ buttons reflect saved state immediately
  refreshBookmarks();
})();
