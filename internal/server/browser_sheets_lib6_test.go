package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// Works in src6 and in v083: ideas, from the list page, with a fake microphone.
// window: micMs (how long it takes to open), recHeld, noSound, lock(), mics, heard.
func z6Ideas(t *testing.T) (*env, *browser) {
	t.Helper()
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"text":"SPOKEN WORDS"}`)
	}))
	t.Cleanup(whisper.Close)
	e := newEnv(t, "person = \"Cole\"\n[transcribe]\nurl = \""+whisper.URL+"/inference\"\n")
	b := newBrowser(t, e)
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `
		window.micMs = 0; window.mics = 0; window.heard = 0; const streams = [];
		window.lock = () => streams.forEach((s) => { s.state = "ended"; });
		navigator.mediaDevices.getUserMedia = async () => {
			if (window.micMs) await new Promise((ok) => setTimeout(ok, window.micMs));
			const s = { state: "live" }; streams.push(s); window.mics++;
			let on = true;
			return { getTracks: () => [{ stop() { if (on) window.mics--; on = false; } }], getAudioTracks: () => [{ get readyState() { return s.state; } }] };
		};
		window.AudioContext = class {
			sampleRate = 16000; destination = {}; audioWorklet = { addModule: async () => { throw new Error("none"); } };
			async resume() {}
			async close() {}
			createMediaStreamSource() { return { connect() {}, disconnect() {} }; }
			createGain() { return { gain: {}, connect() {} }; }
			createScriptProcessor() {
				let beat;
				const node = {
					connect() { beat = setInterval(() => { if (window.noSound) return; window.heard++; node.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(1600).fill(0.1) } }); }, 100); },
					disconnect() { clearInterval(beat); },
				};
				return node;
			}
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
	b.z6Go("/")
	return e, b
}

func (b *browser) z6Go(path string) {
	b.t.Helper()
	b.call("Page.navigate", map[string]any{"url": b.url + path})
	b.until("the page loads", `document.readyState === "complete" && location.href.startsWith("http") && window.docketDictate`)
	b.js(`window.said = []; new MutationObserver(() => { const s = document.querySelector("#toast-t").textContent; if (s && s !== window.said.at(-1)) window.said.push(s); }).observe(document.querySelector("#toast"), { subtree: true, childList: true, characterData: true, attributes: true }); 1`)
}

func (b *browser) z6Slow(ms int) {
	b.js(fmt.Sprintf(`Object.defineProperty(IDBTransaction.prototype, "oncomplete", { configurable: true, set(f) { this.addEventListener("complete", (e) => setTimeout(() => f(e), %d)); } }); 1`, ms))
}

const (
	z6Rec   = `document.querySelector("#ds-rec").classList.contains("on")`
	z6State = `(() => { const o = !document.querySelector("#dscrim").hidden; return [o ? "open" : "closed", "on=" + document.querySelector("#ds-rec").classList.contains("on"), "mics=" + window.mics, "msg=" + document.querySelector("#ds-msg").textContent, "time=" + document.querySelector("#ds-time").textContent, "text=" + document.querySelector("#ds-text").value, "err=" + document.querySelector("#ds-err").textContent, "said=" + (window.said || []).join(" | ")].join("; "); })()`
)

func z6Dicts(t *testing.T, e *env) (out []string) {
	t.Helper()
	ds, err := e.s.st.RecentDictations(0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		out = append(out, fmt.Sprintf("{%s auto=%v %dms text=%q err=%q}", d.Status, d.AutoSend, d.AudioMS, d.Text, d.Error))
	}
	rows, err := e.s.st.Dictations(store.DictRecording)
	if err == nil {
		for _, d := range rows {
			s := fmt.Sprintf("{still %s auto=%v %dms}", d.Status, d.AutoSend, d.AudioMS)
			out = append(out, s)
		}
	}
	return out
}

func z6Has(ss []string, x string) bool { return strings.Contains(strings.Join(ss, "\n"), x) }
