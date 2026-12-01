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

// More page tests (see browser_test.go): what you type while something else
// is going on, and what you've gone on to since.

// keys types with real key presses, which shortcuts can see.
func (b *browser) keys(text string, gap time.Duration) {
	for _, c := range text {
		s := string(c)
		code := "Key" + strings.ToUpper(s)
		if c >= '0' && c <= '9' {
			code = "Digit" + s
		}
		b.call("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": s, "code": code, "text": s, "windowsVirtualKeyCode": int(strings.ToUpper(s)[0])})
		b.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": s, "code": code})
		time.Sleep(gap)
	}
}

func (b *browser) cmdEnter() {
	for _, kind := range []string{"rawKeyDown", "keyUp"} {
		b.call("Input.dispatchKeyEvent", map[string]any{"type": kind, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "modifiers": 4})
	}
}

// slowly makes the page wait ms for the result of each request whose URL
// ends with path.
func (b *browser) slowly(path string, ms int) {
	b.js(fmt.Sprintf(`(() => { const f = window.fetch; window.came = 0; window.fetch = async (u, o) => {
		const r = await f(u, o);
		if (o?.method === "POST" && String(u).endsWith(%q)) { window.came++; await new Promise((ok) => setTimeout(ok, %d)); }
		return r;
	}; })()`, path, ms))
}

func (b *browser) decisions(id string) (out string) {
	rows, err := b.e.s.st.DB.Query(`SELECT action FROM decisions WHERE item_id=?`, id)
	if err != nil {
		b.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		rows.Scan(&s)
		out += s + " "
	}
	return out
}

func (b *browser) popUp() {
	b.t.Helper()
	b.js(`document.querySelector(".sheet .sh-h [data-ask-agent]").click()`)
	b.until("the pop-up opens", popTitle+` === "Ask an agent"`)
	b.js(popText + `.focus()`)
}

// The pop-up closes when your question has been sent. What you go on typing
// isn't shortcuts, however long sending took. After a pause, they work.
func TestPageTypingOnIsntShortcuts(t *testing.T) {
	for _, ms := range []int{100, 900, 1600} { // (for the last, you wait for it, then type)
		t.Run(fmt.Sprintf("after-%d-ms", ms), func(t *testing.T) {
			inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
				open()
				b.slowly("/act", ms)
				b.popUp()
				b.keys("Is it ok?", 5*time.Millisecond)
				b.cmdEnter()
				b.until("it's on its way", `window.came`)
				if got := b.js(popText + `.readOnly`); got != "true" {
					t.Errorf("what's typed while it's sent looks like part of it")
				}
				for ms < 1000 && b.js(popTitle+`.includes("closed")`) != "true" { // until a key or so after it closes
					b.keys("d", 20*time.Millisecond)
				}
				b.until("it closes", popTitle+`.includes("closed")`)
				b.keys("xts 1 wh2, and then some more dxt12", 60*time.Millisecond) // for longer than a pause
				b.settle()
				if it, _, _ := b.e.s.st.GetItem(id); it.Status != "open" || b.decisions(id) != "" {
					t.Fatalf("typing on acted on the item: %s, %s", it.Status, b.decisions(id))
				}
				if talk, _ := b.e.s.st.TalkOn(id); talk[len(talk)-1].Text != "Is it ok?" {
					t.Errorf("asked %q", talk[len(talk)-1].Text)
				}
				time.Sleep(1100 * time.Millisecond)
				b.keys("d", 0)
				b.until("a shortcut works after a pause", `document.body.innerText.includes("Marked done")`)
			})
		})
	}
}

// The same once a reply has been sent: the next item opens, or the list.
func TestPageTypingOnAfterAReply(t *testing.T) {
	for _, view := range []string{"overlay", "page"} {
		t.Run(view, func(t *testing.T) {
			e := newEnv(t, "person = \"Cole\"\n")
			b := newBrowser(t, e)
			st := e.s.st
			st.PatchSession("s-brow0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
			ids := []string{"dk-brow0001", "dk-brow0002"}
			for _, id := range ids {
				st.UpsertItem(store.Item{ID: id, Kind: "ask", Title: "Question " + id, Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo", Options: []string{"Keep them", "Delete them"}})
			}
			b.show("page", ids[0])
			if view == "overlay" {
				b.call("Page.navigate", map[string]any{"url": b.url + "/"})
				b.until("the list", `document.querySelectorAll(".row[data-id]").length === 2`)
				b.js(openOver(ids[0]))
				b.until("it opens", `document.querySelector(".sheet[data-id=`+ids[0]+`] .dock")`)
				time.Sleep(400 * time.Millisecond)
			}
			b.click(".sheet [data-reply-open]")
			b.keys("ok", 10*time.Millisecond)
			b.enter()
			b.until("it's gone on", `document.readyState === "complete" && location.pathname !== "/item/`+ids[0]+`" && document.querySelector(".sheet")?.dataset.id !== "`+ids[0]+`"`)
			b.keys("j1 more xd", 40*time.Millisecond)
			b.settle()
			if got := b.decisions(ids[1]); got != "" {
				t.Fatalf("typing on acted on the next item: %s", got)
			}
		})
	}
}

// Escape ends it at once, and it's only for keys that type something.
func TestPageEscapeEndsTyping(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(".sheet [data-reply-open]")
		b.keys("no", 10*time.Millisecond)
		b.key("Escape")
		b.keys("d", 0)
		b.until("it's done", `document.body.innerText.includes("Marked done")`)
	})
}

// If it can't be sent, the pop-up stays, with your words, and you can type.
func TestPageAFailedSendCanBeEdited(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.popUp()
		b.typeText("Is it ok?")
		b.deny.Store(true)
		b.cmdEnter()
		b.until("it says so", `document.querySelector("#ds-err").textContent`)
		b.deny.Store(false)
		b.typeText(" Really?")
		if got := b.js(popText + `.value`); got != "Is it ok? Really?" {
			t.Fatalf("the pop-up has %q", got)
		}
	})
}

// A send that takes a while leaves what you've gone on to read where it is.
// If you were still in the pop-up, you're shown your question.
func TestPageASlowSendLeavesYourPlace(t *testing.T) {
	for _, stay := range []bool{false, true} {
		t.Run(fmt.Sprintf("stay-%v", stay), func(t *testing.T) {
			inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
				b.change(id, `body=?`, strings.Repeat("A paragraph of the item to read.\n\n", 60))
				open()
				const box = `(document.querySelector(".sheet-page") ? document.scrollingElement : document.querySelector(".sheet .sh-b"))`
				b.slowly("/act", 900)
				b.popUp()
				b.typeText("What's the status?")
				b.js(`document.querySelector("#ds-send").click()`)
				b.until("it's on its way", `window.came`)
				if !stay {
					b.js(`document.querySelector("[data-ds-close]").click()`)
				}
				b.js(box + `.scrollTop = 300`)
				b.until("it's sent", `document.body.innerText.includes("Asked. The answer")`)
				b.until("it's in the conversation", `document.querySelector('.sheet [data-part="talk"]').innerText.includes("What's the status?")`)
				b.settle()
				var at float64
				fmt.Sscan(b.js(box+`.scrollTop`), &at)
				if moved := at > 350 || at < 250; moved != stay {
					t.Fatalf("it was at 300, and it's at %.0f", at)
				}
			})
		})
	}
}

