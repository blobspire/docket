package server

import (
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// Round 6's page findings: a recording belongs to the opening of the pop-up
// it started in, and whatever happens to it later is decided there.

const (
	closePop   = `document.querySelector("[data-ds-close]").click()`
	popMsg     = `document.querySelector("#ds-msg").textContent`
	popErr     = `document.querySelector("#ds-err").textContent`
	neverStore = `Object.defineProperty(IDBTransaction.prototype, "oncomplete", { configurable: true, set() {} }); 1`
	// recordsHere: this pop-up's clock is going (another's "on" can linger).
	recordsHere = recording + ` && document.querySelector("#ds-time").textContent === "0:01"`
	// nothingHeard: the recorder runs, and hears nothing.
	nothingHeard = `window.AudioContext.prototype.createScriptProcessor = () => ({ connect() {}, disconnect() {} }); 1`
)

// askedSoon is what's been asked about dictating's item, once there are n
// questions or 15 s have passed.
func askedSoon(t *testing.T, e *env, n int) []string {
	t.Helper()
	end := time.Now().Add(15 * time.Second)
	for {
		got := asked(t, e)
		if len(got) >= n || time.Now().After(end) {
			return got
		}
	}
}

// waitDicts waits for n dictations, each in a state that's done changing.
func waitDicts(t *testing.T, e *env, n int) []store.Dictation {
	t.Helper()
	var ds []store.Dictation
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		ds, _ = e.s.st.RecentDictations(0)
		settled := len(ds) == n
		for _, d := range ds {
			if d.Status == store.DictRecording || d.Status == store.DictTranscribing {
				settled = false
			}
		}
		if settled {
			return ds
		}
	}
	t.Fatalf("dictations: %+v", ds)
	return nil
}

// 1. Closed while the microphone opens, and opened again: a tap there
// records.
func TestPageReopenedAsTheMicrophoneOpens(t *testing.T) {
	_, b := dictating(t)
	b.popUp()
	b.js(`window.micHeld = true`)
	b.click("#ds-rec")
	b.until("it's opening", `window.waits`)
	b.js(closePop)
	b.popUp()
	b.click("#ds-rec")
	b.js(`window.micHeld = false`)
	b.until("it records", recordsHere)
}

