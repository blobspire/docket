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
	for _, ms := range []int{100, 900} {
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
				for range 60 { // until a few keys after it closes
					b.keys("d", 20*time.Millisecond)
					if b.js(popTitle+`.includes("closed")`) == "true" {
						break
					}
				}
				b.keys("xts 1 wh2", 60*time.Millisecond)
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

// What you said about one item is never put in the pop-up of another, even
// when its words come late.
func TestPageALateTranscriptIsntAnothers(t *testing.T) {
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"text":"DELETE THE OLD RUNS"}`)
	}))
	defer whisper.Close()
	e := newEnv(t, "person = \"Cole\"\n[transcribe]\nurl = \""+whisper.URL+"/inference\"\n")
	b := newBrowser(t, e)
	st := e.s.st
	st.PatchSession("s-brow0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	st.UpsertItem(store.Item{ID: "dk-brow0001", Kind: "ask", Title: "Old runs?", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo"})
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `
		// A microphone that needs no sound hardware (a laptop with its lid
		// closed has none, nor may CI's machines).
		navigator.mediaDevices.getUserMedia = async () => ({ getTracks: () => [{ stop() {} }], getAudioTracks: () => [{ readyState: "live" }] });
		window.AudioContext = class {
			sampleRate = 16000; destination = {}; audioWorklet = { addModule: async () => { throw new Error("none"); } };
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
		const real = window.fetch; window.held = 0; window.freed = 0;
		window.fetch = async (u, o) => {
			const res = await real(u, o);
			if (/^\/dictation\/dict-[a-z0-9]+$/.test(String(u)) && !(o && o.method === "POST") && (await res.clone().json()).status === "draft") {
				window.held++;
				while (!window.free) await new Promise((r) => setTimeout(r, 20));
				window.freed++;
			}
			return res;
		};`})
	b.show("page", "dk-brow0001")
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
	defer func() { close(stop); <-done }()
	b.popUp()
	b.js(`document.querySelector("#ds-auto").checked && document.querySelector("#ds-auto").click()`)
	b.click("#ds-rec")
	b.until("it records", `document.querySelector("#ds-rec").classList.contains("on")`)
	time.Sleep(1500 * time.Millisecond)
	b.click("#ds-rec")
	b.until("its words are on their way", `window.held`)
	b.js(`document.querySelector("[data-ds-close]").click()`)
	b.js(`window.docketDictate.ask({ id: "dk-brow0002", title: "Another item", targets: [{ via: "new", label: "A new agent", detail: "" }] })`)
	b.js(popText + `.focus()`)
	b.typeText("Mine")
	b.js(`window.free = true`)
	b.until("they came", `window.freed`)
	b.settle()
	if got := b.js(`document.querySelector("#ds-it").textContent + ": " + ` + popText + `.value + " / " + document.querySelector("#ds-msg").textContent`); !strings.HasPrefix(got, "Another item: Mine / ") || strings.Contains(got, "Check it") {
		t.Fatalf("the other item's pop-up has %s", got)
	}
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