// dictating is an item's own page, with a microphone that needs no sound
// hardware (a laptop with its lid closed has none, nor may CI's machines),
// and something that turns what it hears into words. A page can be made to
// wait for any of these until it's let go: the microphone (micHeld), its
// recorder (recHeld), and the words (wordsHeld).
func dictating(t *testing.T) (*env, *browser) {
	t.Helper()
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"text":"DELETE THE OLD RUNS"}`)
	}))
	t.Cleanup(whisper.Close)
	e := newEnv(t, "person = \"Cole\"\n[transcribe]\nurl = \""+whisper.URL+"/inference\"\n")
	b := newBrowser(t, e)
	st := e.s.st
	st.PatchSession("s-brow0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	st.UpsertItem(store.Item{ID: "dk-brow0001", Kind: "ask", Title: "Old runs?", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo"})
	b.helper("dk-brow0001")
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `
		window.waits = 0;
		const until = async (f) => { if (f()) return; window.waits++; while (!f()) await new Promise((ok) => setTimeout(ok, 20)); window.waits--; };
		navigator.mediaDevices.getUserMedia = async () => { await until(() => !window.micHeld); return { getTracks: () => [{ stop() { window.micOff = true; } }], getAudioTracks: () => [{ get readyState() { return window.locked ? "ended" : "live"; } }] }; };
		window.AudioContext = class {
			sampleRate = 16000; destination = {}; audioWorklet = { addModule: async () => { await until(() => !window.recHeld); throw new Error("none"); } };
			async resume() {}
			async close() {}
			createMediaStreamSource() { return { connect() {}, disconnect() {} }; }
			createGain() { return { gain: {}, connect() {} }; }
			createScriptProcessor() {
				let beat;
				const node = {
					connect() { beat = setInterval(() => node.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(1600).fill(0.1) } }), 100); },
					disconnect() { clearInterval(beat); },
				};
				return node;
			}
		};
		const real = window.fetch; window.came = 0;
		window.fetch = async (u, o) => {
			const res = await real(u, o);
			if (/^\/dictation\/dict-[a-z0-9]+$/.test(String(u)) && !(o && o.method === "POST") && (await res.clone().json()).status === "draft") {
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
	return e, b
}

// helper puts an agent on an item, for its questions to go to by default.
func (b *browser) helper(id string) {
	b.e.s.st.DB.Exec(`INSERT INTO helpers(id, item_id, status, created_at, updated_at) VALUES ('help-aaaaaaaa', ?, 'queued', 1, 1)`, id)
}

const (
	recording = `document.querySelector("#ds-rec").classList.contains("on")`
	offered   = `[...document.querySelectorAll("#ds-to option")].map((o) => o.value).join()`
	another   = `window.docketDictate.ask({ id: "dk-brow0002", title: "Another item", targets: [{ via: "new", label: "A new agent", detail: "" }] })`
)

// record opens the pop-up and records for a moment. check: the words come
// back to be checked, instead of being sent.
func (b *browser) record(check bool) {
	b.t.Helper()
	b.popUp()
	b.js(fmt.Sprintf(`{ const auto = document.querySelector("#ds-auto"); if (auto.checked === %v) auto.click(); }`, check))
	b.click("#ds-rec")
	b.until("it records", recording)
	time.Sleep(700 * time.Millisecond)
}

// What you said about one item is never put in the pop-up of another, even
// when its words come late.
func TestPageALateTranscriptIsntAnothers(t *testing.T) {
	_, b := dictating(t)
	b.js(`window.wordsHeld = true`)
	b.record(true)
	b.click("#ds-rec")
	b.until("its words are on their way", `window.waits`)
	b.js(`document.querySelector("[data-ds-close]").click()`)
	b.js(another)
	b.js(popText + `.focus()`)
	b.typeText("Mine")
	b.js(`window.wordsHeld = false`)
	b.until("they came", `window.came`)
	b.settle()
	if got := b.js(`document.querySelector("#ds-it").textContent + ": " + ` + popText + `.value + " / " + document.querySelector("#ds-msg").textContent`); !strings.HasPrefix(got, "Another item: Mine / ") || strings.Contains(got, "Check it") {
		t.Fatalf("the other item's pop-up has %s", got)
	}
}

// Nor does a microphone (or its recorder) that opens late record for
// another one.
func TestPageALateMicrophoneIsntAnothers(t *testing.T) {
	for _, held := range []string{"micHeld", "recHeld"} {
		t.Run(held, func(t *testing.T) {
			_, b := dictating(t)
			b.popUp()
			b.js(`window.` + held + ` = true`)
			b.click("#ds-rec")
			b.until("it's opening", `window.waits`)
			b.js(`document.querySelector("[data-ds-close]").click()`)
			b.js(another)
			if held == "micHeld" { // it's turned off at once, however slow its recorder would be
				b.js(`window.recHeld = true; window.micHeld = false`)
				b.until("it's off", `window.micOff`)
				b.js(`window.recHeld = false`)
			}
			b.js(`window.` + held + ` = false`)
			b.until("it's open", `!window.waits`)
			b.settle()
			if b.js(recording) == "true" {
				t.Fatal("it's recording for the other item")
			}
		})
	}
}

// What you dictate is about its item, for the agent you picked, even while
// you talked. Checked first, it's sent once, and whatever you've opened
// since is left alone.
func TestPageDictatesToTheAgentYouPicked(t *testing.T) {
	t.Run("sent", func(t *testing.T) {
		e, b := dictating(t)
		b.record(false)
		if got := b.js(offered); got != "help-aaaaaaaa,new" {
			t.Fatalf("offered %s", got)
		}
		b.js(`document.querySelector("#ds-to").value = "new"`)
		b.click("#ds-rec")
		b.until("it's on its way", `document.body.innerText.includes("then it goes to the agent")`)
		var item, to string
		for end := time.Now().Add(10 * time.Second); to != "new" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			e.s.st.DB.QueryRow(`SELECT ask_item, ask_to FROM dictations WHERE status IN ('sent','transcribing')`).Scan(&item, &to)
		}
		if item != "dk-brow0001" || to != "new" {
			t.Fatalf("it's about %q, for %q", item, to)
		}
	})
	t.Run("checked", func(t *testing.T) {
		e, b := dictating(t)
		b.record(true)
		b.click("#ds-rec")
		b.until("its words are back", popText+`.value === "DELETE THE OLD RUNS"`)
		b.js(`document.querySelector("#ds-to").value = "new"`)
		b.slowly("/do/send", 700)
		b.js(`document.querySelector("#ds-send").click(); ` + popText + `.form.requestSubmit()`) // as Cmd+Enter does
		b.until("it's on its way", `window.came`)
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.js(another)
		b.until("it's sent", `document.body.innerText.includes("Asked. The answer")`)
		b.settle()
		if n := b.js(`String(window.came)`); n != "1" {
			t.Errorf("sent %s times", n)
		}
		if got := b.js(popTitle + ` + ": " + document.querySelector("#ds-it").textContent`); got != "Ask an agent: Another item" {
			t.Errorf("the other item's pop-up: %s", got)
		}
		var to string
		e.s.st.DB.QueryRow(`SELECT ask_to FROM dictations WHERE ask_item='dk-brow0001'`).Scan(&to)
		if to != "new" {
			t.Errorf("it's for %q", to)
		}
	})
}