// 2. The screen locks, and while that's still being saved you close the
// pop-up and send something else: each goes where it was meant to.
func TestPagePausedThenClosedGoesOnItsOwn(t *testing.T) {
	e, b := dictating(t)
	e.s.st.UpsertItem(store.Item{ID: "dk-brow0002", Kind: "ask", Title: "Another item", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo"})
	b.record(false)
	b.slowStorage(600)
	b.js(`window.locked = true`)
	time.Sleep(400 * time.Millisecond) // it notices within 250 ms; saving takes longer
	b.js(closePop)
	b.js(another)
	b.js(popText + `.focus()`)
	b.typeText("Typed in the second one.")
	b.click("#ds-send")
	b.until("the second is sent", popTitle+`.includes("closed")`)
	if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "DELETE THE OLD RUNS" {
		t.Fatalf("asked about the first item: %q", got)
	}
	other, _ := e.s.st.TalkOn("dk-brow0002")
	if len(other) != 1 || other[0].Text != "Typed in the second one." {
		t.Fatalf("asked about the second: %+v", other)
	}
}

// 3. Closed while a recording stops on slow storage, and opened again at
// once: a tap there records.
func TestPageReopenedAsARecordingStops(t *testing.T) {
	_, b := dictating(t)
	b.record(false)
	b.slowStorage(500)
	b.click("#ds-rec")
	b.js(closePop)
	b.popUp()
	b.click("#ds-rec")
	b.until("it records", recordsHere)
}

// 4. Storage that never answers holds up only the recording it has: you're
// told so there, and what you type in the next pop-up is sent.
func TestPageStorageThatNeverAnswers(t *testing.T) {
	e, b := dictating(t)
	b.record(true)
	b.js(neverStore)
	b.click("#ds-rec")
	time.Sleep(500 * time.Millisecond)
	b.click("#ds-send")
	b.until("it says why", popErr+`.includes("Still saving")`)
	b.key("Escape")
	b.popUp()
	b.typeText("A typed question")
	b.click("#ds-send")
	b.until("it's sent", popTitle+`.includes("closed")`)
	if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "A typed question" {
		t.Fatalf("asked %q", got)
	}
}

// 5. A checked dictation ends its wait when nothing was recorded, and when
// the words take longer than ten minutes.
func TestPageACheckedDictationDoesntWaitForEver(t *testing.T) {
	t.Run("nothing recorded", func(t *testing.T) {
		e, b := dictating(t)
		b.js(nothingHeard)
		b.record(true)
		b.click("#ds-rec")
		b.until("it says so", popMsg+`.startsWith("Nothing was recorded")`)
		b.js(popText + `.focus()`)
		b.typeText("Typed instead")
		b.click("#ds-send")
		b.until("it's sent", popTitle+`.includes("closed")`)
		if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "Typed instead" {
			t.Fatalf("asked %q", got)
		}
	})
	t.Run("ten minutes", func(t *testing.T) {
		e, b := dictating(t)
		// Each second of waiting is 2 ms here, and the words take 700 looks.
		b.js(`{ const f = window.fetch; window.looks = 0; window.fetch = async (u, o) => { if (/^\/dictation\/dict-[a-z0-9]+$/.test(String(u)) && !(o && o.method === "POST") && ++window.looks < 700) return new Response('{"status":"transcribing"}'); return f(u, o); }; }
			{ const s = window.setTimeout; window.setTimeout = (f, ms, ...a) => s(f, ms === 1000 || ms === 5000 ? 2 : ms, ...a); }`)
		b.record(true)
		b.click("#ds-rec")
		b.until("its words are here", popText+`.value === "DELETE THE OLD RUNS"`)
		b.click("#ds-send")
		b.until("it's sent", popTitle+`.includes("closed")`)
		if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "DELETE THE OLD RUNS" {
			t.Fatalf("asked %q", got)
		}
	})
}

// 6. What you add to a checked question is kept when you close it, as it
// says, with its words or before they've come.
func TestPageWhatYouAddedToADraftIsKept(t *testing.T) {
	for _, when := range []string{"checking", "waiting"} {
		t.Run(when, func(t *testing.T) {
			e, b := dictating(t)
			b.js(`window.wordsHeld = ` + map[string]string{"checking": "false", "waiting": "true"}[when])
			b.record(true)
			b.click("#ds-rec")
			if when == "waiting" {
				b.until("its words are ready", `window.waits`)
			} else {
				b.until("its words are here", popText+`.value.includes("DELETE")`)
			}
			b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
			b.typeText(" BUT KEEP RUN 7")
			b.key("Escape")
			b.until("it says it's kept", `document.body.innerText.includes("Saved as a draft")`)
			b.js(`window.wordsHeld = false`)
			ds := waitDicts(t, e, 1)
			if ds[0].Status != store.DictDraft || !strings.Contains(ds[0].Text, "DELETE THE OLD RUNS") || !strings.Contains(ds[0].Text, "BUT KEEP RUN 7") {
				t.Fatalf("the draft is %s %q", ds[0].Status, ds[0].Text)
			}
		})
	}
}

// 7. Tapped again while a recording starts on slow storage: it stops, and
// nothing goes on showing it's recording.
func TestPageTappedAgainAsItStarts(t *testing.T) {
	e, b := dictating(t)
	b.js(`window.mics = 0; { const g = navigator.mediaDevices.getUserMedia; navigator.mediaDevices.getUserMedia = async (o) => { const s = await g(o); window.mics++; return s; }; }`)
	b.popUp()
	b.slowStorage(400)
	b.js(`(async () => { const r = document.querySelector("#ds-rec"); r.click(); while (!window.mics) await new Promise((ok) => setTimeout(ok, 5)); await new Promise((ok) => setTimeout(ok, 150)); r.click(); })()`)
	b.until("it's closed", popTitle+`.includes("closed")`)
	time.Sleep(1500 * time.Millisecond)
	if b.js(recording) == "true" || b.js(`document.querySelector("#dsheet").classList.contains("rec")`) == "true" {
		t.Fatal("it still shows it's recording")
	}
	b.popUp()
	time.Sleep(600 * time.Millisecond)
	if got := b.js(`document.querySelector("#ds-time").textContent + " " + ` + recording); got != "0:00 false" {
		t.Fatalf("opened again: %s", got)
	}
	if ds := waitDicts(t, e, 1); ds[0].AskItem != "dk-brow0001" {
		t.Fatalf("%+v", ds[0])
	}
}

// 8. The same question opened again while its recording stops: what you'd
// typed went with it, so it isn't there to send again.
func TestPageTheSameQuestionAgainAsItStops(t *testing.T) {
	e, b := dictating(t)
	b.popUp()
	b.typeText("About these:")
	b.key("Escape") // kept for later
	b.popUp()
	b.js(`{ const auto = document.querySelector("#ds-auto"); if (!auto.checked) auto.click(); }`)
	b.click("#ds-rec")
	b.until("it records", recording)
	time.Sleep(700 * time.Millisecond)
	b.slowStorage(500)
	b.click("#ds-rec")
	b.key("Escape")
	b.popUp()
	if got := b.js(popText + `.value + " " + ` + recording); got != " false" {
		t.Fatalf("opened again: %q", got)
	}
	time.Sleep(2 * time.Second)
	if got := b.js(popText + `.value`); got != "" {
		t.Fatalf("later: %q", got)
	}
	if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "About these:\n\nDELETE THE OLD RUNS" {
		t.Fatalf("asked %q", got)
	}
}

// 9. A "not worth it" note sent from an item's own page: what you type on
// isn't shortcuts on the page it goes on to (u would undo the note).
func TestPageTypingOnAfterANote(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		if !strings.HasSuffix(t.Name(), "/page") {
			t.Skip("its own page")
		}
		b.still()
		open()
		b.keys("w", 0)
		b.until("the note opens", `!document.querySelector("#nscrim").hidden`)
		b.js(`document.querySelector("#note-ta").focus()`)
		b.keys("no", 10*time.Millisecond)
		b.enter()
		b.until("it's gone on", `document.readyState === "complete" && document.querySelector(".sheet")?.dataset.id !== "`+id+`"`)
		b.keys("xu", 40*time.Millisecond)
		time.Sleep(1500 * time.Millisecond)
		if it, _, _ := b.e.s.st.GetItem(id); it.Status == "open" || b.decisions(id) != "noise " {
			t.Fatalf("decisions %q, and the item is %s", b.decisions(id), it.Status)
		}
	})
}

