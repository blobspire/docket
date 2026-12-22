package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// z7Dictating is dictating with a whisper of our own.
func z7Dictating(t *testing.T, whisper http.HandlerFunc) (*env, *browser) {
	t.Helper()
	ws := httptest.NewServer(whisper)
	t.Cleanup(ws.Close)
	e := newEnv(t, "person = \"Cole\"\n[transcribe]\nurl = \""+ws.URL+"/inference\"\n")
	b := newBrowser(t, e)
	st := e.s.st
	st.PatchSession("s-brow0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	st.UpsertItem(store.Item{ID: "dk-brow0001", Kind: "ask", Title: "Old runs?", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo"})
	st.UpsertItem(store.Item{ID: "dk-brow0002", Kind: "ask", Title: "Another item", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo"})
	b.helper("dk-brow0001")
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `
		window.waits = 0; window.mics = 0;
		const until = async (f) => { if (f()) return; window.waits++; while (!f()) await new Promise((ok) => setTimeout(ok, 20)); window.waits--; };
		navigator.mediaDevices.getUserMedia = async () => { await until(() => !window.micHeld); window.mics++; let on = true; return { getTracks: () => [{ stop() { window.micOff = true; if (on) window.mics--; on = false; } }], getAudioTracks: () => [{ get readyState() { return window.locked ? "ended" : "live"; } }] }; };
		window.AudioContext = class {
			sampleRate = 16000; destination = {}; audioWorklet = { addModule: async () => { await until(() => !window.recHeld); throw new Error("none"); } };
			async resume() {}
			async close() {}
			createMediaStreamSource() { return { connect() {}, disconnect() {} }; }
			createGain() { return { gain: {}, connect() {} }; }
			createScriptProcessor() {
				let beat;
				const node = {
					connect() { beat = setInterval(() => { if (!window.noSound) node.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(1600).fill(0.1) } }); }, 100); },
					disconnect() { clearInterval(beat); },
				};
				return node;
			}
		};
		const real = window.fetch; window.came = 0; window.reqs = [];
		window.fetch = async (u, o) => {
			const p = String(u);
			if (o && o.method === "POST") window.reqs.push(p.replace(/dict-[a-z0-9]+/, "D"));
			if (p.endsWith("/finish")) await until(() => !window.finHeld);
			if (p.includes("/do/save")) await until(() => !window.saveHeld);
			const res = await real(u, o);
			if (/^\/dictation\/dict-[a-z0-9]+$/.test(p) && !(o && o.method === "POST") && (await res.clone().json()).status === "draft") {
				await until(() => !window.wordsHeld);
				window.came++;
			}
			return res;
		};`})
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
				e.s.transcribeTick(e.ctx)
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
	b.show("page", "dk-brow0001")
	b.js(`window.said = []; new MutationObserver(() => { const s = document.querySelector("#toast-t").textContent; if (s && s !== window.said.at(-1)) window.said.push(s); }).observe(document.querySelector("#toast"), { subtree: true, childList: true, characterData: true, attributes: true }); 1`)
	return e, b
}

func z7Words(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"text":"DELETE THE OLD RUNS"}`) }

const z7State = `(() => { const o = !document.querySelector("#dscrim").hidden; return [o ? "open" : "closed", "on=" + document.querySelector("#ds-rec").classList.contains("on"), "recdis=" + document.querySelector("#ds-rec").disabled, "mics=" + window.mics, "msg=" + document.querySelector("#ds-msg").textContent, "time=" + document.querySelector("#ds-time").textContent, "text=" + JSON.stringify(document.querySelector("#ds-text").value), "err=" + document.querySelector("#ds-err").textContent, "said=" + (window.said || []).join(" | ")].join("; "); })()`

func z7Dicts(t *testing.T, e *env) (out []string) {
	t.Helper()
	ds, _ := e.s.st.RecentDictations(0)
	for _, d := range ds {
		out = append(out, fmt.Sprintf("{%s ask=%s auto=%v text=%q err=%q}", d.Status, d.AskItem, d.AutoSend, d.Text, d.Error))
	}
	rows, _ := e.s.st.Dictations(store.DictRecording)
	for _, d := range rows {
		out = append(out, fmt.Sprintf("{still-recording %s %q}", d.ID, d.Text))
	}
	return out
}