// A typed question goes to the agent you picked, once, and it's in the
// conversation at once.
func TestPageSendsYourQuestionOnce(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		b.realTime() // the page looks for changes only every 5 s
		b.helper(id)
		open()
		b.slowly("/act", 300)
		b.popUp()
		b.typeText("Just once")
		b.js(`document.querySelector("#ds-to").value = "new"`)
		b.js(`document.querySelector("#ds-send").click(); document.querySelector("#ds-send").click()`)
		b.cmdEnter()
		b.until("it's sent", popTitle+`.includes("closed")`)
		if !b.soon(`document.querySelector('.sheet [data-part="talk"]').innerText.includes("Just once")`) {
			t.Error("it isn't in the conversation")
		}
		time.Sleep(500 * time.Millisecond)
		talk, _ := b.e.s.st.TalkOn(id)
		asked := 0
		for _, m := range talk {
			if m.Text == "Just once" {
				if asked++; m.Via == "help-aaaaaaaa" || !store.IsHelper(m.Via) {
					t.Errorf("it went to %s", m.Via)
				}
			}
		}
		if n := b.js(`String(window.came)`); asked != 1 || n != "1" {
			t.Errorf("sent %s times, and asked %d times", n, asked)
		}
	})
}

// Closed and opened again while it's sent, the pop-up still closes once
// that's done, and what was sent isn't a draft any more.
func TestPageASentQuestionIsntADraft(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.slowly("/act", 900)
		b.popUp()
		b.typeText("Is it ok?")
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.popUp()
		if got := b.js(popText + `.value`); got != "Is it ok?" {
			t.Fatalf("your draft: %q", got)
		}
		b.js(`document.querySelector("#ds-send").click()`)
		b.until("it's on its way", `window.came`)
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.popUp()
		b.until("it's sent", `document.body.innerText.includes("Asked. The answer")`)
		b.until("the pop-up, which still says that, closes", popTitle+`.includes("closed")`)
		b.popUp()
		if got := b.js(popText + `.value`); got != "" {
			t.Fatalf("sent, and it's still a draft: %q", got)
		}
	})
}

// A send that fails late says so without touching another item's pop-up,
// or the send that's going on there.
func TestPageALateFailureLeavesTheNextPopUpAlone(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.js(`(() => { const f = window.fetch; window.done = 0; window.fetch = async (u, o) => {
			if (!String(u).endsWith("/act")) return f(u, o);
			const first = String(u).includes("` + id + `");
			await new Promise((ok) => setTimeout(ok, first ? 900 : 3000));
			if (first) window.done++;
			return new Response('{"error":"not that one"}', { status: 409 });
		}; })()`)
		b.popUp()
		b.typeText("First")
		b.js(`document.querySelector("#ds-send").click()`)
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.js(another)
		b.js(popText + `.focus()`)
		b.typeText("Second")
		b.js(`document.querySelector("#ds-send").click()`)
		b.until("the first fails", `window.done && document.querySelector("#toast").innerText.includes("not that one")`)
		time.Sleep(200 * time.Millisecond)
		if got := b.js(`document.querySelector("#ds-err").textContent + "|" + document.querySelector("#ds-send").disabled + "|" + ` + popText + `.readOnly`); got != "|true|true" {
			t.Fatalf("in the other item's pop-up, the error, and whether it's still sending: %s", got)
		}
	})
}

// Nothing under the pop-up is pressed, or changes: not by shortcuts, and
// not the buttons or the list.
func TestPageNothingChangesUnderThePopUp(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		open()
		b.popUp()
		for _, where := range []string{`document.querySelector("[data-ds-close]").focus()`, `document.activeElement.blur()`} {
			b.js(where)
			b.keys("d1xtshwa", 20*time.Millisecond)
			time.Sleep(1200 * time.Millisecond) // (typing on isn't why)
			b.keys("d", 0)
		}
		b.change(id, `options='["Delete them","Keep them"]', title='New title'`)
		st.UpsertItem(store.Item{ID: "dk-brow0002", Kind: "ask", Title: "Another", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo"})
		st.Bump()
		b.until("the rest of the item does", `document.querySelector(".sheet .sh-t").textContent === "New title"`)
		b.settle()
		const rows = `document.querySelectorAll('.row[data-id="dk-brow0002"]').length + ""`
		if got := b.js(optionsText + ` + " " + ` + rows); got != "Keep them,Delete them 0" || b.decisions(id) != "" {
			t.Fatalf("under the pop-up: %s, and it was acted on: %q", got, b.decisions(id))
		}
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.until("the buttons catch up", optionsText+` === "Delete them,Keep them"`)
		if strings.HasSuffix(t.Name(), "/overlay") {
			b.until("and the list", rows+` === "1"`)
		}
	})
}

// The Ask button, and who it offers, follow the item.
func TestPageOffersWhoCanTakeIt(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		const btn = `document.querySelector(".sheet .sh-h [data-ask-agent]")`
		open()
		b.until("it's there", btn)
		b.change(id, `source='email', kind='email'`) // email isn't set up here, so nobody may take it
		b.until("it goes", `!`+btn)
		b.keys("a", 0)
		if b.js(`window.docketDictate.isOpen()`) != "false" {
			t.Error("a still opens the pop-up")
		}
		b.change(id, `source='cli', kind='ask'`)
		b.until("it's back", btn)
		b.helper(id)
		b.e.s.st.AddTalk(store.Talk{ID: "ask-offers00001", ItemID: id, Who: "you", Via: "help-aaaaaaaa", Text: "Why?", Status: store.AskAnswered})
		b.until("there's another to ask", `document.querySelector(".sheet").dataset.targets.includes("help-aaaaaaaa")`)
		b.popUp()
		if got := b.js(offered); got != "help-aaaaaaaa,new" {
			t.Errorf("offered %s", got)
		}
	})
}

// An answer is new until you've looked at it: not in a tab you aren't
// looking at, nor when you scroll straight past. Opened over the list, its
// item starts there.
func TestPageWhenAnAnswerIsSeen(t *testing.T) {
	const talkTop = `document.querySelector('.sheet [data-part="talk"]').getBoundingClientRect().top`
	t.Run("hidden-tab", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			b.e.s.st.DB.Exec(`UPDATE talk SET status='answered'`)
			open()
			b.js(`window.away = true; Object.defineProperty(document, "hidden", { configurable: true, get: () => window.away })`)
			b.e.s.st.Bump()
			b.js(`window.away = false`)
			b.answer(id, "ans-hidden00001", "A short answer.")
			b.until("it's there", `document.querySelector(".sheet .tk-ag.new")`)
			b.js(`window.away = true`)
			b.js(`document.querySelector(".sheet .tk-ag.new").scrollIntoView({ block: "center" })`)
			time.Sleep(2500 * time.Millisecond)
			if n := b.unseen(id); n != 1 {
				t.Fatalf("in a hidden tab, %d answers are new", n)
			}
			b.js(`window.away = false`)
			for end := time.Now().Add(8 * time.Second); b.unseen(id) > 0 && time.Now().Before(end); {
				time.Sleep(100 * time.Millisecond)
			}
			if n := b.unseen(id); n != 0 {
				t.Fatalf("once you look, %d answers are new", n)
			}
		})
	})
	t.Run("scrolled-past", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			b.e.s.st.DB.Exec(`UPDATE talk SET status='answered'`)
			b.change(id, `body=?`, strings.Repeat("A paragraph of the item to read.\n\n", 60))
			open()
			b.answer(id, "ans-past0000001", "A short answer.")
			b.until("it's there, further down", `document.querySelector(".sheet .tk-ag.new") && `+talkTop+` > innerHeight`)
			b.js(`document.querySelector(".sheet .tk-ag.new").scrollIntoView({ block: "center" })`)
			time.Sleep(400 * time.Millisecond)
			b.js(`document.querySelector(".sheet .sh-t").scrollIntoView({ block: "center" })`)
			time.Sleep(2 * time.Second)
			if n := b.unseen(id); n != 1 {
				t.Fatalf("scrolled straight past, and %d answers are new", n)
			}
		})
	})
	t.Run("opened-for-it", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			if strings.HasSuffix(t.Name(), "/page") {
				t.Skip("only over the list")
			}
			b.e.s.st.DB.Exec(`UPDATE talk SET status='answered'`)
			b.change(id, `body=?`, strings.Repeat("A paragraph of the item to read.\n\n", 60))
			b.answer(id, "ans-opens000001", "The answer.")
			open()
			var top float64
			if fmt.Sscan(b.js(talkTop), &top); top <= 0 || top > 450 {
				t.Fatalf("the conversation starts at %.0f", top)
			}
		})
	})
}