// 10. Escape ends typing on the next page too.
func TestPageEscapeEndsTypingOnTheNextPage(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.popUp()
		b.keys("Is it ok", 5*time.Millisecond)
		b.cmdEnter()
		b.until("it closes", popTitle+`.includes("closed")`)
		b.js(`document.querySelector(".help").hidden = false`) // something for Escape to close
		b.key("Escape")
		b.call("Page.navigate", map[string]any{"url": b.url + "/stash"})
		b.until("the next page", `location.pathname === "/stash" && document.readyState === "complete" && document.querySelector(".help")`)
		b.keys("?", 0)
		b.until("? works at once", `!document.querySelector(".help").hidden`)
	})
}

// 11. The pop-up opens at its top, wherever you'd scrolled it to.
func TestPageThePopUpOpensAtItsTop(t *testing.T) {
	_, b := dictating(t)
	b.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 667, "height": 320, "deviceScaleFactor": 2, "mobile": true})
	b.popUp()
	b.js(`{ const f = document.querySelector("#dsheet"); f.scrollTop = f.scrollHeight; }`)
	if b.js(`document.querySelector("#dsheet").scrollTop`) == "0" {
		t.Fatal("it doesn't scroll here")
	}
	b.js(`window.docketDictate.close(); window.docketDictate.open()`)
	b.settle()
	if got := b.js(`document.querySelector("#dsheet").scrollTop`); got != "0" {
		t.Fatalf("opened at %s", got)
	}
}

