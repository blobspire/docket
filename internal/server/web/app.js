// docket: the item sheet with its answer dock, one-tap closes, the keyboard,
// and a refresh that never yanks a row out from under you.
(() => {
  const $ = (s, el = document) => el.querySelector(s);
  const $$ = (s, el = document) => [...el.querySelectorAll(s)];
  const ss = {
    get: (k) => { try { return sessionStorage.getItem(k); } catch (_) { return null; } },
    set: (k, v) => { try { sessionStorage.setItem(k, v); } catch (_) {} },
  };
  const timeout = (ms) => (AbortSignal.timeout ? AbortSignal.timeout(ms) : undefined);
  const scrim = $("#scrim"), nscrim = $("#nscrim"), lbEl = $("#lb"), track = $("#lb-tr");
  const solo = !!$(".sheet-page"); // an item's own page
  const docket = document.body.dataset.page === "docket" && !solo;
  const finePointer = matchMedia("(hover: hover) and (pointer: fine)");
  const escId = (id) => CSS.escape(id);

  // ---- state ------------------------------------------------------------------------
  let sel = null; // the selected row's item id
  // The selection is for the keyboard: a press on the list, or a mouse or a
  // tap that closes an item, clears it; j/k then pick up from resume.
  let pointer = false, resume = null;
  let openId = solo ? $(".sheet")?.dataset.id : null; // the item in the sheet
  let pushed = false; // the sheet added a history entry (Back closes it)
  let sheetSeq = 0;
  let listURL = solo ? "/" : location.pathname + location.search;
  const pending = new Set(); // items with an action on its way: one at a time
  let noteDone = null; // what the open note does with its text

  // ---- rows -----------------------------------------------------------------------------
  // Rows you can see: a folded "Waiting on agents" hides its rows.
  const visible = (r) => r.offsetParent !== null && !r.closest("details:not([open])");
  // Rows on their way out (an action sent) can't be selected or acted on;
  // with all=true they still count, to find what comes after one.
  const gone = (r) => r.matches(".leaving, .gone-l, .gone-r");
  const rowIds = (all = false) => $$(".rw[data-id]").filter((r) => visible(r) && (all || !gone(r))).map((r) => r.dataset.id);
  const rowOf = (id) => id && $(`.row[data-id="${escId(id)}"]`);
  const markSel = (scroll) => {
    $$(".row.sel").forEach((r) => r.classList.remove("sel"));
    const r = rowOf(sel);
    if (!r || !visible(r.closest(".rw"))) return;
    r.classList.add("sel");
    if (scroll) r.scrollIntoView({ block: "nearest" });
  };
  const clearSel = () => { if (sel) resume = sel; sel = null; markSel(false); };
  // An item still waiting on the human: where Done and the others make sense
  // (not an answer waiting on its agent, or a snoozed one).
  const actionable = (id) => { const r = rowOf(id); return !!r && !r.dataset.quiet && !r.dataset.kept; };
  // The next item to show after this one goes: the one after it that still
  // needs you, else the one before.
  const nextAfter = (id) => {
    const order = rowIds(true), i = order.indexOf(id);
    const leaving = (x) => { const r = $(`.rw[data-id="${escId(x)}"]`); return !r || gone(r); };
    const ok = (x) => x !== id && !pending.has(x) && !leaving(x) && (!docket || actionable(x));
    if (i < 0) return null;
    return order.slice(i + 1).find(ok) || order.slice(0, i).reverse().find(ok) || null;
  };

  // ---- toast ----------------------------------------------------------------------------
  const toastEl = $("#toast");
  let toastTimer, undoId = null, undoDecision = "", keepId = null, undoFn = null;
  const toast = (msg, { undo = null, keep = null, err = false, decision = "", ms = 0, onUndo = null } = {}) => {
    $("#toast-t").textContent = msg;
    undoId = undo; keepId = keep; undoDecision = undo ? decision : ""; undoFn = onUndo;
    $("#toast-u").hidden = !(undo || onUndo);
    $("#toast-k").hidden = !keep;
    toastEl.classList.toggle("err", err);
    placeToast();
    toastEl.hidden = false;
    toastEl.style.animation = "none"; void toastEl.offsetWidth; toastEl.style.animation = "";
    clearTimeout(toastTimer);
    toastTimer = setTimeout(hideToast, ms || (undo || keep || err ? 6500 : 3500));
  };
  const hideToast = () => { toastEl.hidden = true; undoId = keepId = null; undoFn = null; };
  // Above the dock while an item is open, and above the "list changed"
  // pill, so it never covers a button.
  const placeToast = () => {
    let b = 22;
    const d = openId && $(".sheet .dock"), pill = $(".updated");
    if (d) b = Math.max(b, innerHeight - d.getBoundingClientRect().top + 12);
    if (pill && !pill.hidden) b = Math.max(b, innerHeight - pill.getBoundingClientRect().top + 8);
    toastEl.style.bottom = b > 22 ? `${b}px` : "";
  };
  const showPill = (on) => { const p = $(".updated"); if (p && p.hidden === on) { p.hidden = !on; placeToast(); } };
  addEventListener("resize", placeToast);
  // A toast for the page about to load (an item's own page goes back to the list).
  const carry = (msg, undo, ms = 0) => ss.set("docket.toast", JSON.stringify({ msg, undo, ms, at: Date.now() }));

  // ---- the item sheet ---------------------------------------------------------------------
  const listLabel = () => $("main[data-label]")?.dataset.label || "docket";
  // Each piece of the sheet as the server sent it (the page changes some: it
  // folds a long file, say), which is what an update is compared with.
  const sent = new WeakMap();
  // Words you typed in a sheet's box (a reply, or changes to a draft) and
  // haven't sent are kept for this tab, by item and box. So they
  // outlast the sheet being updated, closed or reloaded, and never turn up
  // in another kind of box. open: it was on screen, not put away.
  //
  // They're for what the item asked when you last typed in the box (q, its
  // data-q then), however they come to be in it later. An answer says so
  // when it's sent, and the server refuses it if the item asks something
  // else by now. Sent again, the words are for what it was refused for
  // (told), if that's what's on screen.
  const wordsKey = (id, box) => `docket.words.${id}.${box}`;
  const keptWords = (id, box) => { try { return JSON.parse(ss.get(wordsKey(id, box)) || "null"); } catch (_) { return null; } };
  const keepWords = (id, box, text, open = false, q = "") => ss.set(wordsKey(id, box), text.trim() ? JSON.stringify({ text, open, q }) : "");
  const typedFor = new WeakMap(), told = new WeakMap(); // by textarea
  // Words you put away, back in a box that's always open. They're still put
  // away: once the box can be folded again, it is. Typing in it ends that.
  const putAway = new WeakSet();
  const keepForm = (f) => {
    const sh = f && f.closest(".sheet"), x = f && $("textarea", f);
    if (sh && x && f.dataset.part) keepWords(sh.dataset.id, f.dataset.part, x.value, !f.hidden && !putAway.has(x), typedFor.get(x) || "");
  };
  const askedIn = (x) => {
    const q = x.closest(".sheet").dataset.q;
    return told.get(x) === q ? q : typedFor.get(x) || "unknown";
  };
  // What was sent isn't kept, unless you've typed more since: in its box, the
  // one that's replaced it, or one that's gone.
  const forgetWords = (id, x, sent) => {
    const box = x.form.dataset.part, now = x.isConnected ? x : $(`.sheet[data-id="${escId(id)}"] [data-part="${box}"] textarea`);
    if ((now ? now.value : keptWords(id, box)?.text || "").trim() === sent) keepWords(id, box, "");
  };
  const filled = new WeakSet();
  const fillForms = (sh) => $$(".dock form[data-part]", sh).forEach((f) => {
    const x = $("textarea", f);
    if (!x || filled.has(f)) return;
    filled.add(f);
    const kept = keptWords(sh.dataset.id, f.dataset.part);
    if (!kept || x.value) return;
    x.value = kept.text;
    typedFor.set(x, kept.q);
    if (kept.open) f.hidden = false;
    else if (!f.hidden) putAway.add(x);
    if (!f.hidden) grow(x);
  });
  const setupSheet = (sh) => {
    $$("[data-part]", sh).forEach((p) => { if (!sent.has(p)) sent.set(p, p.outerHTML); });
    fillForms(sh);
    const order = rowIds(), i = order.indexOf(openId);
    const back = $("[data-back]", sh);
    if (!solo && back) $("span", back).textContent = listLabel();
    const pos = $("[data-pos]", sh);
    if (!solo && i >= 0 && pos) {
      pos.textContent = `${i + 1} of ${order.length}`;
      $$("[data-nav]", sh).forEach((b) => {
        b.hidden = false;
        b.disabled = +b.dataset.nav < 0 ? i <= 0 : i >= order.length - 1;
      });
    } else {
      if (pos) pos.textContent = "";
      $$("[data-nav]", sh).forEach((b) => { b.hidden = true; });
    }
    // An item's own page goes back to the list you came from.
    if (solo && back) {
      try {
        const r = new URL(document.referrer);
        if (r.origin === location.origin && !r.pathname.startsWith("/item/")) {
          back.href = r.pathname + r.search;
          const names = { "/stash": "Stash", "/ideas": "Ideas", "/search": "Search", "/brain": "Brain", "/leads": "Leads", "/evidence": "Evidence", "/health": "Health", "/timeline": "Timeline" };
          const q = r.searchParams;
          $("span", back).textContent = r.pathname === "/" ? (q.get("p") || q.get("place") || (q.get("view") === "now" ? "Act now" : "All")) : names[r.pathname] || "Back";
        }
      } catch (_) {}
    }
    fadeOptions($(".dk-a", sh), true);
    seeTalk(sh);
    // A long attachment folds, with a button to see all of it.
    $$(".doc-b.clamp", sh).forEach((d) => {
      const long = d.scrollHeight > d.clientHeight + 4;
      d.classList.toggle("long", long);
      d.nextElementSibling.hidden = !long;
    });
    placeToast();
  };
  const fadeOptions = (opts, first) => {
    if (!opts) return;
    if (first) opts.classList.toggle("scrolls", opts.scrollHeight > opts.clientHeight + 2);
    opts.classList.toggle("over", opts.classList.contains("scrolls") && opts.scrollTop + opts.clientHeight < opts.scrollHeight - 2);
  };
  document.addEventListener("scroll", (e) => { if (e.target.matches && e.target.matches(".dk-a")) fadeOptions(e.target); }, true);
  const skeleton = (label) => {
    const sh = document.createElement("div");
    sh.className = "sheet";
    sh.innerHTML = `<header class="sh-h"><a class="back" data-back><svg class="ic" aria-hidden="true"><use href="#i-chev-l"/></svg><span></span></a></header><div class="sh-b"></div>`;
    $("a", sh).href = listURL;
    $("span", sh).textContent = label;
    return sh;
  };
  async function openSheet(id, how = "push") {
    const seq = ++sheetSeq;
    const again = !scrim.hidden;
    // The sheet on screen is the previous item's until the next one arrives:
    // nothing on it may act meanwhile.
    if (again) { const old = sheetEl(); if (old) { old.classList.add("busy"); old.inert = true; } }
    openId = sel = id;
    markSel(true);
    let opened = 0;
    if (!again) {
      opened = performance.now();
      scrim.replaceChildren(skeleton(listLabel()));
      scrim.hidden = false;
      scrim.firstElementChild.addEventListener("animationend", placeToast, { once: true });
      document.body.classList.add("sheet-open");
    }
    if (how === "push" && !pushed) { history.pushState({ sheet: id }, "", `/item/${encodeURIComponent(id)}`); pushed = true; }
    else if (how !== "none") history.replaceState(pushed ? { sheet: id } : null, "", `/item/${encodeURIComponent(id)}`);
    let sh = null;
    try {
      const res = await fetch(`/item/${encodeURIComponent(id)}`, { signal: timeout(15000) });
      if (res.ok) sh = $(".sheet", new DOMParser().parseFromString(await res.text(), "text/html"));
    } catch (_) {}
    if (seq !== sheetSeq || openId !== id) return; // another item (or none) since
    if (!sh) { closeSheet(); toast("Couldn't open that item", { err: true }); return; }
    // The real sheet takes the skeleton's place mid-way through its slide,
    // never starting over.
    const elapsed = opened ? performance.now() - opened : Infinity;
    if (elapsed < 320) {
      sh.style.animationDelay = `-${Math.round(elapsed)}ms`;
      sh.addEventListener("animationend", placeToast, { once: true }); // the dock has landed
    } else sh.classList.add("again");
    scrim.replaceChildren(sh);
    setupSheet(sh);
    const body = $(".sh-b", sh);
    body.scrollTop = 0;
    // Opened for an answer: start at the conversation.
    const news = how !== "none" && $("[data-unseen]", sh);
    if (news) body.scrollTop = news.getBoundingClientRect().top - body.getBoundingClientRect().top - 12;
    // Focus the scrolling body: the arrows, Space and Page Down read it, and
    // Enter means nothing there.
    body.tabIndex = -1;
    body.focus({ preventScroll: true });
  }
  // Close it: through history when the sheet added an entry, so the
  // browser's Back and this one agree.
  const closeSheet = () => { if (pushed) { pushed = false; history.back(); } else shut(); };
  const shut = () => {
    sheetSeq++;
    pushed = false;
    openId = null;
    scrim.hidden = true;
    scrim.replaceChildren();
    document.body.classList.remove("sheet-open");
    if (location.pathname.startsWith("/item/")) history.replaceState(null, "", listURL);
    if (pointer) clearSel(); else markSel(true);
    placeToast();
  };
  addEventListener("popstate", (e) => {
    if (solo) return;
    const want = e.state && e.state.sheet;
    if (want && want !== openId) { pushed = true; openSheet(want, "none"); }
    else if (!want && openId) { pushed = false; shut(); }
    else if (!want && !scrim.hidden) shut();
  });
  const nav = (d) => {
    if (!openId || solo) return;
    const order = rowIds(), i = order.indexOf(openId), j = i + d;
    if (i < 0 || j < 0 || j >= order.length) return;
    openSheet(order[j], "replace");
  };
  const sheetEl = () => (openId ? $(".sheet") : null);
  const sheetScroller = (sh) => sh && ($(".sh-b", sh) || sh); // what scrolls in a sheet
  const liveSheet = () => { const sh = sheetEl(); return sh && sh.dataset.id === openId && !sh.classList.contains("busy") && $(".dock", sh) ? sh : null; };

  // The answer box: folded under the options until Reply (or r).
  const replyForm = () => $('.sheet [data-reply][data-part="dk-answer"]') || $(".sheet [data-reply]");
  const openReply = () => {
    if (!liveSheet()) return;
    const f = replyForm();
    if (!f) return toast("This item takes no written answer");
    f.hidden = false;
    $("textarea", f).focus();
    keepForm(f);
    placeToast();
  };
  const closeReply = (f = replyForm()) => {
    if (!f) return;
    if ($("[data-reply-x]", f)) { f.hidden = true; $("[data-reply-err]")?.setAttribute("hidden", ""); keepForm(f); placeToast(); }
    $("textarea", f).blur();
    refocus();
  };
  // Ask an agent: the capture sheet (dictate.js), about the open item.
  const askAgent = () => {
    const sh = solo ? sheetEl() : liveSheet();
    if (!sh || !window.docketDictate) return;
    let targets = [];
    try { targets = JSON.parse(sh.dataset.targets || "[]"); } catch (_) {}
    if (!targets.length) return toast("No agent can take a question about this");
    window.docketDictate.ask({ id: sh.dataset.id, title: $(".sh-t", sh)?.textContent || "", targets });
  };
  // It's scrolled to only if you were still in the pop-up (there): by now you
  // may be reading something else.
  window.docketAsked = async (id, there) => {
    await updateSheet();
    const sh = shown(), last = there && sh && sh.dataset.id === id && $$(".tk", sh).pop();
    if (last) last.scrollIntoView({ block: "nearest" });
  };
  // The newest answer counts as seen once its start has been on screen, and
  // a good part of it has for a second, with nothing over it.
  let talkObs = null, talkTimer = 0;
  const seenStarts = new Set(); // answers whose start has been on screen (an update swaps their element)
  const seeTalk = (sh) => {
    if (talkObs) { talkObs.disconnect(); talkObs = null; }
    clearTimeout(talkTimer);
    const t = sh && $("[data-unseen]", sh), newest = t && ($$(".tk-ag.new", t).pop() || $$(".tk", t).pop());
    if (!newest || !("IntersectionObserver" in window)) return;
    const id = sh.dataset.id, upto = t.dataset.unseen, key = newest.dataset.id || upto;
    const covered = () => document.hidden || !$(".help").hidden || !nscrim.hidden || !lbEl.hidden || !!(window.docketDictate && window.docketDictate.isOpen());
    let enough = false, start = false; // enough of it, and its start, are on screen
    const look = () => {
      clearTimeout(talkTimer);
      if (!t.isConnected) return;
      if (start && !covered()) seenStarts.add(key);
      if (enough && seenStarts.has(key) && !covered()) talkTimer = setTimeout(seen, 1000);
      else if (covered() && (start || enough)) talkTimer = setTimeout(look, 1000); // until it isn't
    };
    const seen = async () => {
      if (!t.isConnected) return;
      if (covered()) return look();
      try {
        const res = await fetch(`/item/${encodeURIComponent(id)}/seen`, { method: "POST", body: new URLSearchParams({ upto }), headers: { "X-Requested-With": "fetch" }, signal: timeout(8000) });
        if (res.ok) {
          if (talkObs) { talkObs.disconnect(); talkObs = null; }
          t.removeAttribute("data-unseen");
          refresh();
          return;
        }
      } catch (_) {}
      if (t.isConnected) talkTimer = setTimeout(seen, 5000); // docket didn't hear: tell it again
    };
    const head = $(".tk-h", newest);
    talkObs = new IntersectionObserver((es) => {
      for (const x of es) {
        if (x.target === head) start = x.isIntersecting;
        else enough = x.isIntersecting && (x.intersectionRatio >= 0.5 || x.intersectionRect.height >= 120);
      }
      look();
    }, { threshold: [0, 0.1, 0.25, 0.5, 0.75, 1], rootMargin: `-${Math.max(0, Math.round($(".sh-h", sh).getBoundingClientRect().bottom))}px 0px 0px 0px` });
    talkObs.observe(head);
    talkObs.observe(newest);
  };
  document.addEventListener("visibilitychange", () => { if (!document.hidden) seeTalk(sheetEl()); });
  const grow = (t) => { t.style.height = "auto"; t.style.height = Math.min(t.scrollHeight, 160) + "px"; };

  // ---- actions --------------------------------------------------------------------------------
  const verb = { approve: "approve it", decline: "decline it", choose: "send that", answer: "send that", handoff: "hand it to the agent", done: "mark it done",
    dismiss: "dismiss it", noise: "close it", snooze: "snooze it", stash: "stash it", unstash: "take it off the Stash",
    reopen: "put it back", reclassify: "move it", undo: "undo that", "ask-retry": "try that again" };
  const clip = (s) => (s.length > 28 ? s.slice(0, 27) + "…" : s);
  const said = (action, extra, id) => {
    switch (action) {
      case "answer": return `Sent “${clip(extra.text)}” to the agent`;
      case "ask-retry": return "Trying again. The answer comes back to the item";
      case "choose": { const b = $(`.sheet [data-option="${extra.option}"] span`); return (b ? `Sent “${clip(b.textContent)}” to the agent` : "Sent to the agent") + (extra.text ? ", with your note" : ""); }
      case "approve": return extra.text ? "Approved, with your note" : "Approved";
      case "handoff": return extra.text ? "Handed to the agent, with your note" : "Handed to the agent";
      case "decline": return extra.text ? "Declined, with your note" : "Declined";
      case "done": return "Marked done";
      case "dismiss": return "Dismissed";
      case "noise": {
        if (!extra.text) return "Marked not worth your time";
        const el = (openId === id && sheetEl()) || rowOf(id);
        return el && el.hasAttribute("data-email") ? "Closed. Triage reads your note from now on." : "Closed. Your note goes to the agent.";
      }
      case "snooze": return extra.until === "hour" ? "Snoozed for an hour" : "Snoozed until tomorrow, 9:00";
      case "stash": return "Stashed";
      case "unstash": return "Off the Stash";
      case "reopen": return "Back on your docket";
      case "reclassify": return "Moved";
      case "undo": return "Undone";
    }
    return "Done";
  };
  // What leaves the list it's on (and slides out).
  const leaves = (action) => !["reclassify", "undo", "ask-retry"].includes(action);
  window.docketAskClosed = () => refocus(); // the pop-up was over the sheet
  const answers = ["approve", "decline", "choose", "answer", "handoff"];
  // The actions whose message to the agent the server holds back for a moment
  // (undoHold in deliver.go): an answer, a "marked done" (a done, or a stash
  // that closes the item) and a "not worth my time" note. Their toast offers
  // Undo for a second less than the hold, so an Undo from it reaches the
  // server while the message is still held, unless the round trip takes over
  // a second; after the hold it has gone out.
  const held = [...answers, "done", "noise", "stash"];
  const heldUndoMs = 5000;

  // words: the box whose words go with it, if any.
  async function act(id, action, extra = {}, words = null) {
    if (!id || pending.has(id)) return false;
    const inSheet = openId === id;
    const sh = inSheet ? sheetEl() : null;
    if (sh && answers.includes(action) && justChanged(sh)) {
      toast("This just changed: look it over, then answer", { err: true });
      return false;
    }
    if (words) extra = { ...extra, text: words.value.trim(), asked: askedIn(words) };
    pending.add(id);
    sh?.classList.add("busy");
    const rw = $(`.rw[data-id="${escId(id)}"]`);
    const movedFrom = !inSheet && sel === id && leaves(action) && rw ? id : null;
    let movedTo = null;
    if (movedFrom) { sel = movedTo = nextAfter(id); markSel(true); }
    if (rw && leaves(action)) rw.classList.add("leaving");
    const msg = said(action, extra, id); // while the sheet still shows this item
    let err = "", decision = "", changed = false;
    try {
      const body = new URLSearchParams({ action, ...extra });
      const res = await fetch(`/item/${encodeURIComponent(id)}/act`, { method: "POST", body, headers: { "X-Requested-With": "fetch" }, signal: timeout(20000) });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) err = data.error || `Couldn't ${verb[action] || action}`;
      else decision = data.decision || "";
      changed = !!data.asks;
      if (changed && words) told.set(words, data.asks);
    } catch (_) {
      err = `Couldn't ${verb[action] || action}: the server didn't answer`;
    }
    if (!err && solo && action !== "ask-retry") {
      // Leaving for the list: nothing more from this page meanwhile.
      sh?.classList.add("busy");
    } else {
      pending.delete(id);
      sh?.classList.remove("busy");
    }
    if (err) {
      rw?.classList.remove("leaving");
      if (movedFrom && (sel === movedTo || sel === null) && !openId) { sel = movedFrom; markSel(true); } // it's still there, and you haven't moved on
      toast(err, { err: true });
      refresh();
      if (changed && sh) showChange(sh);
      else if (inSheet) updateSheet(); // it may have changed since you opened it
      return false;
    }
    // What u (and the toast's Undo) undoes next; an undo leaves nothing more.
    // Undo exactly what this logged; an action that logged nothing (a move to
    // where it already was) has nothing to undo.
    if (words) forgetWords(id, words, extra.text);
    const undo = action === "undo" || action === "reopen" || !decision ? null : id;
    ss.set("docket.last", undo ? `${undo} ${decision}` : "");
    // After a done or an answer, the toast offers to keep it on the Stash.
    const noStash = !!(rw && rw.querySelector("[data-nostash]")) || !!(sh && sh.hasAttribute("data-nostash"));
    const keep = (action === "done" || answers.includes(action)) && !noStash ? id : null;
    const ms = undo && held.includes(action) ? heldUndoMs : 0;
    if (action === "ask-retry") { // the open item shows it, and nothing you're doing there is touched
      toast(msg);
      updateSheet();
      refresh();
      return true;
    }
    if (solo) {
      // From an item's own page: back to the list it came from (fresh), or
      // stay for an undo, a move or a reopen, which keep it here.
      carry(msg, undo ? `${undo} ${decision}` : null, ms);
      if (["undo", "reclassify", "reopen", "stash", "unstash"].includes(action)) { location.reload(); return true; }
      let to = "/";
      try { const r = new URL(document.referrer); if (r.origin === location.origin && !r.pathname.startsWith("/item/")) to = r.pathname + r.search; } catch (_) {}
      location.href = to;
      return true;
    }
    toast(msg, { undo, keep, decision, ms });
    if (inSheet && openId === id) {
      if (!leaves(action)) openSheet(id, "replace"); // show it as it is now
      else {
        const nx = nextAfter(id);
        if (nx) openSheet(nx, "replace"); else closeSheet();
      }
    }
    if (rw && leaves(action) && document.body.dataset.page !== "search") {
      rw.classList.add(action === "dismiss" || action === "noise" || action === "snooze" ? "gone-l" : "gone-r");
      setTimeout(refresh, 190);
    } else refresh();
    return true;
  }
  const undoLast = () => {
    if (undoFn) { const f = undoFn; hideToast(); return f(); }
    // Undo exactly the decision it reported (another tab may have acted since).
    const [id, decision] = undoId ? [undoId, undoDecision] : (ss.get("docket.last") || "").split(" ");
    hideToast();
    if (!id) return toast("Nothing to undo");
    if (pending.size) return toast("Still sending; press u again in a moment");
    act(id, "undo", decision ? { decision } : {});
  };

  // ---- "not worth my time" ------------------------------------------------------------------
  // Every "Not worth it" asks why first, in an optional note: an item's goes
  // to the agent that filed it, an email's to triage, which reads it on
  // every later check. done closes the thing, with the note or without one.
  const openNote = (title, email, done) => {
    noteDone = done;
    const ta = $("#note-ta");
    $("#note-t").textContent = (title || "").trim();
    ta.value = "";
    ta.placeholder = email ? ta.dataset.email : ta.dataset.agent;
    nscrim.hidden = false;
    if (finePointer.matches) ta.focus();
  };
  const noteItem = (id) => {
    const r = rowOf(id), sh = openId === id ? sheetEl() : null;
    const title = (sh && $(".sh-t", sh)?.textContent) || (r && $(".t", r)?.textContent) || "";
    openNote(title, !!(sh || r)?.hasAttribute("data-email"), (text) => act(id, "noise", { text }));
  };
  const refocus = () => { const b = !solo && sheetEl() && $(".sh-b", sheetEl()); if (b && b.tabIndex === -1) b.focus({ preventScroll: true }); };
  const closeNote = () => { nscrim.hidden = true; noteDone = null; refocus(); };
  // Sent, the note closes under you: what you type on isn't shortcuts, here
  // or on the page an item's own page goes on to.
  const sendNote = (text) => { const done = noteDone; closeNote(); justTyped(); if (done) done(text); };

  // ---- attachment viewer ----------------------------------------------------------------------
  let lbImgs = [], lbAt = 0;
  let lbFrom = null;
  const openLB = (imgs, k, from) => {
    if (!imgs.length) return;
    lbFrom = from || null;
    lbImgs = imgs;
    track.replaceChildren(...imgs.map((a) => {
      const s = document.createElement("div"), img = document.createElement("img");
      s.className = "lb-s"; img.src = a.src; img.alt = a.name; s.append(img);
      return s;
    }));
    lbEl.hidden = false;
    $(".lb-p", lbEl).hidden = $(".lb-n", lbEl).hidden = imgs.length < 2;
    requestAnimationFrame(() => { track.scrollLeft = k * track.clientWidth; setLB(k); });
    $(".lb-x", lbEl).focus({ preventScroll: true });
  };
  const setLB = (k) => {
    lbAt = k;
    const n = lbImgs.length, a = lbImgs[k];
    $("#lb-cap").textContent = a.name;
    $("#lb-cnt").textContent = n > 1 ? `${k + 1} of ${n}` : "";
    $("#lb-dl").href = a.src;
    $(".lb-p", lbEl).disabled = k === 0;
    $(".lb-n", lbEl).disabled = k === n - 1;
  };
  const goLB = (d) => {
    const k = Math.max(0, Math.min(lbImgs.length - 1, lbAt + d));
    const reduce = matchMedia("(prefers-reduced-motion: reduce)").matches;
    track.scrollTo({ left: k * track.clientWidth, behavior: reduce ? "auto" : "smooth" });
    setLB(k);
  };
  const closeLB = () => {
    lbEl.hidden = true;
    track.replaceChildren();
    if (lbFrom && lbFrom.isConnected) lbFrom.focus({ preventScroll: true });
    lbFrom = null;
  };
  track.addEventListener("scroll", () => {
    if (lbEl.hidden || !track.clientWidth) return;
    const k = Math.round(track.scrollLeft / track.clientWidth);
    if (k !== lbAt && lbImgs[k]) setLB(k);
  }, { passive: true });
  // An image's set: the sheet's figures, or a row's list of images.
  const imagesFor = (el) => {
    const th = el.closest(".th[data-imgs]");
    if (th) { try { return JSON.parse(th.dataset.imgs); } catch (_) { return []; } }
    return $$(".fig button[data-lb] img", el.closest(".sheet") || document).map((i) => ({ src: i.getAttribute("src"), name: i.alt }));
  };

  // ---- clicks -------------------------------------------------------------------------------------
  let suppress = false; // a swipe just ended: its click isn't one
  // A drag that starts in the sheet (selecting text) and ends on the
  // backdrop clicks the backdrop: only a press that starts there closes.
  let downOn = null;
  document.addEventListener("pointerdown", (e) => {
    downOn = e.target;
    pointer = true;
    // A press on the list (a row included: a click opens it, or acts on
    // it without moving a highlight to the next one) ends keyboard selection.
    if (sel && scrim.hidden && nscrim.hidden && lbEl.hidden && !e.target.closest("#toast")) clearSel();
  }, true);
  let skipped = false; // a refresh waited for a menu to close
  const closeMenus = (except) => {
    if (skipped && !except && $$(".menu").some((x) => !x.hidden)) { skipped = false; setTimeout(refresh, 0); }
    $$(".menu").forEach((m) => {
      if (m === except) return;
      m.hidden = true;
      m.parentElement.querySelector("[aria-haspopup]")?.setAttribute("aria-expanded", "false");
    });
  };
  document.addEventListener("click", (e) => {
    if (suppress) { suppress = false; e.preventDefault(); return; }
    const t = e.target;
    let el;
    if (!t.closest(".menu, [aria-haspopup]")) closeMenus();
    if ((el = t.closest("[aria-haspopup]"))) {
      const m = el.parentElement.querySelector(".menu");
      if (m) {
        closeMenus(m);
        m.hidden = !m.hidden;
        el.setAttribute("aria-expanded", String(!m.hidden));
        if (m.hidden && skipped && !$$(".menu").some((x) => !x.hidden)) { skipped = false; refresh(); }
      }
      return;
    }
    // The viewer and the note sit above everything else.
    if (!lbEl.hidden) {
      if (t.closest(".lb-x")) return closeLB();
      if (t.closest(".lb-p")) return goLB(-1);
      if (t.closest(".lb-n")) return goLB(1);
      if (!t.closest("img, a")) closeLB();
      return;
    }
    if (!nscrim.hidden) {
      if (t.closest("[data-note-skip]")) sendNote("");
      else if (t === nscrim && downOn === nscrim) closeNote();
      return;
    }
    if ((el = t.closest("[data-lb]"))) { e.preventDefault(); return openLB(imagesFor(el), +el.dataset.lb.split(":").pop(), el); }
    if ((el = t.closest("#toast-u"))) return undoLast();
    if ((el = t.closest("#toast-k"))) { const k = keepId; hideToast(); return k && act(k, "stash"); }
    if ((el = t.closest("[data-help]"))) return toggleHelp();
    if (t.closest("[data-help-close]") || (t.classList.contains("help") && downOn === t)) { $(".help").hidden = true; return; }
    if ((el = t.closest("[data-refresh]"))) return refresh("asked");
    if ((el = t.closest("[data-code-copy]"))) return copyCode(el);
    if ((el = t.closest("[data-copy]"))) return copy(el.dataset.copy);
    if ((el = t.closest("[data-collect]"))) {
      fetch("/api/collect", { method: "POST", headers: { "X-Requested-With": "fetch" } }).then(() => toast("Collecting…"));
      return;
    }
    if ((el = t.closest("[data-edit-project]"))) {
      const f = $(".project-edit");
      if (f) { f.hidden = !f.hidden; if (!f.hidden) $("input", f).focus(); }
      return;
    }
    // Inside the sheet.
    if (t === scrim) return downOn === scrim && closeSheet();
    if ((el = t.closest("[data-back]")) && !solo) { e.preventDefault(); return closeSheet(); }
    if ((el = t.closest("[data-nav]"))) return nav(+el.dataset.nav);
    if ((el = t.closest("[data-reply-open]"))) return openReply();
    if (t.closest("[data-ask-agent]")) return askAgent();
    if ((el = t.closest("[data-ask-retry]"))) { const sh = sheetEl(); return sh && act(sh.dataset.id, "ask-retry", { to: el.dataset.askRetry }); }
    if (t.closest(".sheet.busy")) return;
    if ((el = t.closest("[data-reply-x]"))) return closeReply(el.closest("[data-reply]"));
    if ((el = t.closest(".doc-more"))) {
      const d = el.previousElementSibling, folded = d.classList.toggle("clamp");
      el.textContent = folded ? "Show the whole file" : "Show less";
      el.setAttribute("aria-expanded", String(!folded));
      return;
    }
    // Actions, on a row or in the dock.
    if ((el = t.closest("button[data-act], button[data-noise]"))) {
      e.preventDefault();
      const host = el.closest(".sheet");
      if (el.disabled || (host && !solo && host !== liveSheet())) return;
      const id = el.closest("[data-id]")?.dataset.id;
      if (el.hasAttribute("data-noise")) return noteItem(id);
      const extra = {};
      let words = null;
      if (el.dataset.option !== undefined) { extra.option = el.dataset.option; extra.label = $("span", el).textContent; }
      if (el.dataset.act === "snooze") extra.until = e.shiftKey ? "hour" : "tomorrow";
      // Words typed in the open reply box go along with an option, an
      // approval or a hand-off, never silently dropped.
      if (host && answers.includes(el.dataset.act)) {
        const f = $('[data-part="dk-answer"]', host), x = f && !f.hidden && $("textarea", f);
        if (x && x.value.trim()) words = x;
      }
      return act(id, el.dataset.act, extra, words);
    }
    // A progress line or a timeline entry opens its item over the page.
    if ((el = t.closest("[data-open]")) && !(e.metaKey || e.ctrlKey || e.shiftKey || e.button > 0)) {
      e.preventDefault();
      return openSheet(el.dataset.open);
    }
    // A row opens its item; a modified click on its title opens a tab.
    if ((el = t.closest(".row[data-id]")) && !t.closest("button, select, input, textarea, form")) {
      if (t.closest("a") && (e.metaKey || e.ctrlKey || e.shiftKey || e.button > 0)) return;
      e.preventDefault();
      return openSheet(el.dataset.id);
    }
  });
  const copy = async (text) => {
    try { await navigator.clipboard.writeText(text); toast("Copied"); }
    catch (_) { prompt("Copy this:", text); }
  };
  // A code block's button copies its text and shows a tick for a moment.
  const copyCode = async (b) => {
    const text = ($("pre", b.closest(".code"))?.textContent || "").replace(/\n$/, "");
    try { await navigator.clipboard.writeText(text); }
    catch (_) { return prompt("Copy this:", text); }
    const mark = (done) => {
      b.classList.toggle("done", done);
      $("use", b).setAttribute("href", done ? "#i-check" : "#i-copy");
      b.title = done ? "Copied" : "Copy";
      b.setAttribute("aria-label", b.title);
    };
    mark(true);
    clearTimeout(b.tick);
    b.tick = setTimeout(() => mark(false), 1500);
  };

  document.addEventListener("submit", (e) => {
    const f = e.target;
    if (f.id === "note") {
      e.preventDefault();
      return sendNote($("#note-ta").value.trim());
    }
    // The email reader's "Not worth it" asks why, then posts as it would.
    if (f.matches("[data-email-noise]")) {
      e.preventDefault();
      return openNote($(".rd-s")?.textContent, true, (note) => { f.elements.note.value = note; f.submit(); });
    }
    if (f.matches("[data-reply]")) {
      e.preventDefault();
      const x = $("textarea", f), id = f.closest("[data-id]").dataset.id;
      if (!x.value.trim()) { $("[data-reply-err]")?.removeAttribute("hidden"); return x.focus(); }
      if (pending.has(id)) return toast("Still sending something else: try again in a moment", { err: true });
      act(id, "answer", {}, x).then((ok) => { if (ok) justTyped(); });
    }
  });
  document.addEventListener("input", (e) => {
    if (e.target.matches(".dock form[data-part] textarea")) {
      typedFor.set(e.target, e.target.closest(".sheet").dataset.q);
      told.delete(e.target);
      putAway.delete(e.target);
      keepForm(e.target.form);
    }
    if (e.target.matches("[data-reply] textarea")) { $("[data-reply-err]")?.setAttribute("hidden", ""); grow(e.target); placeToast(); }
  });
  // Waiting folds stay as you left them.
  const folds = () => { try { return JSON.parse(ss.get("docket.wt") || "[]"); } catch (_) { return []; } };
  const applyFolds = (root = document) => { const open = folds(); $$("details[data-wt]", root).forEach((d) => { d.open = open.includes(d.dataset.wt); }); };
  document.addEventListener("toggle", (e) => {
    const d = e.target;
    if (!d.matches || !d.matches("details[data-wt]")) return;
    const open = new Set(folds());
    d.open ? open.add(d.dataset.wt) : open.delete(d.dataset.wt);
    ss.set("docket.wt", JSON.stringify([...open]));
    if (!d.open && sel && d.contains(rowOf(sel))) { sel = null; markSel(false); }
  }, true);

  // Moving an item: a pick with the mouse acts at once; from the keyboard
  // (where typing a letter changes a closed select), only Enter does.
  const reclassify = (s) => {
    let value = s.value;
    if (value === "__new") {
      value = (prompt("New project name (letters, digits, dashes):") || "").trim();
      if (!value) { s.value = [...s.options].find((o) => o.defaultSelected)?.value ?? s.value; return; }
    }
    act(s.closest("[data-id]").dataset.id, "reclassify", { [s.dataset.reclassify]: value });
  };
  document.addEventListener("pointerdown", (e) => { const s = e.target.closest("select[data-reclassify]"); if (s) s.dataset.pointer = "1"; });
  document.addEventListener("focusout", (e) => { if (e.target.matches && e.target.matches("select[data-reclassify]")) delete e.target.dataset.pointer; });
  document.addEventListener("change", (e) => {
    const s = e.target.closest("select[data-reclassify]");
    if (!s) return;
    if (s.dataset.pointer) { delete s.dataset.pointer; return reclassify(s); }
    toast("Press Enter to move it");
  });

  // ---- swipe a row (phone): right for done, left to dismiss ------------------------------
  let drag = null;
  document.addEventListener("pointerdown", (e) => {
    const r = e.target.closest(".row[data-id]");
    if (!r || !docket || e.pointerType === "mouse" || e.target.closest("button, a.thb") || !matchMedia("(max-width: 640px)").matches) return;
    drag = { r, rw: r.closest(".rw"), x: e.clientX, y: e.clientY, dx: 0, on: false, id: r.dataset.id, open: actionable(r.dataset.id) };
  });
  document.addEventListener("pointermove", (e) => {
    if (!drag) return;
    const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
    if (!drag.on) {
      if (Math.abs(dx) > 10 && Math.abs(dx) > Math.abs(dy) * 1.3) { drag.on = true; drag.r.setPointerCapture(e.pointerId); drag.r.style.transition = "none"; }
      else if (Math.abs(dy) > 10) { drag = null; return; } else return;
    }
    drag.dx = dx;
    drag.r.style.transform = `translateX(${dx}px)`;
    drag.rw.classList.toggle("sw-r", dx > 0 && drag.open);
    drag.rw.classList.toggle("sw-l", dx < 0);
  });
  const endDrag = () => {
    if (!drag) return;
    const d = drag;
    drag = null;
    if (!d.on) return;
    suppress = true;
    setTimeout(() => { suppress = false; }, 60);
    d.r.style.transition = "transform .2s";
    if (Math.abs(d.dx) > 96 && !pending.has(d.id) && (d.dx < 0 || d.open)) {
      d.r.style.transform = `translateX(${d.dx > 0 ? 110 : -110}%)`;
      setTimeout(() => act(d.id, d.dx > 0 && d.open ? "done" : "dismiss").then((ok) => { if (!ok) { d.r.style.transform = ""; d.rw.classList.remove("sw-r", "sw-l"); } }), 160);
    } else {
      d.r.style.transform = "";
      setTimeout(() => d.rw.classList.remove("sw-r", "sw-l"), 200);
    }
  };
  document.addEventListener("pointerup", endDrag);
  document.addEventListener("pointercancel", endDrag);

  // ---- keyboard ------------------------------------------------------------------------------
  const toggleHelp = () => { const h = $(".help"); h.hidden = !h.hidden; };
  let g = false;
  // A box can close under you as you type on (what you typed has just been
  // sent, say). Keys typed on aren't shortcuts: for a second, on the next
  // page too, and each key within half a second of the last starts that
  // again. Escape ends it at once.
  let typedAt = Date.now() - (+ss.get("docket.typed") || 0) < 5000 ? Date.now() : 0;
  ss.set("docket.typed", "");
  let keyAt = 0;
  const justTyped = () => { typedAt = Date.now(); ss.set("docket.typed", String(typedAt)); };
  window.docketTyped = justTyped;
  document.addEventListener("keydown", (e) => {
    pointer = false;
    const k = e.key, a = document.activeElement;
    const typing = /^(INPUT|TEXTAREA|SELECT)$/.test(a.tagName) || a.isContentEditable;
    const dictating = !!(window.docketDictate && window.docketDictate.isOpen());
    const types = k.length === 1 && !e.metaKey && !e.ctrlKey && !e.altKey, button = a.matches("a, button, summary");
    const gap = Date.now() - keyAt;
    if (types) keyAt = Date.now(); // (not Shift, on its way to ?)
    if (k === "Escape") { typedAt = 0; ss.set("docket.typed", ""); } // (on the next page too)
    else if (typing || dictating) typedAt = Date.now();
    else if (types && !(k === " " && button)) {
      if (Date.now() - typedAt < 1000) {
        if (gap < 500) typedAt = Date.now(); // still typing (not a shortcut, pressed again because it did nothing)
        return e.preventDefault();
      }
      ss.set("docket.typed", ""); // a shortcut: you've stopped typing
    }
    if (dictating) return; // the capture sheet has the keys
    if (e.metaKey || e.ctrlKey || e.altKey) {
      // Cmd/Ctrl+Enter sends what you're writing.
      if (k === "Enter" && a.tagName === "TEXTAREA") { e.preventDefault(); a.form?.requestSubmit(); }
      return;
    }
    if (!nscrim.hidden) {
      if (k === "Escape") { e.preventDefault(); closeNote(); }
      else if (k === "Enter" && !e.shiftKey && !e.isComposing && a.id === "note-ta") { e.preventDefault(); $("#note").requestSubmit(); }
      return;
    }
    if (!lbEl.hidden) {
      if (k === "ArrowRight") goLB(1); else if (k === "ArrowLeft") goLB(-1); else if (k === "Escape") closeLB(); else return;
      return e.preventDefault();
    }
    if (!$(".help").hidden) { if (k === "Escape" || k === "?") { e.preventDefault(); toggleHelp(); } return; }
    if (k === "Escape" && $$(".menu").some((m) => !m.hidden)) return closeMenus();
    if (typing) {
      if (k === "Escape") { e.preventDefault(); if (a.closest("[data-reply]")) closeReply(a.closest("[data-reply]")); else a.blur(); }
      // Enter sends a reply; Shift+Enter is a new line.
      else if (k === "Enter" && !e.shiftKey && !e.isComposing && a.closest("[data-reply]")) { e.preventDefault(); a.form.requestSubmit(); }
      // Enter on a project or urgency select moves the item.
      else if (a.matches("select[data-reclassify]")) { delete a.dataset.pointer; if (k === "Enter") { e.preventDefault(); reclassify(a); } }
      return;
    }
    // A focused link or button keeps its own Enter and Space.
    if ((k === "Enter" || k === " ") && button) return;
    if (g) {
      g = false;
      const to = { d: "/", q: "/", t: "/stash", p: "/timeline", i: "/ideas", l: "/leads", e: "/evidence", b: "/brain", h: "/health", s: "/search" }[k];
      if (to) location.href = to;
      return;
    }
    if (k === "g") { g = true; setTimeout(() => (g = false), 800); return; }
    if (k === "?") return toggleHelp();
    if (k === "/") { e.preventDefault(); const q = $("#q"); return q ? q.focus() : (location.href = "/search"); }
    if (k === "u") { e.preventDefault(); return undoLast(); }
    if (k === "n" && window.docketDictate && !sheetEl()) { e.preventDefault(); return window.docketDictate.open(); }
    if (sheetEl()) {
      const sh = solo ? sheetEl() : liveSheet(), id = openId;
      if (k === "Escape") { e.preventDefault(); return solo ? $("[data-back]", sheetEl()).click() : closeSheet(); }
      // j and k move between items; the arrows scroll what you're reading.
      if (k === "j" || k === "k") { if (!solo) { e.preventDefault(); nav(k === "j" ? 1 : -1); } return; }
      if (!sh) return; // still loading: nothing to act on yet
      const dock = $(".dock", sh);
      const press = (sel) => { const b = $(sel, dock); if (b && !b.disabled) { b.click(); return true; } return false; };
      if (/^[1-9]$/.test(k)) { if (press(`.dk-a [data-key="${k}"]`)) e.preventDefault(); return; }
      if (k === "r") { e.preventDefault(); return openReply(); }
      if (k === "a") { e.preventDefault(); return askAgent(); }
      if (k === "o" && sh.dataset.session) return window.open(sh.dataset.session, "_blank", "noopener");
      if (k === "w") { if (press("[data-noise]")) e.preventDefault(); return; }
      if (k === "s" || k === "S") {
        const b = $('[data-act="snooze"]', dock);
        if (b && !b.disabled) { e.preventDefault(); act(id, "snooze", { until: k === "S" ? "hour" : "tomorrow" }); }
        return;
      }
      const map = { d: "done", x: "dismiss", t: "stash", h: "handoff" };
      if (map[k] && press(`[data-act="${map[k]}"]`)) e.preventDefault();
      return;
    }
    // The list.
    if (k === "[" || k === "]") {
      const ls = $$(".side .sl");
      if (!ls.length) return;
      let i = ls.findIndex((l) => l.classList.contains("on"));
      i = k === "]" ? (i + 1) % ls.length : (i <= 0 ? ls.length - 1 : i - 1);
      location.href = ls[i].href;
      return;
    }
    const order = rowIds();
    if (k === "j" || k === "ArrowDown" || k === "k" || k === "ArrowUp") {
      if (!order.length) return;
      e.preventDefault();
      if (sel === null && order.includes(resume)) { sel = resume; resume = null; return markSel(true); } // where you were
      const i = order.indexOf(sel), down = k === "j" || k === "ArrowDown";
      sel = order[i < 0 ? (down ? 0 : order.length - 1) : Math.max(0, Math.min(order.length - 1, i + (down ? 1 : -1)))];
      return markSel(true);
    }
    // Nothing selected, or the selected row is gone or on its way out: do
    // nothing rather than act on something else.
    const r = rowOf(sel);
    if (!r || !order.includes(sel) || pending.has(sel)) return;
    if (k === "Enter") { e.preventDefault(); return openSheet(sel); }
    if (k === "o" && r.dataset.session) return window.open(r.dataset.session, "_blank", "noopener");
    const qa = (s) => $(`.qa ${s}`, r);
    if (k === "w" && qa("[data-noise]")) { e.preventDefault(); return noteItem(sel); }
    const map = { d: "done", x: "dismiss", h: "handoff" };
    if (map[k] && qa(`[data-act="${map[k]}"]`)) { e.preventDefault(); return act(sel, map[k]); }
    if (k === "t" && !r.hasAttribute("data-nostash") && (qa('[data-act="stash"]') || actionable(sel) || r.classList.contains("is-wait"))) { e.preventDefault(); return act(sel, "stash"); }
    if ((k === "s" || k === "S") && actionable(sel)) { e.preventDefault(); return act(sel, "snooze", { until: k === "S" ? "hour" : "tomorrow" }); }
  });

  // ---- refresh in place --------------------------------------------------------------------------
  // Swap in a fresh copy of the list instead of reloading: scroll, the
  // selection, the folds and an open item all stay put. Never while you're
  // typing in the list or editing the project; the pill offers it instead.
  let v0 = document.body.dataset.version;
  // An Ideas card you've changed and not sent is never redrawn under you
  // (focus or not: pressing its Send moves focus away).
  const dirtyCard = () => $$("form[data-ia] textarea").some((x) => x.value !== x.defaultValue);
  const busyList = () => {
    const a = document.activeElement;
    if (a.id === "q" && a.value === a.defaultValue) return !!$(".project-edit:not([hidden])");
    if (window.docketDictate && window.docketDictate.isOpen()) return true;
    // Don't cut off a recording you're listening to.
    if (a.tagName === "AUDIO" || [...document.querySelectorAll("audio")].some((x) => !x.paused)) return true;
    return (/^(INPUT|TEXTAREA|SELECT)$/.test(a.tagName) && !a.closest("#scrim, #nscrim")) || !!$(".project-edit:not([hidden])");
  };
  // againForce: how a refresh asked for while one runs wants it ("asked":
  // your own press of Refresh), so the next pass, or a pass held back now,
  // honours it.
  let refreshing = false, again = false, againForce = false;
  async function refresh(force = false) {
    if (solo) return;
    if (refreshing) { again = true; if (force && againForce !== "asked") againForce = force; return; }
    refreshing = true;
    try {
      do {
        again = false;
        if (againForce) { force = againForce; againForce = false; }
        const res = await fetch(listURL, { signal: timeout(10000) });
        if (!res.ok) throw new Error(String(res.status));
        const doc = new DOMParser().parseFromString(await res.text(), "text/html");
        if (!force && $$(".menu").some((m) => !m.hidden)) { skipped = true; break; } // runs when the menu closes
        if (dirtyCard()) { // (a forced one too: your own press is told why)
          showPill(true);
          if (force === "asked" || againForce === "asked") { againForce = false; toast("A card you changed isn't sent yet: send it, or put it back as it was, and the page catches up. (Reloading drops your change.)", { err: true }); }
          break;
        }
        if (!force && busyList()) { showPill(true); break; }
        const where = [".body", "main#main"].find((s) => $(s) && $(s, doc));
        if (!where) break;
        const side = $(".side"), sideAt = side && [side.scrollLeft, side.scrollTop];
        const q0 = document.activeElement && document.activeElement.id === "q" ? document.activeElement : null;
        const caret = q0 && [q0.selectionStart, q0.selectionEnd, q0.selectionDirection, q0.scrollLeft];
        // Folds open as you left them before the swap: measured closed for a
        // moment, a page that only scrolls with a fold open would jump to the top.
        applyFolds(doc);
        const y = window.scrollY;
        $(where).replaceWith($(where, doc));
        if (window.scrollY !== y) window.scrollTo(0, y);
        $("header.bar").replaceWith($("header.bar", doc));
        document.title = openId ? document.title : doc.title;
        v0 = document.body.dataset.version = doc.body.dataset.version;
        if ($(".side") && sideAt) [$(".side").scrollLeft, $(".side").scrollTop] = sideAt;
        applyFolds();
        observeDigest();
        const q1 = q0 && $("#q");
        if (q1) {
          q1.focus({ preventScroll: true });
          try { q1.setSelectionRange(caret[0], caret[1], caret[2]); q1.scrollLeft = caret[3]; } catch (_) {}
        }
        // Pending actions keep their rows faded until they settle.
        pending.forEach((id) => $(`.rw[data-id="${escId(id)}"]`)?.classList.add("leaving"));
        if (sel && !pending.has(sel) && !rowIds().includes(sel)) sel = null;
        markSel(false);
        if (openId) { const sh = sheetEl(); if (sh) setupSheet(sh); }
        showPill(false);
        force = false;
      } while (again);
    } catch (_) {
      // Server unreachable or mid-restart: the pill offers a reload, and the
      // next check tries again.
      showPill(true);
    } finally {
      refreshing = false;
    }
  }
  setInterval(async () => {
    if (document.hidden || refreshing || solo) return;
    try {
      const { v } = await (await fetch("/api/version", { signal: timeout(8000) })).json();
      if (v !== v0) refresh();
    } catch (_) {}
  }, 5000);
  addEventListener("pageshow", (e) => {
    if (!e.persisted) return;
    // Restored from the back-forward cache: it may be stale, and an item
    // page must take actions again.
    pending.clear();
    if (!solo) refresh(true);
  });

  // For the capture sheet (dictate.js).
  window.docketToast = toast;
  window.docketRefresh = () => refresh(true);

  // ---- email ------------------------------------------------------------------------------------
  // The digest: a line counts as seen once it has been on screen for a
  // moment, and seen lines fold into "Earlier" when the next check brings
  // new ones. Its buttons, Check now and Mark all read act in place.
  const seenQ = new Set(), seenTimers = new Map();
  let seenFlush = null;
  const flushSeen = () => {
    seenFlush = null;
    if (!seenQ.size) return;
    const body = new URLSearchParams();
    seenQ.forEach((id) => body.append("id", id));
    seenQ.clear();
    fetch("/email/seen", { method: "POST", body, headers: { "X-Requested-With": "fetch" } }).catch(() => {});
  };
  const seenObs = "IntersectionObserver" in window ? new IntersectionObserver((entries) => {
    for (const e of entries) {
      const id = e.target.dataset.thread;
      if (e.isIntersecting && !document.hidden) {
        if (!seenTimers.has(id)) seenTimers.set(id, setTimeout(() => {
          seenTimers.delete(id);
          seenObs.unobserve(e.target);
          seenQ.add(id);
          if (!seenFlush) seenFlush = setTimeout(flushSeen, 1500);
        }, 1200));
      } else if (seenTimers.has(id)) { clearTimeout(seenTimers.get(id)); seenTimers.delete(id); }
    }
  }, { threshold: 0.6 }) : null;
  const observeDigest = () => { if (seenObs && docket) $$(".esec .dg[data-thread]").forEach((li) => seenObs.observe(li)); };
  addEventListener("pagehide", flushSeen);
  const digestAct = async (b, note = "") => {
    if (b.disabled) return;
    b.disabled = true;
    let url, msg;
    const li = b.closest("[data-thread]");
    if (b.hasAttribute("data-email-check")) { url = "/email/check"; msg = "Checking your mail. New email appears here in a minute or two."; }
    else if (b.hasAttribute("data-email-readall")) {
      url = "/email/read-all?" + new URLSearchParams($$(".esec.dig .dg[data-thread]").map((x) => ["id", x.dataset.thread])).toString();
      msg = "Marked all read";
    }
    else {
      const a = b.dataset.emailAct;
      url = `/email/${encodeURIComponent(li.dataset.thread)}/${a}`;
      msg = { read: "Read", reply: "Moved to Email · needs you", noise: note ? "Off the digest. Triage reads your note from now on." : "Off the digest. Triage learns from it.", digest: "On the digest" }[a] || "Done";
      li.classList.add("leaving");
    }
    try {
      const res = await fetch(url, { method: "POST", body: new URLSearchParams(note ? { note } : {}), headers: { "X-Requested-With": "fetch" }, signal: timeout(15000) });
      if (!res.ok) throw new Error(String(res.status));
      toast(msg);
    } catch (_) {
      toast("That didn't work. Try again.", { err: true });
      if (li) li.classList.remove("leaving");
    }
    b.disabled = false;
    refresh(true);
  };
  document.addEventListener("click", (e) => {
    const b = e.target.closest("[data-email-act], [data-email-check], [data-email-readall]");
    if (!b) return;
    e.preventDefault();
    e.stopPropagation();
    if (b.disabled || !nscrim.hidden) return; // the note is open: it has the page
    // "Not worth it" asks why first.
    if (b.dataset.emailAct === "noise") return openNote($(".dg-t", b.closest("[data-thread]"))?.textContent, true, (note) => digestAct(b, note));
    digestAct(b);
  }, true);

  // An email reply's dock and draft. Every button posts to /email/{thread}/…
  // and then reloads the open item, so it shows what the server now holds.
  const emailPost = async (thread, action, fields = {}) => {
    const body = new URLSearchParams(fields);
    const res = await fetch(`/email/${encodeURIComponent(thread)}/${action}`, { method: "POST", body, headers: { "X-Requested-With": "fetch" }, signal: timeout(150000) });
    const j = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(j.error || `failed (${res.status})`);
    return j;
  };
  const reloadSheet = async () => {
    if (solo) {
      // An item's own page: swap in a fresh sheet, so a toast (and its
      // Undo) stays on screen.
      try {
        const res = await fetch(location.href, { signal: timeout(15000) });
        const sh = res.ok && $(".sheet", new DOMParser().parseFromString(await res.text(), "text/html"));
        const cur = $(".sheet");
        if (sh && cur) { cur.replaceWith(sh); setupSheet(sh); return; }
      } catch (_) {}
      location.reload();
      return;
    }
    if (openId) openSheet(openId, "none");
    refresh(true);
  };
  const draftOf = (el) => { const sh = el.closest(".sheet") || document; return $("[data-email-draft]", sh); };
  const threadOf = (el) => { const d = draftOf(el); if (d) return d.dataset.thread; const p = $("[data-thread]", el.closest(".sheet") || document); return p && p.dataset.thread; };
  document.addEventListener("click", async (e) => {
    const b = e.target.closest("[data-email-do], [data-email-undo], [data-email-revise-open], [data-email-revise-x], [data-email-edit-open], [data-email-edit-cancel]");
    if (!b) return;
    e.preventDefault();
    e.stopPropagation();
    const sh = b.closest(".sheet") || document;
    const d = draftOf(b);
    if (b.hasAttribute("data-email-revise-open")) { const f = $("[data-email-revise]", sh); if (f) { f.hidden = false; $("textarea", f).focus(); keepForm(f); } return; }
    if (b.hasAttribute("data-email-revise-x")) { const f = $("[data-email-revise]", sh); if (f) { f.hidden = true; keepForm(f); } return; }
    if (b.hasAttribute("data-email-edit-open") || b.hasAttribute("data-email-edit-cancel")) {
      const f = d && $("[data-email-edit]", d), view = d && $(":scope > .dr-b", d);
      if (!f) return;
      const opening = b.hasAttribute("data-email-edit-open");
      if (opening) { const ed = $(".dr-ed", f); ed.innerHTML = ed.dataset.html; }
      f.hidden = !opening;
      if (view) view.hidden = opening;
      // While you edit, Send would send the saved version, not your text.
      // Cancel puts each button back as it was.
      $$("[data-email-do], [data-email-edit-open], [data-email-revise-open]", sh).forEach((x) => {
        if (x.dataset.emailDo === "redraft" || x.dataset.emailDo === "retry") return;
        if (opening) { x.dataset.was = x.disabled ? "off" : "on"; x.disabled = true; } else { x.disabled = x.dataset.was === "off"; delete x.dataset.was; }
      });
      if (opening) $(".dr-ed", f).focus();
      return;
    }
    const thread = threadOf(b);
    if (!thread || b.disabled) return;
    b.disabled = true;
    try {
      if (b.hasAttribute("data-email-undo")) {
        await emailPost(thread, "undo-send", { outbox: b.dataset.emailUndo });
        toast("Not sent");
      } else {
        const a = b.dataset.emailDo;
        const v = (d && d.dataset.version) || "";
        // The draft changed just as you pressed: look at it first. (The
        // server also refuses any version but the latest.)
        if (b.dataset.version && b.dataset.version !== v) throw new Error("The draft just changed: look it over, then try again");
        const j = await emailPost(thread, a, { version: v });
        if (a === "send" || a === "holding") {
          const secs = Math.round((j.hold_ms || 30000) / 1000);
          toast(`${a === "holding" ? "Holding reply" : "Reply"} goes out in ${secs} s`, {
            ms: j.hold_ms || 30000,
            onUndo: async () => { try { await emailPost(thread, "undo-send", { outbox: j.outbox }); toast("Not sent"); } catch (err) { toast(err.message, { err: true }); } reloadSheet(); },
          });
        } else if (a === "save-draft") toast("Saved to your drafts");
        else if (a === "redraft") toast("Writing a new draft");
        else if (a === "retry") toast("Trying again");
      }
    } catch (err) { toast(err.message, { err: true }); }
    b.disabled = false;
    reloadSheet();
  }, true);
  document.addEventListener("submit", async (e) => {
    const f = e.target.closest("[data-email-revise], [data-email-edit]");
    if (!f) return;
    e.preventDefault();
    e.stopPropagation();
    const thread = threadOf(f), d = draftOf(f);
    if (!thread) return;
    const btn = $("button[type=submit]", f), id = f.closest(".sheet")?.dataset.id; // (by the time it's sent, f may be gone)
    if (btn) btn.disabled = true;
    try {
      if (f.hasAttribute("data-email-revise")) {
        const x = $("textarea", f), text = x.value.trim();
        if (!text) { toast("Say what should change", { err: true }); return; }
        await emailPost(thread, "revise", { text, version: (d && d.dataset.version) || "" });
        forgetWords(id, x, text);
        justTyped();
        toast("Asked for the changes. The new version appears here.");
      } else {
        await emailPost(thread, "edit", { version: d.dataset.version, seen: d.dataset.seen, html: $(".dr-ed", f).innerHTML, to: f.to.value, cc: f.cc.value });
        toast("Saved your edit");
      }
      reloadSheet();
    } catch (err) {
      toast(err.message, { err: true });
      if (f.hasAttribute("data-email-revise")) updateSheet(); // the draft may have changed; your words stay
    } finally { if (btn) btn.disabled = false; }
  }, true);
  // The Undo countdown. Once it ends (and while a draft is being written)
  // the sheet updates itself, below.
  setInterval(() => {
    const sh = shown(), left = sh && !document.hidden && $("[data-email-pending] [data-left]", sh);
    if (!left || left.textContent === "0") return;
    left.textContent = Math.max(0, +left.textContent - 1);
    if (left.textContent === "0") setTimeout(() => { updateSheet(); refresh(); }, 1500);
  }, 1000);

  // The open item updates itself: when it or its conversation changes (a
  // question moves along, or an answer arrives), while a file is copied over
  // or a draft is written or sent, and, on an email alert, when a check
  // starts or finishes. (data-v marks what's waiting for a new version of
  // the docket, data-live what's waiting for a check.) It's fetched in the
  // background (nothing freezes meanwhile, so no click or key press goes
  // anywhere else). Then each piece of it that changed is swapped, in the
  // sheet and in the dock, and the rest isn't touched. A piece you're using
  // waits until you're done. So do the dock's buttons while anything above
  // them waits, so they never get ahead of what you're reading.
  const editable = (a) => a.isContentEditable || /^(SELECT|INPUT|TEXTAREA)$/.test(a.tagName);
  const inUse = (p) => {
    const a = document.activeElement, sel = getSelection();
    return (p.contains(a) && editable(a)) ||
      [p, ...$$("form", p)].some((f) => f.matches("form:not([hidden])") && (f.matches("[data-email-edit], [data-email-revise]") || $$("textarea", f).some((x) => x.value.trim() && !putAway.has(x)))) ||
      $$("video", p).some((v) => !v.paused) ||
      // Text you're selecting, except in a status line.
      (!(showing && showing.contains(p)) && !p.hasAttribute("data-live") && !!sel && !sel.isCollapsed && [...Array(sel.rangeCount).keys()].some((k) => sel.getRangeAt(k).intersectsNode(p)));
  };
  // An answer was refused because the item changed. Its sheet shows that at
  // once: not held by the pointer that pressed, or by text you've selected.
  // Until it has, and for 2 seconds after, it takes no answer: a double
  // press isn't a second look, and a button may be another one by now. If
  // that update fails, the next answer's refused again, and those 2 seconds
  // start when a later update shows the change.
  let showing = null;
  const toShow = new WeakSet(), shownAt = new WeakMap();
  const justChanged = (sh) => showing === sh || performance.now() - (shownAt.get(sh) ?? -Infinity) < 2000;
  const showChange = async (sh) => {
    showing = sh;
    toShow.add(sh);
    await updateSheet();
    if (showing === sh) showing = null;
  };
  // Buttons don't change under a pointer that's on its way to them, under
  // something open over them, or (they're turned off) while you edit a reply.
  let aimed = -Infinity;
  const aim = (e) => { if (e.target.closest?.(".dock")) aimed = performance.now(); };
  addEventListener("pointermove", aim, { passive: true });
  addEventListener("pointerdown", aim, { passive: true });
  const buttonsWait = (sh) => (showing !== sh && performance.now() - aimed < 3000) || !nscrim.hidden || !lbEl.hidden ||
    !!(window.docketDictate && window.docketDictate.isOpen()) || !!$("[data-email-edit]:not([hidden])", sh);
  const shown = () => (solo ? $(".sheet") : liveSheet());
  const scroller = (sh) => (solo ? document.scrollingElement : sheetScroller(sh));
  const pieces = (box) => [...box.children].filter((p) => p.dataset.part);
  const controls = "a[href], button, summary";
  const swapPart = (o, n) => {
    const i = $$(controls, o).indexOf(document.activeElement), was = i >= 0 ? document.activeElement.outerHTML : "";
    const open = $$("details", o).map((d) => d.open);
    if (o.matches("details")) n.open = o.open;
    o.replaceWith(n);
    $$("details", n).forEach((d, k) => { if (open[k]) d.open = true; });
    // Focus stays on the same link or button, if it's still there.
    if (i >= 0) { const c = $$(controls, n); (c[i]?.outerHTML === was ? c[i] : c.find((x) => x.outerHTML === was))?.focus({ preventScroll: true }); }
  };
  // Puts box's pieces in this order by moving the ones you aren't using
  // around those you are. It returns the ones in use, if that isn't enough.
  const arrange = (box, order) => {
    const follows = (p) => { let x = p ? p.nextElementSibling : box.firstElementChild; while (x && !x.dataset.part) x = x.nextElementSibling; return x; };
    const fixed = order.filter((p) => p.parentNode === box && inUse(p));
    // Between two of them, nothing comes or goes (they can be one selection):
    // if it would have to, all of this waits.
    const span = (list) => { const at = fixed.map((p) => list.indexOf(p)); return list.slice(Math.min(...at), Math.max(...at) + 1); };
    if (fixed.length > 1) {
      const is = span(pieces(box)), would = span(order);
      if (is.length !== would.length || is.some((p, i) => p !== would[i])) return fixed;
    }
    let prev = null;
    for (const p of order) {
      if (!fixed.includes(p) && follows(prev) !== p) {
        if (prev) prev.after(p);
        else if (follows(null)) follows(null).before(p);
        else box.append(p);
      }
      prev = p;
    }
    return pieces(box).every((p, i) => p === order[i]) ? [] : fixed;
  };
  // Makes box's pieces the same as next's, except those in use (returned)
  // and those skip leaves for later. A piece that says which one it goes
  // with (data-with) waits when that does. swapped hears about each swap.
  // rank, if there is one, says where each kind of piece goes, whatever is
  // waiting beside it.
  const syncParts = (box, next, { skip = () => false, swapped = () => {}, rank = null } = {}) => {
    const before = pieces(box), old = new Map(before.map((p) => [p.dataset.part, p]));
    const news = pieces(next), order = [], waiting = [];
    const using = new Set(news.map((n) => [n, old.get(n.dataset.part)]).filter(([n, o]) => o && sent.get(o) !== n.outerHTML && inUse(o)).map(([n]) => n.dataset.part));
    let changed = false;
    for (const n of news) {
      const html = n.outerHTML, name = n.dataset.part, o = old.get(name);
      old.delete(name);
      if (o && sent.get(o) === html) order.push(o);
      else if (using.has(name)) { waiting.push(o); order.push(o); }
      else if (skip(n) || using.has(n.dataset.with)) { if (o) order.push(o); }
      else {
        sent.set(n, html);
        if (o) { swapPart(o, n); swapped(o, n); }
        order.push(n);
        changed = true;
      }
    }
    for (const o of old.values()) { // gone from next
      const left = skip(o), used = !left && inUse(o);
      if (used) waiting.push(o);
      if (!left && !used) { swapped(o, null); o.remove(); changed = true; continue; }
      // It stays after whatever it came after.
      const at = before.slice(0, before.indexOf(o)).reverse().map((p) => order.findIndex((q) => q.dataset.part === p.dataset.part)).find((k) => k >= 0);
      order.splice((at ?? -1) + 1, 0, o);
    }
    if (rank) order.sort((p, q) => rank(p) - rank(q));
    waiting.push(...arrange(box, order).filter((p) => !waiting.includes(p)));
    return { waiting, changed };
  };
  // For each sheet with something waiting: whether it can go ahead now.
  const ready = new WeakMap();
  const notBefore = new WeakMap(), failures = new WeakMap(); // after failed updates: when to look again, and how many
  // For each sheet, what the polls compare with: how things stood when it
  // was last fetched, which a piece that's waiting doesn't show yet.
  const stamps = new WeakMap();
  const stampsIn = (sh) => ({ item: sh.dataset.stamp || "", v: $("[data-v]", sh)?.dataset.v, check: $("[data-live]", sh)?.dataset.live });
  // What it asks, as the server sent it. data-q says which that is, so it
  // changes once all of it has. With only some of it changed, what's on
  // screen is a mix that nobody asked: words typed then are for no question.
  const asksIn = (sh) => ["title", "recommends", "body", "dk-options"].map((name) => {
    const p = $(`[data-part="${name}"]`, sh);
    return p ? sent.get(p) || p.outerHTML : "";
  }).join("\n");
  // One update at a time. A call while one runs gets the next one, which
  // it shares with any others.
  let running = null, queued = null;
  const updateSheet = () => {
    if (running) return queued || (queued = running.then(() => { queued = null; return updateSheet(); }));
    running = updateOnce().catch(() => {}).then(() => { running = null; });
    return running;
  };
  const updateOnce = async () => {
    const sh = shown();
    if (!sh) return;
    let next = null, gone = false;
    try {
      const res = await fetch(`/item/${encodeURIComponent(sh.dataset.id)}`, { signal: timeout(15000) });
      gone = res.status === 404;
      next = res.ok && $(".sheet", new DOMParser().parseFromString(await res.text(), "text/html"));
    } catch (_) {}
    if (shown() !== sh) return; // another item, or none, meanwhile
    if (!next) { // again soon, then less often, and not often if it says there's no such item
      const n = failures.get(sh) || 0;
      failures.set(sh, n + 1);
      notBefore.set(sh, performance.now() + (gone ? 60000 : Math.min(60000, 5000 * 2 ** n)));
      ready.set(sh, () => true);
      return;
    }
    failures.delete(sh);
    notBefore.delete(sh);
    stamps.set(sh, stampsIn(next));
    const asked = asksIn(sh), asks = asksIn(next);
    const box = scroller(sh), inner = $(".sh-in", sh), focus = sh.contains(document.activeElement) ? document.activeElement : null;
    // What you're reading stays where it is on the screen, unless you're at
    // the top: the first piece with a good part of it below the sheet's
    // header (more could be added to the end of one that's almost gone).
    const top = Math.max(0, $(".sh-h", sh).getBoundingClientRect().bottom);
    let mark = box.scrollTop > 0 && pieces(inner).find((p) => p.getBoundingClientRect().bottom > top + 80);
    const was = mark && mark.getBoundingClientRect().top;
    const body = syncParts(inner, $(".sh-in", next), { swapped: (o, n) => { if (o === mark) mark = n; } });
    if (mark) box.scrollTop += mark.getBoundingClientRect().top - was;
    let late = false;
    const wait = body.waiting.length > 0 || buttonsWait(sh);
    const bar = $(".dock", sh);
    const dock = syncParts(bar, $(".dock", next), {
      rank: (p) => ["form", ".err", ".dk-a", ".dk-c"].findIndex((x) => p.matches(x)),
      skip: (p) => wait && p.matches(".dk-a, .dk-c") && (late = true),
    });
    if (asksIn(sh) === asks) {
      sh.dataset.q = next.dataset.q;
      if (toShow.delete(sh)) shownAt.set(sh, performance.now());
    } else if (asksIn(sh) !== asked) sh.dataset.q = "mixed";
    for (const k of ["aria-label", "data-session", "data-nostash", "data-targets"]) { // (targets: who can take a question)
      if (next.hasAttribute(k)) sh.setAttribute(k, next.getAttribute(k));
      else sh.removeAttribute(k);
    }
    const askBtn = $(".sh-h .askb", sh), canAsk = $(".sh-h .askb", next);
    if (askBtn && !canAsk) askBtn.remove();
    else if (canAsk && !askBtn) $(".sh-h", sh).append(canAsk);
    const waiting = [...body.waiting, ...dock.waiting];
    if (waiting.length || late) ready.set(sh, () => waiting.some((p) => !p.isConnected || !inUse(p)) || (late && !body.waiting.length && !buttonsWait(sh)));
    else ready.delete(sh);
    if (body.changed || dock.changed) setupSheet(sh);
    else seeTalk(sh);
    if (focus && !sh.contains(document.activeElement)) {
      if (focus.isConnected) focus.focus({ preventScroll: true }); // its piece was moved
      else if (!solo) $(".sh-b", sh).focus({ preventScroll: true });
    }
  };
  let ticks = 0;
  setInterval(async () => {
    const sh = shown();
    if (!sh || document.hidden || running || performance.now() < (notBefore.get(sh) || 0)) return;
    if (ready.get(sh)?.() || (++ticks % 4 === 0 && $("[data-copying]", sh))) return updateSheet();
    const last = stamps.get(sh) || stampsIn(sh);
    try {
      const { v, check, item } = await (await fetch(`/api/version?item=${encodeURIComponent(sh.dataset.id)}`, { signal: timeout(8000) })).json();
      if (!running && shown() === sh && (item !== last.item || (last.v && v !== last.v) || (last.check && check !== last.check))) await updateSheet();
    } catch (_) {}
  }, 5000);

  // ---- start --------------------------------------------------------------------------------------
  observeDigest();
  applyFolds();
  if (solo) { const sh = $(".sheet"); if (sh) setupSheet(sh); }
  // The toast an action on the last page left for this one.
  try {
    const c = JSON.parse(ss.get("docket.toast") || "null");
    ss.set("docket.toast", "");
    if (c && Date.now() - c.at < 5000) {
      const [u, d] = (c.undo || "").split(" ");
      // A held action's Undo window began on the last page: offer only what's left of it.
      const left = c.ms ? c.at + c.ms - Date.now() : 0;
      if (u && (!c.ms || left > 500)) toast(c.msg, { undo: u, decision: d || "", ms: c.ms ? left : 0 });
      else toast(c.msg);
    }
  } catch (_) {}
})();