// What you're reading stays where it is even when that's what changed.
func TestPageKeepsYourPlaceInWhatChanged(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		long := strings.Repeat("A paragraph of the item to read.\n\n", 60)
		b.change(id, `body=?`, long)
		open()
		const box = `(document.querySelector(".sheet-page") ? document.scrollingElement : document.querySelector(".sheet .sh-b"))`
		b.js(box + `.scrollTop = 900`)
		b.change(id, `body=?`, long+"And one more at the end.")
		b.until("it changes", `document.querySelector('.sheet [data-part="body"]').innerText.includes("one more")`)
		var at float64
		if fmt.Sscan(b.js(box+`.scrollTop`), &at); at < 890 || at > 910 {
			t.Fatalf("it was at 900, and it's at %.0f", at)
		}
	})
}

// Try again leaves you where you are: nothing is left waiting, and the item
// stays in the list.
func TestPageTryAgainStaysPut(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		st.DB.Exec(`UPDATE talk SET status='answered'`)
		b.helper(id)
		st.DB.Exec(`UPDATE helpers SET status='failed'`)
		st.AddTalk(store.Talk{ID: "ask-failed00001", ItemID: id, Who: "you", Via: "help-aaaaaaaa", Text: "Why?", Status: store.AskFailed, Error: "it stopped", SentAt: 1})
		open()
		b.js(`(() => { window.left = 0; const row = document.querySelector('.rw[data-id="` + id + `"]'); if (row) new MutationObserver(() => { if (/leaving|gone-/.test(row.className)) window.left++; }).observe(row, { attributes: true }); })()`)
		b.js(`document.querySelector(".sheet [data-ask-retry]").click()`)
		b.until("it's asked again", `!document.querySelector(".sheet [data-ask-retry]")`)
		b.settle()
		if got := b.js(`document.querySelector(".sheet").classList.contains("busy") + " " + window.left`); got != "false 0" {
			t.Fatalf("the sheet's busy, and its row left: %s", got)
		}
		b.click(`.sheet [data-option="0"]`)
		b.until("you can go on and answer", saysItsSent)
	})
}

// An answer whose start has only been on screen under the pop-up is still
// new. Once the pop-up has closed over it, it's been seen.
func TestPageAnAnswerUnderThePopUpIsStillNew(t *testing.T) {
	for _, scrollOn := range []bool{true, false} {
		t.Run(fmt.Sprintf("scroll-on-%v", scrollOn), func(t *testing.T) {
			inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
				b.e.s.st.DB.Exec(`UPDATE talk SET status='answered'`)
				b.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 375, "height": 740, "deviceScaleFactor": 2, "mobile": false})
				open()
				b.js(`document.querySelector('.sheet [data-part="talk"]').scrollIntoView({ block: "start" })`)
				b.popUp()
				b.answer(id, "ans-00000000002", strings.Repeat("A long answer, one paragraph of many.\n\n", 60))
				b.until("it's there, under the pop-up", `document.querySelector(".sheet .tk-ag.new")`)
				const start = `document.querySelector(".sheet .tk-ag.new .tk-h").getBoundingClientRect()`
				b.js(`document.querySelector(".sheet .tk-ag.new .tk-h").scrollIntoView({ block: "center" })`)
				b.until("its start is on screen", start+`.top > 0 && `+start+`.bottom < innerHeight`)
				time.Sleep(1500 * time.Millisecond)
				if n := b.unseen(id); n != 1 {
					t.Fatalf("under the pop-up, %d answers are new", n)
				}
				if scrollOn {
					b.js(`document.querySelector(".sheet .tk-ag.new").scrollIntoView({ block: "end" })`)
					b.until("its start isn't on screen", start+`.bottom < 0`)
				}
				b.js(`document.querySelector("[data-ds-close]").click()`)
				time.Sleep(2500 * time.Millisecond)
				want := 0
				if scrollOn {
					want = 1
				}
				if n := b.unseen(id); n != want {
					t.Fatalf("after it closed, %d answers are new, want %d", n, want)
				}
			})
		})
	}
}

// A reply that can't go yet says so, and your words stay.
func TestPageAReplyWhileSomethingElseIsSent(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		st.AddTalk(store.Talk{ID: "ask-failed00001", ItemID: id, Who: "you", Via: "help-aaaaaaaa", Text: "Why?", Status: store.AskFailed, Error: "it stopped", SentAt: 1})
		st.DB.Exec(`INSERT INTO helpers(id, item_id, status, created_at, updated_at) VALUES ('help-aaaaaaaa', ?, 'failed', 1, 1)`, id)
		open()
		b.slowly("/act", 1500)
		b.click(".sheet [data-reply-open]")
		b.typeText("my answer")
		b.js(`document.querySelector(".sheet [data-ask-retry]").click()`)
		b.until("it's on its way", `window.came`)
		b.js(replyBox + `.focus()`)
		b.enter()
		b.until("it says to wait", `document.body.innerText.includes("Still sending something else")`)
		if it, _, _ := st.GetItem(id); it.Answer != "" || b.js(replyBox+`.value`) != "my answer" {
			t.Fatalf("answered %q, and the box has %q", it.Answer, b.js(replyBox+`.value`))
		}
	})
}

// A refusal for one item doesn't change another one's buttons under your
// pointer, or stop you answering it.
func TestPageARefusalIsItsOwnItems(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		if strings.HasSuffix(t.Name(), "/page") {
			t.Skip("only over the list can another item be opened")
		}
		const other = "dk-brow0002"
		b.realTime()
		b.e.s.st.UpsertItem(store.Item{ID: other, Kind: "ask", Status: "open", Title: "Other one?", Body: "Pick.", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo", Options: []string{"Keep them", "Delete them"}})
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText(someWords)
		b.change(id, newQuestion)
		b.slowly(id+"/act", 2000)
		b.click(`.sheet [data-option="0"]`)
		b.until("it's on its way", `window.came`)
		b.js(openOver(other))
		b.until("the other opens", `document.querySelector(".sheet[data-id=`+other+`] .dock") && !document.querySelector(".sheet").inert`)
		time.Sleep(500 * time.Millisecond)
		x, y := b.at(`.sheet [data-option="0"]`)
		b.pointer("mouseMoved", x, y, 0)
		b.change(other, `options='["Delete them","Keep them"]'`)
		said := false
		for i := 0; i < 80 && !said; i++ {
			b.pointer("mouseMoved", x+float64(i%3), y, 0)
			time.Sleep(50 * time.Millisecond)
			said = b.js(saysChanged) == "true"
		}
		for i := range 20 { // and on for a second
			b.pointer("mouseMoved", x+float64(i%3), y, 0)
			time.Sleep(50 * time.Millisecond)
		}
		if got := b.js(optionsText); !said || got != "Keep them,Delete them" {
			t.Fatalf("refused: %v, and the buttons under your pointer are %s", said, got)
		}
		b.pointer("mousePressed", x, y, 1)
		b.pointer("mouseReleased", x, y, 1)
		b.until("that choice is refused: it isn't what's on the button any more", `document.body.innerText.includes("the options changed")`)
		if it, _, _ := b.e.s.st.GetItem(other); it.Answer != "" {
			t.Fatalf("chose %q", it.Answer)
		}
	})
}