// What round 6 found no test for.
func TestPageWaitsEndWhenTheyShould(t *testing.T) {
	// An upload refused for good ends the wait: what you type goes instead.
	t.Run("upload refused", func(t *testing.T) {
		e, b := dictating(t)
		b.js(`{ const f = window.fetch; window.fetch = (u, o) => String(u).includes("/audio") ? Promise.resolve(new Response('{"error":"too big"}', { status: 413 })) : f(u, o); }`)
		b.record(true)
		b.click("#ds-rec")
		b.until("it says so", popMsg+`.startsWith("Couldn't send the recording")`)
		b.js(popText + `.focus()`)
		b.typeText("Typed instead")
		b.click("#ds-send")
		b.until("it's sent", popTitle+`.includes("closed")`)
		if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "Typed instead" {
			t.Fatalf("asked %q", got)
		}
	})
	// Transcribing that fails ends it too, and what you type is sent with
	// the dictation.
	t.Run("transcribing failed", func(t *testing.T) {
		_, b := dictating(t)
		b.js(`{ const f = window.fetch; window.fetch = (u, o) => /^\/dictation\/dict-[a-z0-9]+$/.test(String(u)) && !(o && o.method === "POST") ? Promise.resolve(new Response('{"status":"failed","error":"whisper is down"}')) : f(u, o); }`)
		b.record(true)
		b.click("#ds-rec")
		b.until("it says so", popMsg+`.startsWith("whisper is down")`)
		b.js(popText + `.focus()`)
		b.typeText("Typed instead")
		b.click("#ds-send")
		b.until("it's tried", popErr+` || `+popTitle+`.includes("closed")`)
		if got := b.js(popErr); strings.Contains(got, "isn't here yet") {
			t.Fatalf("it's still waiting: %s", got)
		}
	})
	// Whether it's sent is what the switch said when you stopped.
	t.Run("switch changed while stopping", func(t *testing.T) {
		e, b := dictating(t)
		b.record(false)
		b.slowStorage(300)
		b.js(`document.querySelector("#ds-rec").click(); document.querySelector("#ds-auto").click()`)
		b.until("it's sent", popTitle+`.includes("closed")`)
		if got := askedSoon(t, e, 1); len(got) != 1 || got[0] != "DELETE THE OLD RUNS" {
			t.Fatalf("asked %q", got)
		}
	})
}

// N1: while a refused answer's change is shown, text you've selected on
// another item's sheet still holds that sheet.
func TestPageASelectionElsewhereStillHolds(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		if strings.HasSuffix(t.Name(), "/page") {
			t.Skip("over the list: another sheet can open while one is shown")
		}
		const other = "dk-brow0002"
		b.realTime()
		b.e.s.st.UpsertItem(store.Item{ID: other, Kind: "ask", Status: "open", Title: "Other one?", Body: "Pick.", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo", Options: []string{"Keep them", "Delete them"}})
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText(someWords)
		b.change(id, newQuestion)
		b.slowly(id+"/act", 2000)
		b.js(`document.querySelector('.sheet [data-option="0"]').click()`)
		b.until("it's on its way", `window.came`)
		b.js(openOver(other))
		b.until("the other opens", `document.querySelector(".sheet[data-id=`+other+`] .dock") && !document.querySelector(".sheet").inert`)
		time.Sleep(500 * time.Millisecond)
		b.js(`getSelection().selectAllChildren(document.querySelector('.sheet [data-part="body"]'))`)
		b.change(other, `body='Changed under your selection.'`)
		b.until("the first is refused", saysChanged)
		time.Sleep(1500 * time.Millisecond)
		if got := b.js(`document.querySelector('.sheet [data-part="body"]').innerText.trim() + " / " + String(getSelection()).trim()`); got != "Pick. / Pick." {
			t.Fatalf("the selected text: %s", got)
		}
	})
}

// Typing in words put away, back in a box that's always open, ends their
// being put away: once the box could fold again, it stays open.
func TestPageTypingEndsPutAway(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText("not for you")
		b.click(".sheet [data-reply-x]")
		b.change(id, `options='[]'`)
		b.until("the box shows, with them", replyBox+`?.value === "not for you" && !`+replyBox+`.form.hidden`)
		b.keys("r", 0)
		b.until("you're in it", `document.activeElement === `+replyBox)
		b.js(replyBox + `.setSelectionRange(99, 99)`)
		b.typeText(" yet")
		b.js(`document.activeElement.blur()`)
		b.change(id, `options='["Keep them","Delete them"]'`)
		b.until("the options are back", `document.querySelector(".sheet [data-option]")`)
		b.settle()
		if got := b.js(replyBox + `.value + " / " + ` + replyBox + `.form.hidden`); got != "not for you yet / false" {
			t.Fatalf("the box: %s", got)
		}
	})
}
