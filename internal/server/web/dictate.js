// docket: dictate (or type) an idea. The page records 16 kHz mono 16-bit PCM
// and uploads it in 3-second chunks while you talk. Every chunk waits in
// IndexedDB until the server has it, so a reload, a locked screen or a dead
// signal never loses what you said: whatever is left is sent on the next load.
(() => {
  const $ = (s, el = document) => el.querySelector(s);
  const $$ = (s, el = document) => [...el.querySelectorAll(s)];
  const scrim = $("#dscrim"), form = $("#dsheet");
  if (!scrim || !form) return;
  const timeout = (ms) => (AbortSignal.timeout ? AbortSignal.timeout(ms) : undefined);
  const ls = {
    get: (k) => { try { return localStorage.getItem(k); } catch (_) { return null; } },
    set: (k, v) => { try { localStorage.setItem(k, v); return true; } catch (_) { return false; } },
  };
  const ver = (() => { try { return new URL(document.currentScript.src).searchParams.get("v") || ""; } catch (_) { return ""; } })();
  const toast = (m, o) => (window.docketToast ? window.docketToast(m, o) : console.log(m));
  const refresh = () => window.docketRefresh && window.docketRefresh();
  const recBtn = $("#ds-rec"), msg = $("#ds-msg"), timeEl = $("#ds-time"), bars = $$("#ds-lv i");
  const qBox = $("#ds-q"), toSel = $("#ds-to");
  let opening = 0; // counts openings and closings of the sheet
  // Each opening of the pop-up has its own state (sh): what it's starting,
  // recording, stopping or checking. A recording belongs to the opening it
  // started in, and what happens to it is decided there, whatever is open by
  // the time its microphone, storage or upload answers.
  //   starting: a start whose microphone is still opening (a token)
  //   r: its recording, from the moment the microphone is on until it's
  //      stopped for good (r.stopped once its microphone is off; paused: the
  //      locked screen stopped it, to keep going or send)
  //   stopping: it's being stopped for good
  //   review: a dictation whose words come back to be checked; waiting: for them
  let sh = null;
  const newSheet = () => ({ starting: null, r: null, paused: false, stopping: false, review: null, waiting: false, came: "", up: null, left: null });
  let q = null; // asking an agent about an item ({id, title, targets}), or null for a new idea
  // stored: a small map kept in this browser's storage (in memory where there
  // is none, or it's full), read and written whole on each change, so other
  // tabs' entries stay and what they've done is seen.
  const stored = (key) => {
    let mem = {}, kept = true;
    const read = () => {
      const v = kept ? ls.get(key) : null;
      if (v === null) return { ...mem };
      try { const o = JSON.parse(v); return o && typeof o === "object" ? o : {}; } catch (_) { return {}; }
    };
    const write = (o) => { mem = o; kept = ls.set(key, JSON.stringify(o)); };
    return {
      get: (k) => read()[k],
      has: (k) => read()[k] !== undefined,
      set: (k, v) => { const o = read(); if (v === "" || v == null) delete o[k]; else o[k] = v; write(o); },
      delete: (k) => { const o = read(); delete o[k]; write(o); },
    };
  };
  const drafts = stored("docket-drafts"); // typed questions not sent yet, by item (kept across reloads)
  // What the box held when it last matched the item's draft: a box you
  // haven't changed doesn't write it (another tab may have, since).
  let boxWas = null;
  const keepDraft = () => { if (q) { drafts.set(q.id, text.value); boxWas = text.value; } };
  // Typed questions on their way, by item. One isn't kept as a draft: if you
  // close the pop-up and open it again meanwhile, its box is empty, so it
  // can't go again with what you type or say.
  const asking = new Map();
  const going = (id) => asking.get(id) || [];
  const gone = (id, t) => { const a = going(id), i = a.indexOf(t); if (i >= 0) a.splice(i, 1); if (!a.length) asking.delete(id); };
  // Typed questions that didn't get there, by item, in the order asked
  // ({t, n}: n orders them). They stay here, where nothing else writes (kept
  // across reloads, and shared by tabs), until a box for that item you can
  // type in shows them, ahead of what's in it; from there, like anything in
  // the box, they're the item's draft until sent.
  const returned = stored("docket-returned");
  let asks = Date.now(); // orders the questions asked here (n)
  const putBack = (id, t, n) => {
    const had = returned.get(id);
    returned.set(id, [...(Array.isArray(had) ? had : []), { t, n }].sort((a, b) => a.n - b.n));
  };
  const giveBack = (id) => {
    const r = returned.get(id);
    if (!Array.isArray(r) || !isOpen() || !q || q.id !== id || sh.review || sh.stopping || sh.starting || text.readOnly) return false;
    returned.delete(id);
    const now = text.value.trim();
    const back = r.map((x) => (x && typeof x.t === "string" ? x.t : "")).filter(Boolean);
    text.value = [...back, now].filter(Boolean).join("\n\n");
    keepDraft(); // (from here it's the item's draft, kept as one)
    sh.onItsWay = null;
    setMsg((r.length > 1 ? "Your questions didn't get there: they're" : "Your question didn't get there: it's") + " back in the box." + (now ? " What you added is after it." : ""), true);
    return true;
  };
  const hint = () => (q ? "Tap to talk. Ask a question, or say what you want done." : "Tap to talk. Say which project and what you want; ramble freely.");
  const newSendID = () => {
    const b = new Uint8Array(16);
    crypto.getRandomValues(b);
    return "ask-" + [...b].map((x) => "0123456789abcdefghijkmnpqrstvwxyz"[x % 33]).join("");
  };
  // A typed question's name until it's sent, by item and text, so a send
  // whose reply got lost, sent again as it was, asks once, whatever else you
  // asked meanwhile.
  const sendIDs = new Map();
  const sendID = (id, t) => { const k = id + "\n" + t; if (!sendIDs.has(k)) sendIDs.set(k, newSendID()); return sendIDs.get(k); };
  const newDict = (on) => ({ id: newID(), seq: 0, ms: 0, auto: on, project: q ? "" : proj.value, ask: q ? q.id : "", to: q ? toSel.value : "", created: Date.now() });
  const auto = $("#ds-auto"), text = $("#ds-text"), proj = $("#ds-p"), err = $("#ds-err"), sendBtn = $("#ds-send");
  text.dataset.idea = text.placeholder;
  // While something's being sent, what you say or type now isn't part of it
  // (and the pop-up closes when it's done, which would end a recording).
  const setBusy = (on) => { sendBtn.disabled = text.readOnly = on; if (recBtn) recBtn.disabled = on || !canRecord; };
  const canRecord = form.dataset.mic === "1" && !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia) && !!(window.AudioContext || window.webkitAudioContext);
  if (recBtn && !canRecord) { recBtn.disabled = true; }

  const RATE = 16000, CHUNK = RATE * 3; // samples per upload
  const newID = () => {
    const a = "0123456789abcdefghjkmnpqrstvwxyz", b = new Uint8Array(8);
    crypto.getRandomValues(b);
    return "dict-" + [...b].map((x) => a[x % 32]).join("");
  };
  const post = (url, body, ms = 30000) => fetch(url, { method: "POST", headers: { "X-Requested-With": "fetch" }, body, signal: timeout(ms) });
  const form2 = (o) => { const p = new URLSearchParams(); for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== null) p.set(k, v); return p; };

  // ---- the chunk store: IndexedDB, or memory where it isn't available -------------------------
  let dbp = null;
  const db = () => dbp || (dbp = new Promise((res) => {
    try {
      const r = indexedDB.open("docket-dictation", 1);
      r.onupgradeneeded = () => {
        r.result.createObjectStore("chunks", { keyPath: ["id", "seq"] });
        r.result.createObjectStore("dicts", { keyPath: "id" });
      };
      r.onsuccess = () => res(r.result);
      r.onerror = () => res(null);
    } catch (_) { res(null); }
  }));
  const mem = { chunks: new Map(), dicts: new Map() };
  const tx = async (store, mode, fn) => {
    const d = await db();
    if (!d) return fn(null);
    return new Promise((res) => {
      try {
        const t = d.transaction(store, mode), s = t.objectStore(store);
        const out = fn(s);
        t.oncomplete = () => res(out && out.result !== undefined ? out.result : out);
        t.onerror = t.onabort = () => res(null);
      } catch (_) { res(null); }
    });
  };
  const putChunk = (c) => tx("chunks", "readwrite", (s) => (s ? s.put(c) : mem.chunks.set(c.id + ":" + c.seq, c)));
  const dropChunk = (id, seq) => tx("chunks", "readwrite", (s) => (s ? s.delete([id, seq]) : mem.chunks.delete(id + ":" + seq)));
  const chunksOf = async (id) => {
    const all = await tx("chunks", "readonly", (s) => (s ? s.getAll(IDBKeyRange.bound([id, 0], [id, Infinity])) : null));
    const list = all || [...mem.chunks.values()].filter((c) => c.id === id);
    return list.sort((a, b) => a.seq - b.seq);
  };
  const putDict = (d) => tx("dicts", "readwrite", (s) => (s ? s.put(d) : mem.dicts.set(d.id, d)));
  // keepDict updates d only if it's still kept (its upload hasn't ended).
  const keepDict = (d) => tx("dicts", "readwrite", (s) => {
    if (!s) { if (mem.dicts.has(d.id)) mem.dicts.set(d.id, d); return null; }
    const g = s.get(d.id);
    g.onsuccess = () => { if (g.result) s.put(d); };
    return null;
  });
  const dropDict = (id) => tx("dicts", "readwrite", (s) => (s ? s.delete(id) : mem.dicts.delete(id)));
  const allDicts = async () => (await tx("dicts", "readonly", (s) => (s ? s.getAll() : null))) || [...mem.dicts.values()];

  // ---- uploading --------------------------------------------------------------------------------
  // One dictation's chunks go up in order; failures retry with a growing wait.
  const pumps = new WeakMap(); // dictation -> promise of its upload finishing (one pump each, even across a re-key)
  const created = new Set();
  const ensureCreated = async (d) => {
    if (created.has(d.id)) return;
    const res = await post("/dictation", form2({ id: d.id, source: "voice", auto_send: d.auto ? "1" : "0", project: d.project || "", ask: d.ask || "", to: d.to || "" }));
    if (!res.ok && res.status !== 409) throw new Error((await res.json().catch(() => ({}))).error || "HTTP " + res.status);
    if (res.status === 409) throw Object.assign(new Error((await res.json().catch(() => ({}))).error || "refused"), { fatal: true });
    created.add(d.id);
  };
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  // The server is missing a chunk this page no longer has (memory-only
  // storage across a reload): close the gap rather than stall forever.
  const renumber = async (id, from) => {
    const list = await chunksOf(id);
    for (const c of list) await dropChunk(id, c.seq);
    let seq = from;
    for (const c of list) await putChunk({ id, seq: seq++, data: c.data });
  };
  // upload sends every stored chunk of d; finish=true also finishes it.
  // The server already finished this dictation (the page was away too
  // long, or another tab finished it): move what's left to a new one.
  const carryOn = (d) => {
    const move = async () => {
      const list = await chunksOf(d.id);
      const old = d.id;
      d.id = newID(); d.seq = list.length; d.cont = old;
      for (const c of list) await dropChunk(old, c.seq);
      let seq = 0;
      for (const c of list) await putChunk({ id: d.id, seq: seq++, data: c.data });
      await dropDict(old);
      await putDict(d);
      if (rec && rec.d === d) rec.seq = d.seq; // later chunks continue the new numbering
    };
    // While it's still recording, take a turn with its flushes: a chunk
    // stored mid-move would otherwise land under the wrong id or number.
    if (rec && rec.d === d) return (rec.q = rec.q.then(move));
    return move();
  };
  // saveAdded keeps what was added to a recording's words in the pop-up
  // before it was closed, once (from this page or, if it went, the next).
  const saveKey = "docket-dict-save:";
  const savedAdded = (id) => { try { return JSON.parse(localStorage.getItem(saveKey + id) || "null"); } catch (_) { return null; } };
  // (Sending it twice does no harm: docket keeps each save_id once.) It resolves to the
  // last answer, or rejects if docket couldn't be reached.
  // saving: the saves still on their way, by dictation id (the Ideas page's
  // Send on that card waits for them).
  const saving = new Map();
  // added: what you added to each dictation in the pop-up, as it was added,
  // so a card drawn before it got there can show it.
  const added = new Map();
  const track = (id, p) => { saving.set(id, p); const done = () => { if (saving.get(id) === p) saving.delete(id); }; p.then(done, done); return p; };
  const saveAdded = (d, add) => {
    if (d.saveSent) return d.saveSent;
    const id = d.id;
    d.saveSent = (async () => {
      for (let n = 0, wait = 1000; ; n++, wait *= 2) {
        try {
          const res = await post(`/dictation/${id}/do/save`, form2(add));
          if (res.ok) { try { localStorage.removeItem(saveKey + id); } catch (_) {} }
          return res;
        } catch (e) {
          if (n >= 4) throw e;
          await sleep(wait);
        }
      }
    })();
    return track(id, d.saveSent);
  };

  const upload = (d, finish) => {
    const prev = pumps.get(d) || Promise.resolve();
    const p = prev.then(async () => {
      let wait = 1000;
      for (;;) {
        try {
          await ensureCreated(d);
          d.beat = Date.now(); await putDict(d);
          for (const c of await chunksOf(d.id)) {
            const res = await post(`/dictation/${d.id}/audio?seq=${c.seq}`, c.data);
            const j = await res.json().catch(() => ({}));
            if (res.status === 410) { await carryOn(d); created.delete(d.id); break; }
            if (res.ok || (res.status === 409 && j.next > c.seq)) { await dropChunk(d.id, c.seq); continue; }
            if (res.status === 409 && typeof j.next === "number") {
              // An earlier chunk is missing: send it if this page has it, else close the gap.
              const have = (await chunksOf(d.id)).some((x) => x.seq === j.next);
              if (!have) await renumber(d.id, j.next);
              break;
            }
            throw Object.assign(new Error(j.error || "HTTP " + res.status), { fatal: res.status === 413 || res.status === 404 });
          }
          if ((await chunksOf(d.id)).length) { await sleep(200); continue; }
          if (!finish) return;
          const cur = (await allDicts()).find((x) => x.id === d.id) || d;
          const res = await post(`/dictation/${d.id}/finish`, form2({ auto_send: cur.auto ? "1" : "0", project: cur.project || "", text: cur.text || "", to: cur.to || "" }), 60000);
          if (res.status === 410) { await carryOn(d); continue; } // typed words it didn't have: send them as a new one
          if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error || "HTTP " + res.status);
          const kept = (await allDicts()).find((x) => x.id === d.id) || d;
          const add = kept.save || d.save || savedAdded(d.id);
          if (add && !d.saveSent) {
            const res = await saveAdded(d, add).catch(() => null);
            if (!res) toast("What you added to a recording wasn't kept: docket isn't reachable right now.", { err: true });
            else if (!res.ok) toast("What you added to a recording wasn't kept: " + ((await res.clone().json().catch(() => ({}))).error || "HTTP " + res.status), { err: true });
          }
          await dropDict(d.id);
          return;
        } catch (e) {
          if (e.fatal) { await dropDict(d.id); throw e; }
          await sleep(wait);
          wait = Math.min(wait * 2, 15000);
        }
      }
    });
    pumps.set(d, p.catch(() => {}));
    return p;
  };

  // ---- recording ----------------------------------------------------------------------------------
  let rec = null; // the recording the microphone is on for: {d, s (its opening), stream, ctx, node, pcm, seq, started, ...}

  const setMsg = (t, bad = false) => { if (msg) { msg.textContent = t; msg.classList.toggle("bad", bad); } };
  const showTime = (ms) => { if (timeEl) { const s = Math.floor(ms / 1000); timeEl.textContent = `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`; } };
  const level = (rms) => {
    const v = Math.min(1, rms * 9);
    bars.forEach((b, i) => { const w = 1 - Math.abs(i - 3) / 4; b.style.height = `${4 + Math.round(18 * v * (0.45 + w * 0.55) * (0.75 + Math.random() * 0.5))}px`; });
  };

  // A resampler from the device rate to 16 kHz: each output sample is the
  // average of the input samples it covers (enough of a low-pass for speech).
  const resampler = (from) => {
    const step = from / RATE;
    let acc = 0, cnt = 0, pos = 0;
    return (input, out) => {
      for (let i = 0; i < input.length; i++) {
        acc += input[i]; cnt++; pos += 1;
        if (pos >= step) {
          pos -= step;
          const v = Math.max(-1, Math.min(1, acc / cnt));
          out.push(v < 0 ? v * 0x8000 : v * 0x7fff);
          acc = 0; cnt = 0;
        }
      }
    };
  };

  // flush stores full chunks (all=true: what's left too) and uploads them.
  // Flushes run one after another, so finishing waits for every chunk.
  const flush = (r, all) => (r.q = r.q.then(async () => {
    while (r.pcm.length >= CHUNK || (all && r.pcm.length)) {
      const part = r.pcm.splice(0, CHUNK);
      await putChunk({ id: r.d.id, seq: r.seq++, data: new Int16Array(part).buffer });
      r.d.seq = r.seq;
      await putDict(r.d);
    }
    upload(r.d, false).catch(() => {});
  }));

  async function startRec(d, stream) {
    const s = sh;
    if (!s || rec || s.starting || s.stopping || s.review) return;
    if (s.r && !(s.paused && s.r.d === d)) return; // (one at a time; a paused one only goes on)
    const go = {};
    s.starting = go;
    const done = () => { if (s.starting === go) s.starting = null; };
    // Closed, opened for something else, or sent what's typed, meanwhile.
    const late = () => sh !== s || text.readOnly;
    err.textContent = "";
    // Made (and resumed) inside the tap: Safari only lets audio start from one.
    const AC = window.AudioContext || window.webkitAudioContext;
    const ctx = new AC();
    ctx.resume().catch(() => {});
    try {
      stream = stream || await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 } });
    } catch (e) {
      done();
      ctx.close().catch(() => {});
      if (sh === s) setMsg(e && e.name === "NotAllowedError" ? "The microphone is blocked for this site. Allow it in your browser's settings, or type instead." : "Couldn't open the microphone: " + (e && e.message || e), true);
      return;
    }
    if (late()) { // while the microphone was being opened
      done();
      stream.getTracks().forEach((t) => t.stop());
      ctx.close().catch(() => {});
      return;
    }
    await ctx.resume().catch(() => {});
    const src = ctx.createMediaStreamSource(stream);
    const r = { d, s, stream, ctx, src, pcm: [], seq: d.seq || 0, started: Date.now(), before: d.ms || 0, q: Promise.resolve(), stopped: null };
    const resample = resampler(ctx.sampleRate);
    const onFrames = (f) => {
      if (rec !== r) return;
      resample(f, r.pcm);
      let sum = 0; for (let i = 0; i < f.length; i += 4) sum += f[i] * f[i];
      level(Math.sqrt(sum / (f.length / 4)));
      if (r.pcm.length >= CHUNK) flush(r, false);
    };
    const mute = ctx.createGain(); mute.gain.value = 0; mute.connect(ctx.destination);
    try {
      await ctx.audioWorklet.addModule("/static/pcm-worklet.js?v=" + ver);
      r.node = new AudioWorkletNode(ctx, "pcm-tap");
      r.node.port.onmessage = (e) => onFrames(e.data);
    } catch (_) {
      // Older browsers: the deprecated ScriptProcessor does the same job.
      r.node = ctx.createScriptProcessor(4096, 1, 1);
      r.node.onaudioprocess = (e) => onFrames(new Float32Array(e.inputBuffer.getChannelData(0)));
    }
    if (late() || s.stopping) { // while the recorder was being set up
      done();
      stream.getTracks().forEach((t) => t.stop());
      ctx.close().catch(() => {});
      return;
    }
    src.connect(r.node); r.node.connect(mute);
    rec = r; s.r = r; s.paused = false;
    done();
    // It shows as recording from now on, so a tap now stops this one.
    form.classList.add("rec");
    recBtn.classList.add("on");
    recBtn.setAttribute("aria-label", "Stop recording");
    setMsg("Listening… tap to stop.");
    let lastBeat = 0;
    r.tick = setInterval(() => {
      if (rec !== r) return clearInterval(r.tick);
      const ms = r.before + Date.now() - r.started;
      if (Date.now() - lastBeat > 5000) { lastBeat = Date.now(); r.d.beat = lastBeat; putDict(r.d); }
      showTime(ms);
      if (ms > 59.5 * 60 * 1000) stopRec(s, true); // an hour per dictation
      else if (r.stream.getAudioTracks().every((t) => t.readyState === "ended")) interrupted(r);
    }, 250);
    await putDict(d);
    upload(d, false).catch(() => {}); // creates it on the server now
    try {
      const lock = await navigator.wakeLock?.request("screen");
      if (rec === r) r.lock = lock; else lock?.release?.().catch(() => {});
    } catch (_) {}
  }

  // stopTracks ends a recording's microphone and saves what's left; the
  // dictation itself stays open (to continue it, or finish it). Stopping it
  // again gives the same promise.
  function stopTracks(r) {
    if (r.stopped) return r.stopped;
    if (rec === r) rec = null;
    clearInterval(r.tick);
    r.stream.getTracks().forEach((t) => t.stop());
    try { r.src.disconnect(); r.node.disconnect(); } catch (_) {}
    r.ctx.close().catch(() => {});
    r.lock?.release?.().catch(() => {});
    r.d.ms = r.before + Date.now() - r.started;
    if (r.s === sh) {
      form.classList.remove("rec");
      recBtn.classList.remove("on");
      recBtn.setAttribute("aria-label", "Start recording");
      level(0);
    }
    return (r.stopped = flush(r, true).then(() => r.d));
  }

  // The screen locked or the page went to the background: browsers stop the
  // microphone. Keep what was said; offer to continue or send.
  async function interrupted(r) {
    if (r.stopped) return;
    const s = r.s;
    await stopTracks(r);
    if (s.r !== r || s.stopping) return; // sent, or closed, meanwhile: that sees to it
    s.paused = true;
    if (s === sh) setMsg("Paused when the screen locked. Tap to keep going, or Send.", true);
  }

  // stopRec ends an opening's recording (paused or not) and finishes its
  // dictation. send forces it to go to the router whatever the toggle says;
  // closing (the sheet is going away) skips the review, leaving a draft on
  // the Ideas page. What's typed, and where it goes, are read now: they go
  // with this recording, and closing the sheet clears them.
  async function stopRec(s, send = false, closing = false) {
    const r = s && s.r;
    if (!r || s.stopping) return;
    s.stopping = true;
    const here = s === sh;
    const t = here ? text.value.trim() : "", p = proj.value, to = here && q ? toSel.value : "";
    const sendNow = send || !auto || auto.checked;
    if (here && q) drafts.delete(q.id); // what's typed goes with it
    const d = await stopTracks(r);
    s.r = null; s.paused = false;
    if (s !== sh) closing = true; // closed (or opened for something else) meanwhile
    d.auto = sendNow;
    d.project = d.ask ? "" : p;
    if (d.ask && to) d.to = to;
    // If it goes now, it goes with what's typed by the time it has stopped
    // (still here, or as it was closed). If you check it first, what you
    // typed since you tapped goes after its words, as anything typed while
    // they're made out does.
    const typed = () => s === sh ? text.value.trim() : s.left ?? t;
    d.text = d.auto || closing ? typed() : t;
    d.done = true;
    await putDict(d);
    if (s !== sh) closing = true; // closed while it was being kept
    // What's typed while it's kept goes with it too.
    for (let n = 0; (d.auto || closing) && n < 100 && typed() !== d.text; n++) { d.text = typed(); await putDict(d); }
    if (s !== sh) closing = true;
    s.stopping = false;
    if (d.auto || closing) {
      if (!closing) close(true);
      toast(!d.auto ? "Saved: it's on the Ideas page to check and send." : d.ask ? "Got it: transcribing, then it goes to the agent." : "Got it: transcribing, then an agent picks it up.");
      upload(d, true).then(refresh, (e) => toast("Your recording couldn't be sent: " + e.message, { err: true }));
      return;
    }
    s.review = d;
    s.waiting = true;
    s.came = t;
    setMsg("Transcribing…");
    recBtn.disabled = true;
    try {
      const up = upload(d, true);
      s.up = up.catch(() => {}).then(() => { s.uploaded = true; }); // what you add before it's there is kept after it
      await up;
      for (let i = 0; s.review === d; i++) {
        // (One look that fails isn't the end of it.)
        const j = await fetch(`/dictation/${d.id}`, { signal: timeout(8000) }).then((r) => r.json()).catch(() => ({}));
        if (s.review !== d) break; // closed meanwhile: what's here now isn't its
        if (j.status === "draft") {
          // It starts with what you'd typed before. What you've typed since
          // goes after it. If you've changed what was there, yours stays,
          // and what you said goes after that.
          const c = s.came, now = text.value.trim(), words = j.text || "", said = words.startsWith(c) ? words.slice(c.length).trim() : words;
          const since = now.startsWith(c) && (!c || now === c || /\s/.test(now[c.length])) ? now.slice(c.length).trim() : null;
          if (words) text.value = (since === null ? [now, said] : [words, since]).filter(Boolean).join("\n\n");
          s.waiting = false;
          s.came = words; // what docket has: what's added to it is kept on close
          setMsg("Check it, fix anything misheard, then Send.");
          text.focus();
          break;
        }
        if (j.status === "sent" || j.status === "routing" || j.status === "routed") {
          // It went without you (nothing was heard, so what you'd typed went
          // as it was; or the Ideas page sent it). What you've added since
          // stays here to send.
          s.review = null;
          const c = (s.came || "").trim(), now = text.value.trim(), added = now.startsWith(c) && (!c || now === c || /\s/.test(now[c.length])), more = added ? now.slice(c.length).trim() : now;
          if (more && s === sh) {
            s.waiting = false;
            text.value = more;
            setMsg(added
              ? "It went as it was (nothing was heard, or it was sent from the Ideas page). What you added since is still here: Send it too, or close this."
              : `It went as it was ("${c.length > 60 ? c.slice(0, 60) + "…" : c}": nothing was heard, or it was sent from the Ideas page). Your changes are still here: Send them as well, or close this.`, true);
          } else close(true);
          toast(d.ask ? "Asked. The answer comes back to the item." : "Sent: an agent is on it.");
          if (d.ask) window.docketAsked?.(d.ask, false);
          refresh();
          break;
        }
        if (j.status === "failed") { s.waiting = false; setMsg((j.error || "Transcribing failed") + ". Type it and Send, or retry it on the Ideas page.", true); break; }
        if (j.status === "deleted") { // nothing was recorded, or it was deleted on the Ideas page
          s.review = null; s.waiting = false;
          setMsg((j.error ? j.error[0].toUpperCase() + j.error.slice(1) : "It was deleted") + ". Tap to talk again, or type it.", true);
          break;
        }
        if (i === 120) setMsg("Still transcribing. You can close this: it'll be on the Ideas page to check and send.");
        await sleep(i < 120 ? 1000 : 5000);
      }
    } catch (e) {
      const why = "Couldn't send the recording: " + e.message;
      if (s.review === d) { s.review = null; s.waiting = false; setMsg(why, true); } // there's nothing to wait for: type it instead
      else toast(why, { err: true });
    } finally {
      if (s === sh) recBtn.disabled = !canRecord;
    }
  }

  // ---- the sheet -----------------------------------------------------------------------------------
  const isOpen = () => !scrim.hidden;
  // With ask, it's for a question about an item instead of a new idea.
  function open(record = false, ask = null) {
    if (isOpen()) return;
    opening++;
    sh = newSheet();
    q = ask;
    const title = $("#ds-title");
    title.textContent = q ? title.dataset.ask : title.dataset.idea;
    qBox.hidden = !q;
    proj.hidden = !!q;
    $("#ds-ideas").hidden = !!q;
    $("#ds-safe").hidden = !q;
    text.placeholder = q ? "What do you want to know, or have done?" : text.dataset.idea;
    if (q) {
      $("#ds-it").textContent = q.title;
      toSel.replaceChildren(...q.targets.map((t) => new Option(t.label, t.via)));
      toSel.disabled = q.targets.length < 2;
      showTo();
      text.value = drafts.get(q.id) || "";
      boxWas = text.value;
    }
    err.textContent = "";
    setBusy(false); // one that's still going is another opening's
    form.classList.remove("rec"); // (so is one still stopping)
    recBtn?.classList.remove("on");
    recBtn?.setAttribute("aria-label", "Start recording");
    scrim.hidden = false;
    form.scrollTop = 0;
    document.body.classList.add("ds-open");
    if (auto) auto.checked = ls.get("docket.autosend") !== "0";
    // On a project's page, the idea is probably for that project.
    const p = new URLSearchParams(location.search).get("p");
    proj.value = p && [...proj.options].some((o) => o.value === p) ? p : proj.value;
    showTime(0); level(0);
    setMsg(canRecord ? hint() : (form.dataset.mic ? "This browser can't record here; type it instead." : ""));
    if (q && asking.has(q.id)) { sh.onItsWay = q.id; setMsg("Your question is on its way. Anything you type or say here is asked after it."); }
    if (q) giveBack(q.id);
    if (record && canRecord) startRec(newDict(true));
    else if (q && matchMedia("(pointer: fine)").matches) text.focus();
    else if (canRecord && recBtn) recBtn.focus();
    else text.focus();
  }
  // close hides the sheet. A recording in progress is finished per the
  // toggle (never thrown away); a draft under review stays on the Ideas page,
  // with what you've added to it.
  function close(quiet = false) {
    if (!isOpen()) return;
    const s = sh;
    if (q && !quiet && !s.r && !s.stopping && !s.review) {
      // (Only the box that's sending it holds a question on its way.)
      const now = text.value.trim(), g = text.readOnly && going(q.id).find((g) => now.startsWith(g));
      if (text.value !== boxWas) drafts.set(q.id, g ? now.slice(g.length).trim() : text.value); // (beyond what's on its way)
    }
    if (s.stopping) s.left = text.value.trim(); // goes with what you said
    if (s.r) stopRec(s, false, true); // (if it's being stopped already, that sees to the rest)
    else if (s.review && !quiet && !text.readOnly) { // (unless it's being sent)
      const d = s.review, now = text.value.trim();
      const came = s.came;
      if (now && now !== came.trim()) {
        // (Its id lets docket keep it once, however often it's sent.)
        const add = { text: now, came, save_id: Date.now().toString(36) + Math.random().toString(36).slice(2) };
        added.set(d.id, now.startsWith(came.trim()) ? now.slice(came.trim().length).trim() : now);
        // Before it's all uploaded, it's kept with the recording too: if this
        // page goes, the next one sends it after the recording.
        if (s.up && !s.uploaded) {
          d.save = add;
          try { localStorage.setItem(saveKey + d.id, JSON.stringify(d.save)); } catch (_) {} // (kept at once)
          keepDict(d).catch(() => {});
        }
        // (If the upload sends it, this is that same send, and it says so once.)
        let first = false;
        track(d.id, Promise.resolve(s.up).then(() => { first = !d.saveSent; return saveAdded(d, add); })).then(async (res) => {
          if (first && !res.ok) toast("What you added wasn't kept: " + ((await res.clone().json().catch(() => ({}))).error || "HTTP " + res.status), { err: true });
        }, () => { if (first) toast("What you added wasn't kept: docket isn't reachable right now.", { err: true }); });
      }
      toast("Saved as a draft on the Ideas page.");
    }
    s.review = null;
    s.waiting = false;
    sh = null;
    q = null;
    opening++;
    scrim.hidden = true;
    document.body.classList.remove("ds-open");
    text.value = "";
    setMsg("");
    if (quiet) window.docketTyped?.(); // it closed by itself: you may be typing on
    window.docketAskClosed?.();
  }

  async function sendTyped() {
    const s = sh;
    if (!s) return;
    const t = text.value.trim();
    if (s.stopping) { err.textContent = "Still saving what you said: a moment."; return; }
    if (s.r) return stopRec(s, true);
    // A send can finish after you've closed this and opened something else,
    // which it then leaves alone.
    const mine = opening, still = () => isOpen() && mine === opening;
    const fail = (why) => { if (still()) err.textContent = why; else toast(why, { err: true }); };
    if (s.review) {
      if (sendBtn.disabled) return;
      if (s.waiting) { err.textContent = "What you said isn't here yet. Send it once it is."; return; }
      const ask = q && q.id, sending = s.review;
      err.textContent = "";
      let res;
      setBusy(true);
      try {
        res = await post(`/dictation/${sending.id}/do/send`, form2({ text: t, project: ask ? "" : proj.value, to: ask ? toSel.value : "" }));
      } catch (_) {
        return fail("docket isn't reachable right now; try again in a moment. It's saved on the Ideas page too.");
      } finally {
        if (still()) setBusy(false);
      }
      if (!res.ok) return fail((await res.json().catch(() => ({}))).error || "Couldn't send it");
      if (ask && drafts.get(ask) === t) drafts.delete(ask);
      const there = still();
      if (there) { s.review = null; close(true); }
      toast(ask ? "Asked. The answer comes back to the item." : "Sent: an agent is on it.");
      if (ask) window.docketAsked?.(ask, there);
      return refresh();
    }
    if (!t) { err.textContent = canRecord ? "Say or type something first." : q ? "Type your question first." : "Type the idea first."; return; }
    if (sendBtn.disabled) return;
    setBusy(true);
    try {
      if (q) {
        const id = q.id, name = sendID(id, t), n = asks++;
        const idle = () => isOpen() && q && q.id === id && !text.value.trim() && !sh.r && !sh.starting && !sh.stopping && !sh.review;
        // back: it didn't go, so it's yours again: kept with the item's
        // returned questions, and shown in a box for it you can type in, now
        // or when there is one, ahead of what you've put there since (which
        // went after it), so whatever you do next carries it.
        const back = () => {
          gone(id, t);
          if (still()) { keepDraft(); return; } // (the box still has it: its draft again)
          if (isOpen() && q && q.id === id && sh.onItsWay === id && !asking.has(id)) sh.onItsWay = null;
          putBack(id, t, n);
          if (!giveBack(id)) toast("Your question didn't get there: it's kept for you to send again.", { err: true });
        };
        asking.set(id, [...going(id), t]);
        // What's in the box goes: it isn't the item's draft any more (if it
        // doesn't get there, it comes back).
        if (still()) { drafts.delete(id); boxWas = ""; } // (so a box that still has them, closed, keeps them)
        let res;
        try {
          res = await post(`/item/${encodeURIComponent(id)}/act`, form2({ action: "ask", text: t, to: toSel.value, id: name }));
        } catch (e) { back(); throw e; }
        if (!res.ok) { back(); return fail((await res.json().catch(() => ({}))).error || "Couldn't send it"); }
        gone(id, t);
        if (sendIDs.get(id + "\n" + t) === name) sendIDs.delete(id + "\n" + t);
        // Also when you closed it and opened it again, and haven't started anything there.
        const there = still() || (sh && sh.onItsWay === id && idle());
        if (there) close(true);
        toast("Asked. The answer comes back to the item.");
        window.docketAsked?.(id, there);
        return refresh();
      }
      const res = await post("/dictation", form2({ id: newID(), source: "text", text: t, project: proj.value }));
      if (!res.ok) return fail((await res.json().catch(() => ({}))).error || "Couldn't send it");
      if (still()) close(true);
      toast("Sent: an agent is on it.");
      refresh();
    } catch (_) {
      fail("docket isn't reachable right now; try again in a moment.");
    } finally {
      if (still()) { setBusy(false); if (q) giveBack(q.id); } // (one that failed while this was going)
    }
  }

  const showTo = () => { $("#ds-d").textContent = (q && q.targets.find((t) => t.via === toSel.value) || {}).detail || ""; };
  toSel.addEventListener("change", showTo);
  form.addEventListener("submit", (e) => { e.preventDefault(); sendTyped(); });
  auto?.addEventListener("change", () => ls.set("docket.autosend", auto.checked ? "1" : "0"));
  recBtn?.addEventListener("click", () => {
    const s = sh;
    if (!s) return;
    if (s.r) { // recording: stop it; paused: keep going (while it pauses or stops: wait)
      if (rec === s.r) stopRec(s);
      else if (s.paused && !s.stopping) startRec(s.r.d);
      return;
    }
    if (s.review || s.starting || s.stopping) return;
    startRec(newDict(!auto || auto.checked));
  });
  let downOn = null;
  scrim.addEventListener("pointerdown", (e) => { downOn = e.target; });
  scrim.addEventListener("click", (e) => { if (e.target === scrim && downOn === scrim) close(); });
  $("[data-ds-close]", form)?.addEventListener("click", () => close());
  document.addEventListener("keydown", (e) => {
    if (!isOpen()) return;
    if (e.key === "Escape") { e.preventDefault(); close(); }
    else if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); sendTyped(); }
  });
  document.addEventListener("click", (e) => {
    const b = e.target.closest("[data-dictate]");
    if (!b) return;
    e.preventDefault();
    open(b.classList.contains("fab"));
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden && rec) flush(rec, true);
    if (!document.hidden && rec && rec.stream.getAudioTracks().every((t) => t.readyState === "ended")) interrupted(rec);
  });

  // What you type for an item is its draft as you type it (so a page that
  // goes keeps it), not while it's recording, being checked or sent.
  text.addEventListener("input", () => {
    if (isOpen() && q && sh && !sh.r && !sh.starting && !sh.stopping && !sh.review && !text.readOnly) keepDraft();
  });

  // ---- the Ideas page's buttons ----------------------------------------------------------------------
  document.addEventListener("submit", async (e) => {
    const f = e.target;
    if (!f.matches || !f.matches("form[data-ia]")) return;
    e.preventDefault();
    // A button's own formaction, else the form's (button.formAction alone
    // returns the page's URL when the attribute is absent).
    const btn = e.submitter, url = (btn && btn.hasAttribute("formaction") && btn.formAction) || f.action;
    const body = new URLSearchParams(new FormData(f));
    $$("button", f).forEach((b) => { b.disabled = true; });
    // What you added in the pop-up may still be on its way, and this card
    // drawn before it: wait for it, and unless you changed the card, send
    // what docket has.
    const id = (f.action.match(/\/dictation\/([^/]+)\//) || [])[1], ta = $("textarea[name=text]", f);
    if (id && saving.has(id)) await saving.get(id).catch(() => {});
    const more = id && added.get(id);
    if (ta && ta.value === ta.defaultValue) body.delete("text");
    else if (more && /\/do\/send$/.test(url) && !ta.defaultValue.includes(more) && !ta.value.includes(more)) {
      // You changed a card drawn before what you added in the pop-up got
      // to it: neither replaces the other unseen. It's put in your card,
      // for you to check and send.
      ta.value = ta.value.trim() + "\n\n" + more;
      added.delete(id); // (shown once: what you send next goes as you leave it)
      toast("What you added in the pop-up is in this card now too: check it and Send again.", { err: true });
      $$("button", f).forEach((b) => { b.disabled = false; });
      return;
    }
    try {
      const res = await post(url, body);
      const j = await res.json().catch(() => ({}));
      if (res.ok && ta) ta.defaultValue = ta.value; // it went: the card may be redrawn
      if (!res.ok) toast(j.error || "That didn't work", { err: true });
      else toast(({ send: "Sent: an agent is on it.", retry: "Trying again.", trust: "Trusted: the session is starting.", anywhere: "docket will pick a machine.", delete: "Deleted.", research: "An agent will research it.", build: "An agent will build it.", save: "Saved for later.", dismiss: "Dismissed." })[url.split("/").pop()] || "Done.");
    } catch (_) {
      toast("docket isn't reachable right now", { err: true });
    }
    $$("button", f).forEach((b) => { b.disabled = false; }); // (a card you changed isn't redrawn until it goes)
    refresh();
  });
  // A link to one idea opens its card.
  const openHash = () => { const d = location.hash && document.getElementById(location.hash.slice(1)); if (d && d.tagName === "DETAILS") { d.open = true; d.scrollIntoView({ block: "center" }); } };
  addEventListener("hashchange", openHash);
  openHash();

  // ---- recordings an earlier page left unsent ---------------------------------------------------------
  (async () => {
    // Only what no open tab is still recording or sending (each beats every few seconds).
    const left = (await allDicts()).filter((d) => (!rec || d.id !== rec.d.id) && Date.now() - (d.beat || d.created || 0) > 30000);
    for (const d of left) {
      if (!d.done) d.auto = d.auto !== false; // the page went away mid-recording: finish it as it was set up
      upload(d, true).then(() => { toast("A recording from earlier reached docket."); refresh(); }, () => {});
    }
  })();

  window.docketDictate = { open, ask: (item) => open(false, item), close, isOpen, start: (stream) => { open(false); return startRec(newDict(!auto || auto.checked), stream); }, stop: () => stopRec(sh) };
})();