// Words added in a box that has taken the place of the one that's being
// sent aren't forgotten with it: a reply's, and changes to a draft.
func TestPageKeepsWordsAddedInANewBox(t *testing.T) {
	t.Run("reply", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			if strings.HasSuffix(t.Name(), "/page") {
				t.Skip("leaving the page drops the request's result")
			}
			b.e.s.st.DB.Exec(`UPDATE items SET options='[]'`)
			open()
			b.js(`(() => { const f = window.fetch; window.fetch = async (u, o) => { const act = String(u).endsWith("/act"); if (act) await new Promise((ok) => setTimeout(ok, 2500)); const r = await f(u, o); if (act) window.came = r.status; return r; }; })()`)
			b.js(replyBox + `.focus()`)
			b.typeText("Use run 7")
			b.enter()
			b.js(`document.querySelector(".sheet [data-back]").click()`)
			b.until("closed", `!document.querySelector(".sheet")`)
			b.js(openOver(id))
			b.until("open again, with your words", `document.querySelector(".sheet .dock") && `+replyBox+`?.value === "Use run 7"`)
			b.js(`{ const x = ` + replyBox + `; x.focus(); x.setSelectionRange(99, 99); }`)
			b.typeText(", and tell me when it's done")
			b.until("it got there", `window.came === 200`)
			b.settle()
			it, _, _ := b.e.s.st.GetItem(id)
			if kept := b.js(`sessionStorage.getItem("docket.words.` + id + `.dk-answer") || ""`); it.Answer != "Use run 7" || !strings.Contains(kept, "tell me") {
				t.Fatalf("sent %q, kept %q", it.Answer, kept)
			}
		})
	})
	t.Run("changes", func(t *testing.T) {
		for _, view := range []string{"overlay", "page"} {
			t.Run(view, func(t *testing.T) {
				e, f, _, th := replyEnv(t)
				f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
				if err := e.s.st.QueueDraft(th.ID, "draft", ""); err != nil {
					t.Fatal(err)
				}
				e.runDrafts()
				b := newBrowser(t, e)
				b.show(view, th.ItemID)
				const box = `document.querySelector('.sheet [data-part="dk-revise"] textarea')`
				b.js(`(() => { const f = window.fetch; window.fetch = async (u, o) => { const r = await f(u, o); if (String(u).endsWith("/revise")) { window.came = r.status; await new Promise((ok) => setTimeout(ok, 800)); } return r; }; })()`)
				b.click(".sheet [data-email-revise-open]")
				b.typeText("shorter please")
				b.click(`.sheet [data-part="dk-revise"] .send`)
				b.until("the server has it", `window.came === 200`)
				b.js(box + `.focus()`)
				b.typeText(", and mention Friday")
				time.Sleep(1500 * time.Millisecond)
				if kept := b.js(`sessionStorage.getItem("docket.words.` + th.ItemID + `.dk-revise") || ""`); !strings.Contains(kept, "Friday") {
					t.Fatalf("what you added while it was sent is gone: kept %q", kept)
				}
			})
		}
	})
}

// Words you put away never go with a choice, even when they've been in a
// box that can't be put away meanwhile.
func TestPagePutAwayWordsStayPutAway(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText("not for you")
		b.click(".sheet [data-reply-x]")
		b.change(id, `options='[]'`)
		b.until("the box shows, with them", replyBox+`?.value === "not for you" && !`+replyBox+`.form.hidden`)
		b.keys("r", 0)
		b.until("you're in it", `document.activeElement === `+replyBox)
		b.js(`document.activeElement.blur()`)
		b.change(id, `options='["Keep them","Delete them"]'`)
		b.until("it's put away again, with them", `document.querySelector(".sheet [data-option]") && `+replyBox+`.form.hidden && `+replyBox+`.value === "not for you"`)
		b.settle()
		b.click(`.sheet [data-option="0"]`)
		b.until("it's sent", saysItsSent)
		if it, _, _ := b.e.s.st.GetItem(id); it.Answer != "Chose: Keep them." {
			t.Fatalf("sent %q", it.Answer)
		}
	})
}

// If showing the change fails, the 2 seconds start when it does show.
func TestPageALateChangeIsLookedAtToo(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		b.realTime()
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText(someWords)
		b.fail.Store(true)
		b.change(id, newQuestion)
		b.js(`new MutationObserver(() => {
			if (!window.pressed && ` + showsNew + `) { window.pressed = true; setTimeout(() => { document.querySelector('.sheet [data-option="0"]').click(); window.tried = true; }, 250); }
		}).observe(document.body, { subtree: true, childList: true })`)
		b.js(`document.querySelector('.sheet [data-option="0"]').click()`)
		b.until("it's refused", saysChanged)
		time.Sleep(500 * time.Millisecond)
		b.fail.Store(false)
		b.until("a later update shows it, and you press at once", `window.tried`)
		time.Sleep(time.Second)
		if it, _, _ := b.e.s.st.GetItem(id); it.Answer != "" {
			t.Fatalf("sent, without time to look: %q", it.Answer)
		}
		time.Sleep(1500 * time.Millisecond)
		b.js(`document.querySelector('.sheet [data-option="0"]').click()`)
		b.until("after that, it's sent", saysItsSent)
	})
}

// While something's being sent, the microphone is off too: the pop-up closes
// when that's done, which would cut off what you're saying, and send it.
func TestPageNothingRecordsWhileSomethingIsSent(t *testing.T) {
	asked := func(e *env) (n, dictated int) {
		for range 3 {
			e.s.ideasTick(e.ctx)
		}
		talk, _ := e.s.st.TalkOn("dk-brow0001")
		for _, m := range talk {
			if m.Who == "you" {
				n++
			}
		}
		ds, _ := e.s.st.RecentDictations(0)
		return n, len(ds)
	}
	sent := func(b *browser) {
		b.typeText("Which runs are old?")
		b.cmdEnter()
		b.until("it's on its way", `window.came`)
	}
	closed := popTitle + `.includes("closed")`
	t.Run("pressed-meanwhile", func(t *testing.T) {
		e, b := dictating(t)
		b.slowly("/act", 1500)
		b.popUp()
		sent(b)
		if b.js(`document.querySelector("#ds-rec").disabled`) != "true" {
			t.Error("the microphone looks as if it can be pressed")
		}
		b.js(`{ const m = document.querySelector("#ds-rec"); m.disabled = false; m.click(); }`)
		b.until("it's sent", closed)
		b.settle()
		if n, d := asked(e); n != 1 || d != 0 {
			t.Fatalf("%d questions, %d dictations", n, d)
		}
		b.popUp()
		b.click("#ds-rec")
		b.until("it works in the next one", recording)
	})
	for _, held := range []string{"micHeld", "recHeld"} { // pressed before, and slow to open
		t.Run(held, func(t *testing.T) {
			e, b := dictating(t)
			b.slowly("/act", 1500)
			b.popUp()
			b.js(`window.` + held + ` = true`)
			b.click("#ds-rec")
			b.until("it's opening", `window.waits`)
			b.js(popText + `.focus()`)
			sent(b)
			b.js(`window.` + held + ` = false`)
			b.until("it's open", `!window.waits`)
			if b.soon(recording) {
				t.Error("it's recording")
			}
			b.until("it's sent", closed)
			b.settle()
			if n, d := asked(e); n != 1 || d != 0 {
				t.Fatalf("%d questions, %d dictations", n, d)
			}
		})
	}
	t.Run("failed", func(t *testing.T) {
		_, b := dictating(t)
		b.popUp()
		b.js(`{ const f = window.fetch; window.fetch = async (u, o) => { if (String(u).endsWith("/act")) throw new Error("no"); return f(u, o); }; }`)
		b.typeText("Which runs are old?")
		b.cmdEnter()
		b.until("it says so", `document.querySelector("#ds-err").textContent`)
		b.click("#ds-rec")
		b.until("the microphone is back on", recording)
	})
}

// What you type while your words are being made out goes after them.
func TestPageWordsTypedWhileTranscribing(t *testing.T) {
	for before, want := range map[string]string{"": "DELETE THE OLD RUNS\n\nand keep run 7", "  About these:": "About these:\n\nDELETE THE OLD RUNS\n\nand keep run 7"} {
		t.Run("after-"+strings.Trim(strings.ReplaceAll(before, " ", "-"), "-:"), func(t *testing.T) {
			_, b := dictating(t)
			b.js(`window.wordsHeld = true`)
			b.record(true)
			b.js(popText + `.focus()`)
			b.typeText(before)
			b.click("#ds-rec")
			b.until("its words are on their way", `window.waits`)
			b.js(popText + `.focus()`)
			b.typeText(" and keep run 7")
			b.js(`window.wordsHeld = false`)
			b.until("they came", `window.came`)
			b.settle()
			if got := b.js(popText + `.value`); got != want {
				t.Errorf("it says %q, want %q", got, want)
			}
		})
	}
}

// Nothing over an answer lets it count as seen: not the list of shortcuts,
// a note, or a picture. Once it's gone, it does.
func TestPageAnAnswerUnderSomethingIsStillNew(t *testing.T) {
	for what, over := range map[string]string{
		"help":    `document.querySelector(".help")`,
		"note":    `document.querySelector("#nscrim")`,
		"picture": `document.querySelector("#lb")`,
	} {
		t.Run(what, func(t *testing.T) {
			inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
				b.e.s.st.DB.Exec(`UPDATE talk SET status='answered'`)
				open()
				b.js(`document.querySelector('.sheet [data-part="talk"]').scrollIntoView({ block: "center" })`)
				if what == "help" {
					b.keys("?", 0)
				} else {
					b.js(over + `.hidden = false`)
				}
				b.until("it's covered", `!`+over+`.hidden`)
				b.answer(id, "ans-covered0001", "A short answer.")
				b.until("it's there", `document.querySelector(".sheet .tk-ag.new")`)
				time.Sleep(2500 * time.Millisecond)
				if n := b.unseen(id); n != 1 {
					t.Fatalf("covered the whole time, and %d answers are new", n)
				}
				if what == "help" {
					b.keys("?", 0)
				} else {
					b.js(over + `.hidden = true`)
				}
				b.js(`document.querySelector(".sheet .tk-ag").scrollIntoView({ block: "center" })`)
				for end := time.Now().Add(8 * time.Second); b.unseen(id) > 0 && time.Now().Before(end); {
					time.Sleep(100 * time.Millisecond)
				}
				if n := b.unseen(id); n != 0 {
					t.Fatalf("once it's gone, %d answers are new", n)
				}
			})
		})
	}
}

// The same once the changes you asked for to a draft have been sent.
func TestPageTypingOnAfterAskingForChanges(t *testing.T) {
	for _, view := range []string{"overlay", "page"} {
		t.Run(view, func(t *testing.T) {
			e, f, _, th := replyEnv(t)
			f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
			if err := e.s.st.QueueDraft(th.ID, "draft", ""); err != nil {
				t.Fatal(err)
			}
			e.runDrafts()
			b := newBrowser(t, e)
			b.show(view, th.ItemID)
			b.slowly("/revise", 1600)
			b.click(".sheet [data-email-revise-open]")
			b.keys("shorter please", 5*time.Millisecond)
			b.cmdEnter()
			b.until("the server has it", `window.came`)
			b.until("its box is gone", `(() => { const f = document.querySelector('.sheet [data-part="dk-revise"]'); return document.readyState === "complete" && document.querySelector(".sheet .dock") && (!f || f.hidden); })()`)
			b.keys("dxt and more", 50*time.Millisecond)
			b.settle()
			if got := b.decisions(th.ItemID); got != "" {
				t.Fatalf("typing on acted on the reply: %s", got)
			}
		})
	}
}

// Someone who works by keyboard, and presses a shortcut again because it did
// nothing, isn't still typing.
func TestPageAShortcutPressedAgainWorks(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.slowly("/act", 100)
		b.popUp()
		b.keys("Is it ok?", 5*time.Millisecond)
		b.cmdEnter()
		b.until("it closes", popTitle+`.includes("closed")`)
		for n := 0; n < 6 && b.decisions(id) == ""; n++ {
			b.keys("d", 700*time.Millisecond)
		}
		if got := b.decisions(id); got != "done " {
			t.Fatalf("pressed every 700 ms: %q", got)
		}
	})
}

// press presses a key that isn't a letter or a digit. (With text, it types
// that.)
func (b *browser) press(key, code, text string, vk, modifiers int) {
	down := map[string]any{"type": "keyDown", "key": key, "code": code, "windowsVirtualKeyCode": vk, "modifiers": modifiers}
	if text != "" {
		down["text"] = text
	}
	b.call("Input.dispatchKeyEvent", down)
	b.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key, "code": code, "windowsVirtualKeyCode": vk})
}

// slowStorage makes the browser's storage take ms longer.
func (b *browser) slowStorage(ms int) {
	b.js(fmt.Sprintf(`Object.defineProperty(IDBTransaction.prototype, "oncomplete", { set(f) { this.addEventListener("complete", (e) => setTimeout(() => f(e), %d)); } }); 1`, ms))
}

// asked is what's been asked about dictating's item.
func asked(t *testing.T, e *env) (out []string) {
	t.Helper()
	for range 4 {
		time.Sleep(300 * time.Millisecond)
		e.s.ideasTick(e.ctx)
	}
	talk, _ := e.s.st.TalkOn("dk-brow0001")
	for _, m := range talk {
		if m.Who == "you" {
			out = append(out, m.Text)
		}
	}
	return out
}

// What you said is never left out: Send waits for it to be in the box, and a
// look for it that fails isn't the last. Sent, it's all there, once.
func TestPageSendWaitsForWhatYouSaid(t *testing.T) {
	const looked = `/^\/dictation\/dict-[a-z0-9]+$/.test(String(u)) && !(o && o.method === "POST")`
	for how, meanwhile := range map[string]string{
		"held":   `window.wordsHeld = true`,
		"failed": `{ const f = window.fetch; window.lost = 0; window.fetch = async (u, o) => { if (window.lost < 2 && ` + looked + `) { window.lost++; throw new TypeError("no"); } return f(u, o); }; }`,
	} {
		t.Run(how, func(t *testing.T) {
			e, b := dictating(t)
			b.js(meanwhile)
			b.record(true)
			b.click("#ds-rec")
			b.js(popText + `.focus()`)
			b.typeText("but keep run 7")
			if how == "held" {
				b.until("its words are ready", `window.waits`)
				b.click("#ds-send")
				b.until("it says why not", `document.querySelector("#ds-err").textContent.includes("isn't here yet")`)
				b.js(`window.wordsHeld = false`)
			}
			b.until("its words are here", popText+`.value === "DELETE THE OLD RUNS\n\nbut keep run 7"`)
			b.click("#ds-send")
			b.until("it's sent", popTitle+`.includes("closed")`)
			if got := asked(t, e); len(got) != 1 || got[0] != "DELETE THE OLD RUNS\n\nbut keep run 7" {
				t.Fatalf("asked %q", got)
			}
		})
	}
	t.Run("sent as soon as it can be", func(t *testing.T) {
		e, b := dictating(t)
		b.record(true)
		b.click("#ds-rec")
		b.js(popText + `.focus()`)
		b.typeText("but keep run 7")
		for range 40 {
			if b.js(popTitle+`.includes("closed")`) == "true" {
				break
			}
			b.js(`document.querySelector("#ds-send").click()`)
			time.Sleep(50 * time.Millisecond)
		}
		if got := asked(t, e); len(got) != 1 || got[0] != "DELETE THE OLD RUNS\n\nbut keep run 7" {
			t.Fatalf("asked %q", got)
		}
	})
}

// What you change while your words are being made out stays changed.
func TestPageEditsWhileTranscribingStay(t *testing.T) {
	for edited, want := range map[string]string{
		"Look at run 12":           "Look at run 12\n\nDELETE THE OLD RUNS",
		"Look at run 1 and then 2": "Look at run 1\n\nDELETE THE OLD RUNS\n\nand then 2",
		"Check run 1":              "Check run 1\n\nDELETE THE OLD RUNS",
		"":                         "DELETE THE OLD RUNS",
		"Look at run 1":            "Look at run 1\n\nDELETE THE OLD RUNS",
	} {
		t.Run(strings.ReplaceAll("to "+edited, " ", "-"), func(t *testing.T) {
			_, b := dictating(t)
			b.js(`window.wordsHeld = true`)
			b.record(true)
			b.js(popText + `.focus()`)
			b.typeText("Look at run 1")
			b.click("#ds-rec")
			b.until("its words are ready", `window.waits`)
			b.js(fmt.Sprintf(`%s.value = %q; window.wordsHeld = false`, popText, edited))
			b.until("they're here", popText+`.value.includes("DELETE")`)
			if got := b.js(popText + `.value`); got != want {
				t.Errorf("it says %q, want %q", got, want)
			}
		})
	}
}

// On slow storage, stopping takes a while. A second press meanwhile does
// nothing, and what you've opened since isn't touched.
func TestPageStoppingSlowly(t *testing.T) {
	for _, button := range []string{"#ds-send", "#ds-rec"} {
		t.Run("pressed twice/"+button[1:], func(t *testing.T) {
			e, b := dictating(t)
			b.js(`{ window.mics = 0; const g = navigator.mediaDevices.getUserMedia; navigator.mediaDevices.getUserMedia = async (o) => { const s = await g(o); window.mics++; return { getTracks: () => [{ stop() { window.mics--; } }], getAudioTracks: s.getAudioTracks }; }; }`)
			b.slowStorage(100)
			b.record(button == "#ds-rec")
			b.js(popText + `.focus()`)
			b.typeText("Typed too.")
			b.js(fmt.Sprintf(`{ const x = document.querySelector(%q); x.click(); setTimeout(() => x.click(), 60); }`, button))
			time.Sleep(2500 * time.Millisecond)
			if b.js(recording) == "true" || b.js(`window.mics`) != "0" {
				t.Errorf("it's recording again: microphones on: %s", b.js(`window.mics`))
			}
			if button == "#ds-send" {
				if got := asked(t, e); len(got) != 1 || got[0] != "Typed too.\n\nDELETE THE OLD RUNS" {
					t.Errorf("asked %q", got)
				}
			} else if ds, _ := e.s.st.RecentDictations(0); len(ds) != 1 {
				t.Errorf("%d dictations", len(ds))
			}
		})
	}
	t.Run("paused, then sent twice, then the microphone", func(t *testing.T) { // the screen locked
		e, b := dictating(t)
		b.record(false)
		b.js(`window.locked = true`)
		b.until("it's paused", `document.querySelector("#ds-msg").textContent.startsWith("Paused")`)
		b.slowStorage(100)
		b.js(`window.ends = 0; { const f = window.fetch; window.fetch = (u, o) => { if (String(u).endsWith("/finish")) window.ends++; return f(u, o); }; }`)
		b.js(`window.locked = window.recorded = false; new MutationObserver(() => { window.recorded ||= ` + recording + `; }).observe(document.querySelector("#ds-rec"), { attributes: true })`)
		b.js(`{ const x = document.querySelector("#ds-send"); x.click(); x.click(); setTimeout(() => document.querySelector("#ds-rec").click(), 30); }`)
		b.until("it's sent", popTitle+`.includes("closed")`)
		b.settle()
		if ds, _ := e.s.st.RecentDictations(0); b.js(`window.recorded`) == "true" || len(ds) != 1 {
			t.Errorf("another recording started: %d dictations", len(ds))
		}
		if got := asked(t, e); len(got) != 1 || got[0] != "DELETE THE OLD RUNS" || b.js(`String(window.ends)`) != "1" {
			t.Errorf("asked %q, finished %s times", got, b.js(`String(window.ends)`))
		}
	})
	t.Run("closed, and another opened", func(t *testing.T) {
		e, b := dictating(t)
		b.slowStorage(100)
		b.record(true)
		b.js(`document.querySelector("#ds-rec").click(); setTimeout(() => { document.querySelector("[data-ds-close]").click(); ` + another + `; }, 40)`)
		b.until("the other's open", `document.querySelector("#ds-it").textContent === "Another item"`)
		b.js(popText + `.focus()`)
		b.typeText("Mine")
		b.until("the first is saved", `document.body.innerText.includes("it's on the Ideas page")`)
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if ds, _ := e.s.st.RecentDictations(0); len(ds) == 1 && ds[0].Status == store.DictDraft {
				break
			}
		}
		b.settle()
		if got := b.js(`document.querySelector("#ds-it").textContent + ": " + ` + popText + `.value + " / " + document.querySelector("#ds-rec").disabled`); got != "Another item: Mine / false" {
			t.Errorf("the other item's pop-up: %s", got)
		}
		if got := asked(t, e); len(got) != 0 {
			t.Errorf("asked %q", got)
		}
	})
}

// While a checked dictation is sent, nothing can be typed or said. If that
// fails, it can be, and sent again. If you close it first, it isn't called a
// draft.
func TestPageACheckedDictationIsSent(t *testing.T) {
	checked := func(t *testing.T) (*env, *browser) {
		e, b := dictating(t)
		b.record(true)
		b.click("#ds-rec")
		b.until("its words are here", popText+`.value === "DELETE THE OLD RUNS"`)
		return e, b
	}
	const state = `[document.querySelector("#ds-send").disabled, ` + popText + `.readOnly, document.querySelector("#ds-rec").disabled].join()`
	t.Run("failed", func(t *testing.T) {
		e, b := checked(t)
		b.js(`{ const f = window.fetch; window.fails = true; window.fetch = async (u, o) => { if (window.fails && String(u).endsWith("/do/send")) { window.came = 1; await new Promise((ok) => setTimeout(ok, 1500)); throw new Error("no"); } return f(u, o); }; }`)
		b.click("#ds-send")
		b.until("it's on its way", `window.came`)
		if got := b.js(state); got != "true,true,true" {
			t.Errorf("while it's sent: %s", got)
		}
		b.until("it says so", `document.querySelector("#ds-err").textContent`)
		if got := b.js(state); got != "false,false,false" {
			t.Errorf("once it's failed: %s", got)
		}
		b.js(popText + `.focus()`)
		b.typeText(" now")
		b.js(`window.fails = false`)
		b.click("#ds-send")
		b.until("it's sent", popTitle+`.includes("closed")`)
		if got := asked(t, e); len(got) != 1 || got[0] != "DELETE THE OLD RUNS now" {
			t.Fatalf("asked %q", got)
		}
	})
	t.Run("closed meanwhile", func(t *testing.T) {
		_, b := checked(t)
		b.slowly("/do/send", 1000)
		b.click("#ds-send")
		b.until("it's on its way", `window.came`)
		b.js(`window.said = ""; new MutationObserver(() => { window.said += document.querySelector("#toast-t").textContent; }).observe(document.body, { subtree: true, childList: true, characterData: true, attributes: true })`)
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.until("it's sent", `document.body.innerText.includes("Asked. The answer")`)
		if got := b.js(`window.said`); strings.Contains(got, "draft") {
			t.Errorf("it said %q", got)
		}
	})
}

// A focused button keeps its own Space, right after typing too.
func TestPageSpaceOnAButtonAfterTyping(t *testing.T) {
	tabTo := func(t *testing.T, b *browser, button string) {
		t.Helper()
		for n := 0; n < 5 && b.js(`document.activeElement.matches("`+button+`")`) != "true"; n++ {
			b.press("Tab", "Tab", "", 9, 0)
			time.Sleep(100 * time.Millisecond)
		}
		if b.js(`document.activeElement.matches("`+button+`")`) != "true" {
			t.Fatalf("can't get to it: on %s", b.js(`document.activeElement.outerHTML.slice(0, 200)`))
		}
		b.press(" ", "Space", " ", 32, 0)
	}
	t.Run("reply", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			b.still()
			open()
			b.click(".sheet [data-reply-open]")
			b.keys("ok", 10*time.Millisecond)
			tabTo(t, b, ".sheet .ans .send")
			b.until("it's sent", `document.body.innerText.includes("Sent")`)
			if it, _, _ := b.e.s.st.GetItem(id); it.Answer != "ok" {
				t.Fatalf("sent %q", it.Answer)
			}
		})
	})
	t.Run("note", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			b.still()
			open()
			b.keys("w", 0)
			b.until("the note opens", `!document.querySelector("#nscrim").hidden`)
			b.js(`document.querySelector("#note-ta").focus()`)
			b.keys("no", 10*time.Millisecond)
			tabTo(t, b, "#note .pri")
			for end := time.Now().Add(8 * time.Second); b.decisions(id) == "" && time.Now().Before(end); {
				time.Sleep(50 * time.Millisecond)
			}
			if got := b.decisions(id); got != "noise " {
				t.Fatalf("decisions: %q", got)
			}
		})
	})
}

// Shift, on its way to a shortcut, isn't typing. Nor does the wait start
// again on the next page once a shortcut has worked.
func TestPageShortcutsComeBack(t *testing.T) {
	ask := func(b *browser) {
		b.slowly("/act", 100)
		b.popUp()
		b.keys("Is it ok?", 5*time.Millisecond)
		b.cmdEnter()
		b.until("it closes", popTitle+`.includes("closed")`)
	}
	const helpUp = `!document.querySelector(".help").hidden`
	t.Run("shift", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			open()
			ask(b)
			for n := 0; n < 5 && b.js(helpUp) != "true"; n++ {
				b.call("Input.dispatchKeyEvent", map[string]any{"type": "rawKeyDown", "key": "Shift", "code": "ShiftLeft", "windowsVirtualKeyCode": 16, "modifiers": 8})
				time.Sleep(60 * time.Millisecond)
				b.press("?", "Slash", "?", 191, 8)
				time.Sleep(640 * time.Millisecond)
			}
			if b.js(helpUp) != "true" {
				t.Fatal("? pressed every 700 ms never works")
			}
		})
	})
	t.Run("next-page", func(t *testing.T) {
		inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
			open()
			ask(b)
			time.Sleep(1200 * time.Millisecond)
			b.keys("?", 0)
			b.until("a shortcut works", helpUp)
			b.call("Page.navigate", map[string]any{"url": b.url + "/stash"})
			b.until("the next page", `location.pathname === "/stash" && document.readyState === "complete"`)
			b.keys("?", 0)
			b.until("one works there at once", helpUp)
		})
	})
}

// The box the changes to a draft were typed in can be gone by the time
// they've been sent. They're still sent, and forgotten.
func TestPageChangesSentAfterTheirBoxHasGone(t *testing.T) {
	for _, view := range []string{"overlay", "page"} {
		t.Run(view, func(t *testing.T) {
			e, f, _, th := replyEnv(t)
			f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
			if err := e.s.st.QueueDraft(th.ID, "draft", ""); err != nil {
				t.Fatal(err)
			}
			e.runDrafts()
			b := newBrowser(t, e)
			b.show(view, th.ItemID)
			b.slowly("/revise", 2500)
			b.click(".sheet [data-email-revise-open]")
			b.typeText("shorter please")
			b.cmdEnter()
			b.until("the server has it", `window.came`)
			b.js(`document.querySelector('.sheet [data-part="dk-revise"]').remove()`)
			b.until("it says so", `document.body.innerText.includes("Asked for the changes")`)
			if got := b.js(`JSON.stringify(Object.entries(sessionStorage).filter(([k, v]) => k.includes("revise") && v.includes("shorter")))`); got != "[]" {
				t.Errorf("kept as if it hadn't been sent: %s", got)
			}
		})
	}
}

// On a small screen, the pop-up scrolls, so you can get to all of it.
func TestPageThePopUpFitsSideways(t *testing.T) {
	for _, size := range [][2]int{{667, 375}, {844, 390}, {375, 380}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			_, b := dictating(t)
			b.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": size[0], "height": size[1], "deviceScaleFactor": 2, "mobile": false})
			b.show("page", "dk-brow0001")
			b.popUp()
			time.Sleep(900 * time.Millisecond) // it slides in
			for _, what := range []string{"[data-ds-close]", "#ds-send"} {
				b.js(`document.querySelector("` + what + `").scrollIntoView({ block: "center" })`)
				time.Sleep(200 * time.Millisecond)
				if got := b.js(`(() => { const r = document.querySelector("` + what + `").getBoundingClientRect(), e = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2); return r.top >= 0 && r.bottom <= innerHeight && !!e && !!e.closest("` + what + `"); })()`); got != "true" {
					t.Errorf("you can't get to %s", what)
				}
			}
		})
	}
}
