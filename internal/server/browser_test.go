package server

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// These tests run docket's real pages in a headless Chrome, driven over its
// DevTools protocol: nothing else runs app.js. It's a pipe, not a port, so
// nothing else can drive it, and Chrome exits when the test does, however
// that ends. They're skipped where there's no Chrome, except in CI on Linux,
// which has one.

func findChrome() string {
	home, _ := os.UserHomeDir()
	var globs []string
	for _, cache := range []string{"Library/Caches/ms-playwright", ".cache/ms-playwright"} {
		globs = append(globs, filepath.Join(home, cache, "chromium_headless_shell-*/*/chrome-headless-shell"), filepath.Join(home, cache, "chromium_headless_shell-*/*/headless_shell"))
	}
	globs = append(globs, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
	for _, name := range []string{os.Getenv("DOCKET_TEST_CHROME"), "google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); name != "" && err == nil {
			return p
		}
	}
	for _, g := range globs {
		if m, _ := filepath.Glob(g); len(m) > 0 {
			return m[len(m)-1]
		}
	}
	return ""
}

// browser is one page in a headless Chrome, showing one docket.
type browser struct {
	t    *testing.T
	e    *env
	in   *os.File // to Chrome
	out  *bufio.Reader
	outF *os.File
	page string // its session
	url  string
	n    int
	errs []string // what the page threw

	gets atomic.Int32 // times an item's page was fetched
	fail atomic.Bool  // answer those with an error
	gone atomic.Bool  // or that there's no such item
	deny atomic.Bool  // fail every action
	slow atomic.Int64 // and only after this long
}

func newBrowser(t *testing.T, e *env) *browser {
	t.Helper()
	chrome := findChrome()
	if chrome == "" {
		if os.Getenv("CI") != "" && runtime.GOOS == "linux" {
			t.Fatal("no Chrome in CI: the page tests didn't run")
		}
		t.Skip("no Chrome here (set DOCKET_TEST_CHROME)")
	}
	b := &browser{t: t, e: e}
	h := e.s.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/item/") {
			b.gets.Add(1)
			time.Sleep(time.Duration(b.slow.Load()))
			switch {
			case b.fail.Load():
				http.Error(w, "not now", http.StatusBadGateway)
				return
			case b.gone.Load():
				http.NotFound(w, r)
				return
			}
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/act") && b.deny.Load() {
			http.Error(w, "not now", http.StatusBadGateway)
			return
		}
		h.ServeHTTP(w, r)
	}))
	b.url = srv.URL
	dir, err := os.MkdirTemp("", "docket-chrome-")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--headless", "--remote-debugging-pipe", "--user-data-dir=" + dir, "--no-first-run", "--no-default-browser-check",
		"--use-mock-keychain", "--password-store=basic", "--disable-extensions", "--disable-background-networking", "--window-size=1200,800", "about:blank"}
	if os.Getenv("CI") != "" {
		args = append([]string{"--no-sandbox"}, args...) // CI's Linux doesn't allow Chrome's own
	}
	fromUs, in, err1 := os.Pipe()
	outF, toUs, err2 := os.Pipe()
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(chrome, args...)
	cmd.ExtraFiles = []*os.File{fromUs, toUs} // its 3 and 4: where --remote-debugging-pipe reads and writes
	err = cmd.Start()
	fromUs.Close()
	toUs.Close()
	b.in, b.outF, b.out = in, outF, bufio.NewReaderSize(outF, 1<<20)
	t.Cleanup(func() {
		in.Close()
		outF.Close()
		if cmd.Process != nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
		srv.CloseClientConnections()
		srv.Close()
		os.RemoveAll(dir)
	})
	if err != nil {
		t.Fatal(err)
	}
	var tab struct{ TargetID, SessionID string }
	json.Unmarshal(b.call("Target.createTarget", map[string]any{"url": "about:blank"}), &tab)
	json.Unmarshal(b.call("Target.attachToTarget", map[string]any{"targetId": tab.TargetID, "flatten": true}), &tab)
	if b.page = tab.SessionID; b.page == "" {
		t.Fatal("no page in Chrome")
	}
	b.call("Page.enable", nil)
	b.call("Runtime.enable", nil)
	// The page looks for changes every 100 ms instead of 5 s, and its 3 s
	// for a pointer on its way to a button passes in 0.3 s.
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `{
		const every = window.setInterval; window.setInterval = (f, ms, ...a) => every(f, ms === 5000 ? 100 : ms, ...a);
		const now = performance.now.bind(performance); performance.now = () => now() * 10; }`})
	return b
}

func (b *browser) call(method string, params any) json.RawMessage {
	b.t.Helper()
	b.n++
	id := b.n
	if params == nil {
		params = struct{}{}
	}
	msg := map[string]any{"id": id, "method": method, "params": params}
	if b.page != "" {
		msg["sessionId"] = b.page
	}
	data, _ := json.Marshal(msg)
	if _, err := b.in.Write(append(data, 0)); err != nil {
		b.t.Fatal(err)
	}
	b.outF.SetReadDeadline(time.Now().Add(60 * time.Second))
	for {
		var m struct {
			ID     int
			Method string
			Error  *struct{ Message string }
			Result json.RawMessage
			Params struct {
				ExceptionDetails struct {
					Text      string
					Exception struct{ Description string }
				}
			}
		}
		data, err := b.out.ReadBytes(0)
		if err != nil {
			b.t.Fatalf("%s: %v", method, err)
		}
		if err := json.Unmarshal(data[:len(data)-1], &m); err != nil {
			b.t.Fatalf("%s: %v", method, err)
		}
		if m.Method == "Runtime.exceptionThrown" {
			b.errs = append(b.errs, m.Params.ExceptionDetails.Text+" "+m.Params.ExceptionDetails.Exception.Description)
		}
		if m.ID == id {
			if m.Error != nil {
				b.t.Fatalf("%s: %s", method, m.Error.Message)
			}
			return m.Result
		}
	}
}

// js is what an expression comes to, as text.
func (b *browser) js(expr string) string {
	b.t.Helper()
	s, err := b.try(expr)
	if err != nil {
		b.t.Fatalf("%s\n%v", expr, err)
	}
	return s
}

func (b *browser) try(expr string) (string, error) {
	b.t.Helper()
	var r struct {
		Result           struct{ Value any }
		ExceptionDetails *struct {
			Exception struct{ Description string }
		}
	}
	if err := json.Unmarshal(b.call("Runtime.evaluate", map[string]any{"expression": expr, "awaitPromise": true, "returnByValue": true}), &r); err != nil {
		b.t.Fatal(err)
	}
	if r.ExceptionDetails != nil {
		return "", errors.New(r.ExceptionDetails.Exception.Description)
	}
	return fmt.Sprint(r.Result.Value), nil
}

// until waits for an expression to be true. (It can fail meanwhile, while
// a page loads, say.)
func (b *browser) until(what, expr string) {
	b.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		if s, err := b.try("!!(" + expr + ")"); err == nil && s == "true" {
			return
		}
	}
	b.t.Fatalf("not in 15 s: %s\n(%s)\nthe sheet says:\n%s", what, expr, b.js(`document.querySelector(".sheet")?.innerText || "(no sheet) " + location.href`))
}

// settle waits long enough for a few updates.
func (b *browser) settle() { time.Sleep(700 * time.Millisecond) }

// show opens an item, over the list or on its own page.
func (b *browser) show(view, id string) {
	b.t.Helper()
	path := "/"
	if view == "page" {
		path = "/item/" + id
	}
	b.call("Page.navigate", map[string]any{"url": b.url + path})
	b.until("the page loads", `document.readyState === "complete" && location.href.startsWith("http")`)
	if view != "page" {
		b.js(`(() => { const a = document.createElement("a"); a.href = "/item/` + id + `"; a.dataset.open = "` + id + `"; document.querySelector("main").append(a); a.click(); a.remove(); })()`)
	}
	b.until("the item opens", `document.querySelector(".sheet[data-id=`+id+`] .dock") && !document.querySelector(".sheet").inert`)
	time.Sleep(400 * time.Millisecond) // the sheet's slide
}

func (b *browser) pointer(kind string, x, y any, buttons int) {
	b.call("Input.dispatchMouseEvent", map[string]any{"type": kind, "x": x, "y": y, "button": map[int]string{0: "none", 1: "left"}[buttons], "clickCount": buttons})
}

// at is the middle of an element, scrolled into view.
func (b *browser) at(sel string) (x, y float64) {
	b.t.Helper()
	q, _ := json.Marshal(sel)
	s := b.js(`(() => { const e = document.querySelector(` + string(q) + `); if (!e) return ""; e.scrollIntoView({ block: "center" }); const r = e.getBoundingClientRect(); return (r.x + r.width / 2) + " " + (r.y + r.height / 2); })()`)
	if _, err := fmt.Sscan(s, &x, &y); err != nil {
		b.t.Fatalf("nothing to click: %s", sel)
	}
	return x, y
}

func (b *browser) click(sel string) {
	b.t.Helper()
	x, y := b.at(sel)
	b.pointer("mouseMoved", x, y, 0)
	b.pointer("mousePressed", x, y, 1)
	b.pointer("mouseReleased", x, y, 1)
	b.pointer("mouseMoved", 2, 2, 0)
}

func (b *browser) typeText(s string) { b.call("Input.insertText", map[string]any{"text": s}) }

func (b *browser) enter() {
	for _, kind := range []string{"keyDown", "keyUp"} {
		b.call("Input.dispatchKeyEvent", map[string]any{"type": kind, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r"})
	}
}

func (b *browser) key(name string) {
	for _, kind := range []string{"rawKeyDown", "keyUp"} {
		b.call("Input.dispatchKeyEvent", map[string]any{"type": kind, "key": name, "code": name})
	}
}

// change updates an item as an agent or another device would, and makes the
// open page look.
func (b *browser) change(id, set string, args ...any) {
	b.t.Helper()
	b.n++
	if _, err := b.e.s.st.DB.Exec(`UPDATE items SET `+set+`, updated_at=updated_at+? WHERE id=?`, append(args, b.n, id)...); err != nil {
		b.t.Fatal(err)
	}
	b.e.s.st.Bump()
}

const (
	replyBox    = `document.querySelector('.sheet [data-part="dk-answer"] textarea')`
	optionsText = `[...document.querySelectorAll(".sheet [data-option] span:not(.rt)")].map((x) => x.textContent).join()`
	dockOrder   = `[...document.querySelectorAll(".sheet .dock > [data-part]")].map((x) => x.dataset.part).filter((x) => !x.endsWith("-err")).join()`
	stateText   = `(document.querySelector('.sheet [data-part="state"]')?.innerText || "")`
)

// inViews runs a test on an item opened over the list, and on its own page.
// The item has options, and a question its agent hasn't answered.
func inViews(t *testing.T, status string, f func(t *testing.T, b *browser, id string, open func())) {
	for _, view := range []string{"overlay", "page"} {
		t.Run(view, func(t *testing.T) {
			e := newEnv(t, "person = \"Cole\"\n")
			b := newBrowser(t, e)
			const id = "dk-brow0001"
			st := e.s.st
			st.PatchSession("s-brow0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
			if _, _, err := st.UpsertItem(store.Item{ID: id, Kind: "ask", Status: status, Title: "Old runs?", Body: "Pick one.", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo", Options: []string{"Keep them", "Delete them"}}); err != nil {
				t.Fatal(err)
			}
			pendingQuestion(t, e, id, "s-brow0001")
			f(t, b, id, func() { b.show(view, id) })
			if len(b.errs) > 0 {
				t.Errorf("the page threw: %s", strings.Join(b.errs, "\n"))
			}
		})
	}
}

// pendingQuestion is one its agent has and hasn't answered.
func pendingQuestion(t *testing.T, e *env, id, sid string) {
	t.Helper()
	now := time.Now().Unix()
	if err := e.s.st.AddTalk(store.Talk{ID: "ask-" + id, ItemID: id, Who: "you", Via: store.ViaOwn, Text: "Which run was best?", SessionID: sid, Machine: "box",
		Had: " " + sid + " ", Status: store.AskSent, CreatedAt: now, SentAt: now, GotAt: now}); err != nil {
		t.Fatal(err)
	}
}

// Every piece updates, and only the ones that changed are touched.
func TestPageUpdatesEachPiece(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		putBlob(t, b.e, id, "notes.txt", "text/plain", []byte(strings.Repeat("a line of the file\n", 200)), 1)
		open()
		b.until("a long file folds", `document.querySelector(".sheet .doc-more:not([hidden])")`)
		b.click(".sheet .doc-more")
		b.js(`document.querySelectorAll(".sheet [data-part]").forEach((p) => { p.same = true; })`)
		st.AddEvidence(store.Evidence{SHA256: strings.Repeat("a", 64), ItemID: id, Name: "a.png", Mime: "image/png"})
		b.change(id, `title='New title', body='See [the plot](https://example.org/x).', record='runs/7.md', blocks='the run', options='["Later","Keep them"]'`)
		b.until("everything changed shows", `document.querySelector(".sheet .sh-t").textContent === "New title" && document.querySelector(".sheet").innerText.includes("runs/7.md") &&
			document.querySelector(".sheet").innerText.includes("the plot") && document.querySelector(".sheet").innerText.includes("a.png: still being copied") && `+optionsText+` === "Later,Keep them"`)
		if got := b.js(`["dk-actions", "dk-answer", "from", "det"].filter((k) => !document.querySelector('.sheet [data-part="' + k + '"]').same).join()`); got != "" && got != "det" {
			t.Errorf("these hadn't changed, but were swapped: %s", got)
		}
		if b.js(`document.querySelector(".sheet .doc-b").classList.contains("clamp")`) != "false" {
			t.Error("the open file folded up")
		}
		// Focus stays on a link that's still there.
		b.js(`document.querySelector(".sheet .prose a").focus()`)
		b.change(id, `body='See [the plot](https://example.org/x). More.'`)
		b.until("the text updates", `document.querySelector(".sheet .prose").textContent.includes("More.")`)
		if got := b.js(`document.activeElement.textContent`); got != "the plot" {
			t.Errorf("focus moved to %.80q", got)
		}
		// A copied file appears by itself, in its place: before the file
		// you're selecting text in, which isn't moved.
		b.js(`(() => { const r = document.createRange(); r.selectNodeContents(document.querySelector(".sheet .doc-n")); const s = getSelection(); s.removeAllRanges(); s.addRange(r); })()`)
		st.DB.Exec(`UPDATE evidence SET fetched=1 WHERE name='a.png'`)
		defer func() {
			if got := b.js(`getSelection().toString()`); got != "notes.txt" {
				t.Errorf("your selection is now %q", got)
			}
		}()
		b.until("the copied picture comes first", `(() => { const a = document.querySelector(".sheet figure.fig"), d = document.querySelector(".sheet article.doc"); return a && d && (a.compareDocumentPosition(d) & 4); })()`)
	})
}

// Text you're selecting holds its piece, and the buttons, without fetching
// over and over. Letting go brings the rest.
func TestPageKeepsYourSelection(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		// The selection runs on into the conversation, which waits too.
		b.js(`(() => { const r = document.createRange(); r.setStart(document.querySelector('.sheet [data-part="body"] p').firstChild, 0); r.setEndAfter(document.querySelector('.sheet [data-part="talk"] .tk-t')); const s = getSelection(); s.removeAllRanges(); s.addRange(r); })()`)
		b.change(id, `title='New title', body='Changed.', options='["Later"]'`)
		b.until("the title updates", `document.querySelector(".sheet .sh-t").textContent === "New title"`)
		b.settle()
		before := b.gets.Load()
		b.settle()
		if n := b.gets.Load() - before; n > 0 {
			t.Errorf("%d fetches with nothing new", n)
		}
		if b.js(`getSelection().toString().includes("Pick one.")`) != "true" || b.js(optionsText) != "Keep them,Delete them" {
			t.Errorf("selected %q, options %s: the text held, so the buttons should wait for it", b.js(`getSelection().toString()`), b.js(optionsText))
		}
		// It closes: the old buttons wait too.
		b.change(id, `status='done', resolution='x', resolved_at=?`, time.Now().Unix())
		b.until("it says it closed", stateText+`.includes("Closed")`)
		if got := b.js(dockOrder); got != "dk-options,dk-actions" {
			t.Errorf("the dock is in this order: %s", got)
		}
		b.change(id, `status='open', resolution='', resolved_at=NULL`)
		b.until("it opens again", stateText+` === ""`)
		b.js(`getSelection().removeAllRanges()`)
		b.until("the rest comes", `document.querySelector(".sheet .prose").textContent.includes("Changed.") && `+optionsText+` === "Later"`)
	})
}

// New options show while you type words to go with one. An old one is
// refused, and your words go with the one you then choose.
func TestPageShowsNewOptionsWhileYouType(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText("only this week")
		// As a click on an option that changes just then: the page hasn't
		// heard yet.
		b.fail.Store(true)
		b.change(id, `options='["Delete them","Keep them"]'`)
		b.click(`.sheet [data-option="0"]`)
		b.until("the old option is refused", `document.body.innerText.includes("the options changed")`)
		if it, _, _ := b.e.s.st.GetItem(id); it.Status != "open" {
			t.Fatalf("the item is %s: %q", it.Status, it.Answer)
		}
		b.settle()
		b.fail.Store(false)
		b.until("the new options show", optionsText+` === "Delete them,Keep them"`)
		if got := b.js(replyBox + `.value`); got != "only this week" {
			t.Fatalf("your words: %q", got)
		}
		b.click(`.sheet [data-option="1"]`)
		b.until("it's sent", `document.body.innerText.includes("Sent “Keep them”")`)
		if it, _, _ := b.e.s.st.GetItem(id); !strings.Contains(it.Answer, "Keep them") || !strings.Contains(it.Answer, "only this week") {
			t.Fatalf("sent %q", it.Answer)
		}
		if got := b.js(`sessionStorage.getItem("docket.words.` + id + `.dk-answer") || ""`); got != "" {
			t.Errorf("sent, but still kept: %s", got)
		}
	})
}

// The item closes while you type a reply: the box stays where it was, the
// rest updates around it, and your words outlast reopening it.
func TestPageKeepsWordsAsAnItemCloses(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText("half a thought")
		b.change(id, `status='done', resolution='Kept them', resolved_at=?`, time.Now().Unix())
		b.until("it says it closed", stateText+`.includes("Closed")`)
		b.until("the buttons are a closed item's", `!document.querySelector(".sheet [data-option]") && document.querySelector('.sheet [data-act="reopen"]')`)
		if got := b.js(dockOrder); got != "dk-answer,dk-ask,dk-actions" {
			t.Errorf("the dock is in this order: %s", got)
		}
		if b.js(`document.activeElement === `+replyBox) != "true" {
			t.Error("the cursor left your reply")
		}
		b.typeText(" more")
		b.enter()
		b.until("sending it is refused", `document.body.innerText.includes("reopen it")`)
		b.click(`.sheet [data-act="reopen"]`)
		b.until("it's open", `!document.querySelector('.sheet [data-act="reopen"]')`)
		open()
		if got := b.js(replyBox + `.value + " " + !` + replyBox + `.form.hidden`); got != "half a thought more true" {
			t.Errorf("after reopening it, the reply is %q", got)
		}
	})
}

// A cursor in the box holds it, and so do words in it, each on its own.
func TestPageHoldsTheBoxYoureUsing(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		closed := func() {
			b.change(id, `status='done', resolution='x', resolved_at=?`, time.Now().Unix())
			b.until("it says it closed", stateText+`.includes("Closed")`)
			b.settle()
		}
		b.click(".sheet [data-reply-open]")
		closed()
		if b.js(`document.activeElement === `+replyBox) != "true" {
			t.Error("the empty box you were in is gone")
		}
		b.js(`document.activeElement.blur()`)
		b.until("it goes once you leave it", `!`+replyBox)

		b.change(id, `status='open', resolution='', resolved_at=NULL`)
		b.until("it opens again", `document.querySelector(".sheet [data-reply-open]")`)
		b.click(".sheet [data-reply-open]")
		b.typeText("a thought")
		b.js(`document.activeElement.blur()`)
		closed()
		if got := b.js(replyBox + `?.value`); got != "a thought" {
			t.Errorf("the box with your words: %q", got)
		}
	})
}

// Words you put away stay out of sight, never move to another box, and are
// there when you open theirs again.
func TestPageKeepsWordsYouPutAway(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText("not for you")
		b.click(".sheet [data-reply-x]")
		b.change(id, `status='done', resolution='x', resolved_at=?`, time.Now().Unix())
		b.until("it closes", `document.querySelector('.sheet [data-act="reopen"]') && !document.querySelector('.sheet [data-part="dk-answer"]')`)
		if got := b.js(`[...document.querySelectorAll(".sheet textarea")].map((x) => x.value).join("")`); got != "" {
			t.Errorf("%q turned up in another box", got)
		}
		b.change(id, `status='open', resolution='', resolved_at=NULL`)
		b.until("it opens again", `document.querySelector(".sheet [data-option]") && document.querySelector('.sheet [data-part="dk-answer"]')`)
		if got := b.js(dockOrder); got != "dk-answer,dk-options,dk-actions" || b.js(replyBox+`.form.hidden`) != "true" {
			t.Errorf("dock %s, reply hidden: %s", got, b.js(replyBox+`.form.hidden`))
		}
		// With no options, the reply box is always on screen.
		b.change(id, `options='[]'`)
		b.until("the box shows", replyBox+` && !`+replyBox+`.form.hidden`)
		if got := b.js(replyBox + `.value`); got != "" {
			t.Errorf("put away, %q is on screen", got)
		}
		b.change(id, `options='["Keep them","Delete them"]'`) // as it was when you typed them
		b.until("it's put away again", replyBox+`.form.hidden`)
		b.click(".sheet [data-reply-open]")
		if got := b.js(replyBox + `.value`); got != "not for you" {
			t.Errorf("your words came back as %q", got)
		}
	})
}

// An answer you were typing, when the item is answered elsewhere: it isn't
// a follow-up to that.
func TestPageDoesntTurnAnAnswerIntoAFollowUp(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(".sheet [data-reply-open]")
		b.typeText("Use run 7")
		b.change(id, `status='delivered', answer='Use run 7', answered_at=?`, time.Now().Unix())
		open()
		b.until("there's a box for a follow-up", `document.querySelector('.sheet [data-part="dk-followup"] textarea')`)
		if got := b.js(`[...document.querySelectorAll(".sheet textarea")].map((x) => x.value).join("")`); got != "" {
			t.Errorf("%q is in it", got)
		}
	})
}

// Words for one question never go with the answer to another: when the
// agent has changed what it asks, they aren't put back, only mentioned.
func TestPageWordsBelongToTheirQuestion(t *testing.T) {
	for what, change := range map[string]string{
		"title":   `title='Which results folder should I clear?'`,
		"text":    `body='Pick one. I would also clear the results.'`,
		"options": `options='["Scratch only","Keep them"]'`,
	} {
		t.Run(what, func(t *testing.T) {
			inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
				open()
				b.click(".sheet [data-reply-open]")
				b.typeText("Yes, go ahead and delete them all")
				b.js(`location.href = "about:blank"`)
				b.change(id, change)
				open()
				if got := b.js(replyBox + `.value + "|" + ` + replyBox + `.form.hidden`); got != "|true" {
					t.Errorf("beside another question: %s", got)
				}
				b.click(".sheet [data-reply-open]")
				if got := b.js(replyBox + `.placeholder`); !strings.Contains(got, "Yes, go ahead") {
					t.Errorf("the box doesn't say what they were: %q", got)
				}
				b.click(`.sheet [data-option="0"]`)
				b.until("the choice is sent", `document.body.innerText.includes("Sent “")`)
				if it, _, _ := b.e.s.st.GetItem(id); strings.Contains(it.Answer, "go ahead") {
					t.Fatalf("sent %q", it.Answer)
				}
			})
		})
	}
}

// Words typed once it has changed, with the item open, are for the new
// question: they come back with it.
func TestPageWordsFollowAnOpenItem(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.change(id, `title='Which results folder should I clear?'`)
		b.until("it shows", `document.querySelector(".sheet .sh-t").textContent.startsWith("Which")`)
		b.click(".sheet [data-reply-open]")
		b.typeText("The scratch one")
		open()
		if got := b.js(replyBox + `.value + "|" + ` + replyBox + `.form.hidden`); got != "The scratch one|false" {
			t.Errorf("your words for it: %s", got)
		}
	})
}

// Only the words that went are forgotten. A follow-up's are once it's sent.
func TestPageForgetsOnlyWhatWasSent(t *testing.T) {
	const followUp = `document.querySelector('.sheet [data-part="dk-followup"] textarea')`
	kept := func(b *browser, id, box string) string {
		return b.js(`sessionStorage.getItem("docket.words.` + id + `.` + box + `") || ""`)
	}
	inViews(t, "delivered", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.click(`.sheet [data-part="dk-followup"] textarea`)
		b.typeText("also check run 8")
		b.change(id, `status='open'`)
		b.until("its options are back", `document.querySelector(".sheet [data-option]")`)
		b.click(`.sheet [data-option="0"]`)
		b.until("the choice is sent", `document.body.innerText.includes("Sent “Keep them”")`)
		if got := kept(b, id, "dk-followup"); !strings.Contains(got, "also check run 8") {
			t.Fatalf("the follow-up, which wasn't sent: %q", got)
		}
		b.change(id, `status='delivered'`)
		open()
		b.until("the follow-up is back", followUp+`?.value === "also check run 8"`)
		b.js(followUp + `.focus()`)
		b.enter()
		b.until("it's sent", `!`+followUp+` || !`+followUp+`.value || location.pathname === "/"`)
		b.until("it's forgotten", `!(sessionStorage.getItem("docket.words.`+id+`.dk-followup"))`)
	})
}

// Nothing comes between two pieces you're using, or leaves.
func TestPageKeepsTwoPiecesTogether(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		st.AddEvidence(store.Evidence{SHA256: strings.Repeat("c", 64), ItemID: id, Name: "c.bin", Mime: "application/octet-stream"})
		st.AddEvidence(store.Evidence{SHA256: strings.Repeat("d", 64), ItemID: id, Name: "d.png", Mime: "image/png"})
		st.DB.Exec(`UPDATE evidence SET fetched=1 WHERE name='c.bin'`)
		open()
		const c, d = `document.querySelector('.sheet [data-part^="file-c"]')`, `document.querySelector('.sheet [data-part^="file-d"]')`
		b.js(`(() => { const text = (p) => document.createTreeWalker(p, NodeFilter.SHOW_TEXT).nextNode();
			const r = document.createRange(); r.setStart(text(` + c + `), 0); r.setEnd(text(` + d + `), 5); const s = getSelection(); s.removeAllRanges(); s.addRange(r); })()`)
		before := b.js(`getSelection().toString()`)
		st.DB.Exec(`UPDATE evidence SET fetched=1 WHERE name='d.png'`) // it goes first now
		b.change(id, `title='New title'`)
		for range 3 {
			b.settle()
		}
		if got := b.js(`getSelection().toString()`); got != before {
			t.Errorf("your selection went from %q to %q", before, got)
		}
		b.js(`getSelection().removeAllRanges()`)
		b.until("it goes first once you let go", `(`+d+`.compareDocumentPosition(`+c+`) & 4)`)
	})
}

// Failed updates come less and less often, for that sheet only, and one that
// works starts over. "No such item" may be wrong, so it's asked again too.
func TestPageBacksOff(t *testing.T) {
	t.Run("overlay", func(t *testing.T) {
		e := newEnv(t, "person = \"Cole\"\n")
		b := newBrowser(t, e)
		st := e.s.st
		st.PatchSession("s-brow0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
		for _, id := range []string{"dk-brow0001", "dk-brow0002"} {
			st.UpsertItem(store.Item{ID: id, Kind: "ask", Title: "Old runs?", Body: "Pick one.", Source: "cli", SessionID: "s-brow0001", Machine: "box", Project: "demo", Options: []string{"a", "b"}})
			pendingQuestion(t, e, id, "s-brow0001")
		}
		b.show("overlay", "dk-brow0001")
		b.fail.Store(true)
		before := b.gets.Load()
		b.change("dk-brow0001", `title='New title'`)
		time.Sleep(5 * time.Second) // 50 s to the page: it tries at about 0, 5, 15 and 35 s
		if n := b.gets.Load() - before; n < 3 || n > 6 {
			t.Errorf("%d tries in 50 s", n)
		}
		// Another item starts afresh.
		b.fail.Store(false)
		b.show("overlay", "dk-brow0002")
		b.fail.Store(true)
		before = b.gets.Load()
		b.change("dk-brow0002", `title='New title'`)
		time.Sleep(1500 * time.Millisecond)
		if n := b.gets.Load() - before; n < 2 {
			t.Errorf("%d tries in 15 s at another item", n)
		}
		b.fail.Store(false)
		b.until("it catches up", `document.querySelector(".sheet .sh-t").textContent === "New title"`)
		// One that worked starts over.
		b.fail.Store(true)
		before = b.gets.Load()
		b.change("dk-brow0002", `title='Another title'`)
		time.Sleep(1500 * time.Millisecond)
		if n := b.gets.Load() - before; n < 2 {
			t.Errorf("%d tries in 15 s, after one that worked", n)
		}
		time.Sleep(4 * time.Second) // the next is a good while off
		b.fail.Store(false)
		b.deny.Store(true)
		b.js(`document.querySelector('.sheet [data-option="0"]').click()`) // fails, so the sheet updates now
		b.until("it catches up at once", `document.querySelector(".sheet .sh-t").textContent === "Another title"`)
		b.deny.Store(false)
		b.change("dk-brow0002", `title='Title four'`)
		time.Sleep(1200 * time.Millisecond)
		if got := b.js(`document.querySelector(".sheet .sh-t").textContent`); got != "Title four" {
			t.Errorf("it still waits, after one that worked: %q", got)
		}
		b.gone.Store(true)
		b.change("dk-brow0002", `title='Newer title'`)
		b.settle()
		b.gone.Store(false)
		b.until("after a moment of \"no such item\" it catches up", `document.querySelector(".sheet .sh-t").textContent === "Newer title"`)
	})
}

// Nothing you're using moves, however much of the sheet that is. Once you
// let go, everything is in order.
func TestPageMovesNothingInUse(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		putBlob(t, b.e, id, "notes.txt", "text/plain", []byte("notes"), 1)
		st.AddEvidence(store.Evidence{SHA256: strings.Repeat("a", 64), ItemID: id, Name: "a.png", Mime: "image/png"})
		open()
		b.js(`(() => { const r = document.createRange(); r.setStartBefore(document.querySelector(".sheet .sh-t")); r.setEndAfter(document.querySelector(".sheet .det")); const s = getSelection(); s.removeAllRanges(); s.addRange(r); })()`)
		before := b.js(`getSelection().toString().length`)
		st.DB.Exec(`UPDATE evidence SET fetched=1 WHERE name='a.png'`)
		b.change(id, `title='New title'`)
		for range 3 {
			b.settle()
		}
		if got := b.js(`getSelection().toString().length`); got != before {
			t.Errorf("your selection went from %s to %s characters", before, got)
		}
		b.js(`getSelection().removeAllRanges()`)
		b.until("the picture is there, first", `(() => { const a = document.querySelector(".sheet figure.fig"), d = document.querySelector(".sheet article.doc"); return a && d && (a.compareDocumentPosition(d) & 4); })()`)
	})
}

// A piece that couldn't be put in its place, because of what you were
// using, is once you let go, though nothing else has changed.
func TestPagePutsThingsInOrderLater(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.js(`(() => { document.querySelector('.sheet [data-part="body"]').after(document.querySelector(".sheet .sh-t"));
			const r = document.createRange(); r.setStartBefore(document.querySelector('.sheet [data-part="body"]')); r.setEndAfter(document.querySelector(".sheet .sh-t"));
			const s = getSelection(); s.removeAllRanges(); s.addRange(r); })()`)
		const order = `[...document.querySelectorAll(".sheet .sh-in > [data-part]")].map((x) => x.dataset.part).filter((x) => x === "title" || x === "body").join()`
		b.change(id, `options='["Later"]'`)
		for range 2 {
			b.settle()
		}
		if got := b.js(order); got != "body,title" {
			t.Fatalf("what you're selecting moved: %s", got)
		}
		b.js(`getSelection().removeAllRanges()`)
		b.until("it's in order", order+` === "title,body"`)
		b.until("and the buttons have caught up", optionsText+` === "Later"`)
	})
}

// Focus stays on a button whose piece moves.
func TestPageKeepsFocusOnAMovedButton(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.js(`(() => { const bar = document.querySelector(".sheet .dock"); bar.append(bar.querySelector(".dk-a")); document.querySelector('.sheet [data-option="1"]').focus(); })()`)
		b.change(id, `title='New title'`)
		b.until("it's put in order", dockOrder+` === "dk-answer,dk-options,dk-actions"`)
		if got := b.js(`document.activeElement.dataset.option || document.activeElement.className`); got != "1" {
			t.Errorf("focus is on %q", got)
		}
	})
}

// An item that's gone isn't asked for over and over.
func TestPageLetsGoOfAGoneItem(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.gone.Store(true)
		before := b.gets.Load()
		b.change(id, `title='New title'`)
		for end := time.Now().Add(10 * time.Second); b.gets.Load() == before && time.Now().Before(end); {
			time.Sleep(50 * time.Millisecond)
		}
		for range 3 {
			b.settle()
		}
		if n := b.gets.Load() - before; n < 1 || n > 2 {
			t.Errorf("%d fetches", n)
		}
	})
}

// Buttons don't change under a moving pointer, and then catch up.
func TestPageHoldsButtonsUnderThePointer(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		x, y := b.at(`.sheet [data-option="0"]`)
		b.pointer("mouseMoved", x, y, 0)
		b.change(id, `title='New title', options='["Delete them","Keep them"]'`)
		for i, seen := 0, 0; seen < 12 && i < 300; i++ {
			b.pointer("mouseMoved", x+float64(i%2), y, 0)
			if b.js(optionsText) != "Keep them,Delete them" {
				t.Fatal("the buttons changed under the pointer")
			}
			if b.js(`document.querySelector(".sheet .sh-t").textContent`) == "New title" {
				seen++ // everything else has updated
			}
			time.Sleep(20 * time.Millisecond)
		}
		if b.js(`document.querySelector(".sheet .sh-t").textContent`) != "New title" {
			t.Fatal("the rest didn't update")
		}
		b.until("the buttons catch up once it rests", optionsText+` === "Delete them,Keep them"`)
	})
}

// What you're reading stays where it is when things above it change.
func TestPageKeepsYourPlace(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		var body []string
		for i := range 60 {
			body = append(body, fmt.Sprintf("Paragraph %d of a long item.", i))
		}
		b.change(id, `body=?`, strings.Join(body, "\n\n"))
		for _, k := range []string{"b", "c", "d", "e", "f", "g", "h", "i"} {
			sha := strings.Repeat(k, 64)
			b.e.s.st.AddEvidence(store.Evidence{SHA256: sha, ItemID: id, Name: k + ".bin", Mime: "application/octet-stream"})
			b.e.s.st.DB.Exec(`UPDATE evidence SET fetched=1 WHERE sha256=?`, sha)
		}
		open()
		// Chrome keeps your place by itself, but not every browser does.
		b.js(`(() => { const s = document.createElement("style"); s.textContent = "* { overflow-anchor: none !important }"; document.head.append(s); })()`)
		// A file is added just above this one, under the page's header.
		const reading = `document.querySelector('.sheet [data-part^="file-b"]').getBoundingClientRect().top`
		b.js(`(() => { const box = document.querySelector(".sheet-page") ? document.scrollingElement : document.querySelector(".sheet .sh-b"); box.scrollTop += ` + reading + ` - document.querySelector(".sheet .sh-h").getBoundingClientRect().bottom - 9; })()`)
		b.settle()
		before := b.js(reading)
		b.e.s.st.AddEvidence(store.Evidence{SHA256: strings.Repeat("a", 64), ItemID: id, Name: "a.bin", Mime: "application/octet-stream"})
		b.e.s.st.DB.Exec(`UPDATE evidence SET fetched=1 WHERE name='a.bin'`)
		b.change(id, `title='A much longer title, which takes two or three lines on the sheet and moves everything under it well down the page', blocks='the run', body=body || ?`, "\n\nOne more.")
		b.until("it all updates", `document.querySelector(".sheet").innerText.includes("One more.") && document.querySelector(".sheet").innerText.includes("a.bin")`)
		b.settle()
		var y0, y1 float64
		fmt.Sscan(before, &y0)
		fmt.Sscan(b.js(reading), &y1)
		if d := y1 - y0; d > 1.5 || d < -1.5 {
			t.Errorf("what you're reading moved from %v to %v", y0, y1)
		}
	})
}

// Updates asked for while a slow one runs share the next one.
func TestPageUpdatesDontPileUp(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.slow.Store(int64(2 * time.Second))
		before := b.gets.Load()
		b.change(id, `status='done', resolution='x', resolved_at=?`, time.Now().Unix())
		for range 5 { // each is refused, and asks for an update
			b.js(`document.querySelector('.sheet [data-option="0"]').click()`)
			b.until("it's refused", `!document.querySelector(".sheet").classList.contains("busy")`)
		}
		b.until("it catches up", stateText+`.includes("Closed")`)
		time.Sleep(3 * time.Second)
		if n := b.gets.Load() - before; n > 2 {
			t.Errorf("%d fetches for 5 at once", n)
		}
	})
}

// A failed update is tried again until it works, and then no more.
func TestPageRetriesAFailedUpdate(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.fail.Store(true)
		before := b.gets.Load()
		b.change(id, `status='done', resolution='x', resolved_at=?`, time.Now().Unix())
		for end := time.Now().Add(15 * time.Second); b.gets.Load() < before+2 && time.Now().Before(end); {
			time.Sleep(30 * time.Millisecond)
		}
		b.fail.Store(false)
		b.until("it catches up", stateText+`.includes("Closed") && !document.querySelector(".sheet [data-option]")`)
		before = b.gets.Load()
		b.settle()
		if n := b.gets.Load() - before; n > 0 {
			t.Errorf("caught up, then %d more fetches", n)
		}
	})
}

// A reply to an email: nothing acts on a version that isn't on screen, and
// the changes you were asking for outlast the sheet reloading.
func TestPageActsOnTheShownDraft(t *testing.T) {
	for _, view := range []string{"overlay", "page"} {
		t.Run(view, func(t *testing.T) {
			e, f, smtp, th := replyEnv(t)
			e.s.cfg.Email.SendHold.Duration = time.Hour
			write := func() {
				f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
				if err := e.s.st.QueueDraft(th.ID, "draft", ""); err != nil {
					t.Fatal(err)
				}
				e.runDrafts()
			}
			write()
			b := newBrowser(t, e)
			b.show(view, th.ItemID)
			const changes = `document.querySelector('.sheet [data-part="dk-revise"] textarea')`
			const shown = `document.querySelector(".sheet [data-email-draft]").dataset.version`

			// A version came since. Asking for changes to the old one is
			// refused, and the new one shows, with your words kept.
			b.click(".sheet [data-email-revise-open]")
			b.typeText("shorter please")
			write()
			b.click(`.sheet [data-part="dk-revise"] .send`)
			b.until("it's refused", `document.body.innerText.includes("look it over, then ask")`)
			b.until("the new version shows", shown+` === "2"`)
			if got := b.js(changes + `.value`); got != "shorter please" {
				t.Fatalf("your words: %q", got)
			}
			if j, ok := e.s.st.Job(th.ID); ok && j.Kind == "revise" {
				t.Fatalf("it was asked for: %+v", j)
			}

			// A draft being written shows once it's done, even while you type.
			f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
			if err := e.s.st.QueueDraft(th.ID, "draft", ""); err != nil {
				t.Fatal(err)
			}
			b.show(view, th.ItemID)
			b.until("it's being written, with your words there", `document.querySelector(".sheet [data-email-writing]") && `+changes+`?.value === "shorter please"`)
			b.click(`.sheet [data-part="dk-revise"] textarea`)
			e.runDrafts()
			e.s.st.Bump()
			b.until("the draft shows", shown+` === "3" && !document.querySelector(".sheet [data-email-writing]")`)
			if b.js(`document.activeElement === `+changes) != "true" || b.js(changes+`.value`) != "shorter please" {
				t.Errorf("your words: %q, and the cursor is in %s", b.js(changes+`.value`), b.js(`document.activeElement.tagName`))
			}

			b.until("Send is back on", `!document.querySelector('.sheet [data-email-do="send"]').disabled`)

			// The draft changes and its buttons haven't: Send does nothing.
			b.js(`document.querySelector('.sheet [data-email-do="send"]').dataset.version = "1"`)
			b.click(`.sheet [data-email-do="send"]`)
			b.until("Send is refused", `document.body.innerText.includes("The draft just changed")`)
			if _, ok := e.s.st.PendingSend(th.ID); ok || len(smtp.Messages()) > 0 {
				t.Fatal("it was sent")
			}
			b.until("the sheet reloads, with your words", changes+`?.value === "shorter please" && !`+changes+`.form.hidden && document.querySelector('.sheet [data-email-do="send"]').dataset.version === "3"`)

			// Edit and Cancel put each button back as it was.
			b.js(`document.querySelector('.sheet [data-email-do="send"]').disabled = true`)
			b.click(".sheet [data-email-edit-open]")
			b.until("you're editing", `document.querySelector(".sheet [data-email-edit]:not([hidden])")`)
			b.click(".sheet [data-email-edit-cancel]")
			if got := b.js(`document.querySelector('.sheet [data-email-do="send"]').disabled + " " + document.querySelector('.sheet [data-email-do="save-draft"]').disabled`); got != "true false" {
				t.Errorf("after Cancel, Send and Save are off: %s", got)
			}

			// While you edit, the heading stays with the draft you're editing.
			b.click(".sheet [data-email-edit-open]")
			write()
			e.s.st.DB.Exec(`UPDATE items SET title='Reply to Nancy (changed)' WHERE id=?`, th.ItemID)
			b.js(`document.querySelector('.sheet [data-act="snooze"]').dataset.act = "nonsense"`)
			b.js(`document.querySelector('.sheet [data-act="nonsense"]').click()`) // refused, so the page updates
			b.until("the title updates", `document.querySelector(".sheet .sh-t").textContent.includes("(changed)")`)
			if got := b.js(shown + ` + " " + document.querySelector('.sheet [data-part="em-draft-h"]').textContent`); !strings.HasPrefix(got, "3 ") || !strings.Contains(got, "version 3") {
				t.Errorf("editing version 3 under: %s", got)
			}
			if len(b.errs) > 0 {
				t.Errorf("the page threw: %s", strings.Join(b.errs, "\n"))
			}
		})
	}
}

// ---- asking ---------------------------------------------------------------------

// answer adds an agent's answer to an item's conversation.
func (b *browser) answer(id, talkID, text string) {
	b.t.Helper()
	if err := b.e.s.st.Answer(store.Talk{ID: talkID, ItemID: id, Via: store.ViaOwn, Text: text, SessionID: "s-brow0001", Machine: "box"}, nil); err != nil {
		b.t.Fatal(err)
	}
}

func (b *browser) unseen(id string) int { return b.e.s.st.TalkStates()[id].Unseen }

// Try again updates the conversation and nothing else: what you're typing
// stays.
func TestPageTryAgainKeepsWhatYouType(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		st.AddTalk(store.Talk{ID: "ask-failed00001", ItemID: id, Who: "you", Via: "help-aaaaaaaa", Text: "Why?", Status: store.AskFailed, Error: "it stopped", SentAt: 1})
		st.DB.Exec(`INSERT INTO helpers(id, item_id, status, created_at, updated_at) VALUES ('help-aaaaaaaa', ?, 'failed', 1, 1)`, id)
		open()
		b.js(`window.same = true`)
		b.click(".sheet [data-reply-open]")
		b.typeText("half a thought")
		b.click(".sheet [data-ask-retry]")
		b.until("it's tried again", `!document.querySelector(".sheet [data-ask-retry]")`)
		if got := b.js(replyBox + `.value + " " + window.same + " " + (` + replyBox + `.form.hidden)`); got != "half a thought true false" {
			t.Errorf("your reply, the same page, hidden: %s", got)
		}
		if q, _ := st.GetTalk("ask-failed00001"); q.Status == store.AskFailed && q.Error == "it stopped" {
			t.Errorf("it wasn't tried again: %+v", q)
		}
	})
}

const (
	popText  = `document.querySelector("#ds-text")`
	popTitle = `(document.querySelector("#ds-title").textContent + (document.querySelector("#ds-text").closest("[hidden]") ? " (closed)" : ""))`
)

// A slow send leaves alone whatever you've opened since. A resend asks once,
// whatever you asked elsewhere meanwhile.
func TestPageSlowSendLeavesTheNextPopUpAlone(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		open()
		b.js(`(() => { const real = window.fetch; window.slow = 1200; window.drop = false;
			window.fetch = async (u, o) => {
				const ask = o && o.method === "POST" && String(u).endsWith("/act");
				const res = await real(u, o);
				if (ask && window.drop) { window.drop = false; throw new TypeError("dropped"); }
				if (ask) await new Promise((r) => setTimeout(r, window.slow));
				return res;
			}; })()`)
		b.js(`document.activeElement.blur(); document.querySelector(".sheet .sh-h [data-ask-agent]").click()`)
		b.until("the pop-up opens", popTitle+` === "Ask an agent"`)
		b.js(popText + `.focus()`)
		b.typeText("What's the status?")
		b.js(`document.querySelector("#ds-send").click()`)
		time.Sleep(150 * time.Millisecond)
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.js(`document.querySelector(".sheet .sh-h [data-ask-agent]").click()`)
		b.js(`(() => { const t = ` + popText + `; t.focus(); t.value = ""; })()`)
		b.typeText("Something else entirely")
		b.until("the first is sent", `document.body.innerText.includes("Asked. The answer")`)
		b.settle()
		if got := b.js(popTitle + ` + ": " + ` + popText + `.value + " " + document.querySelector("#ds-send").disabled`); got != "Ask an agent: Something else entirely false" {
			t.Errorf("the next pop-up: %s", got)
		}

		// This one's reply is lost. Ask about another item, then send it again.
		b.js(`window.slow = 0; window.drop = true; document.querySelector("#ds-send").click()`)
		b.until("it says docket isn't reachable", `document.querySelector("#ds-err").textContent.includes("reachable")`)
		b.js(`document.querySelector("[data-ds-close]").click()`)
		b.e.s.st.UpsertItem(store.Item{ID: "dk-brow0002", Kind: "issue", Source: "cli", Title: "Other", Project: "demo", SessionID: "s-brow0001", Machine: "box"})
		b.js(`window.docketDictate.ask({ id: "dk-brow0002", title: "Other", targets: [{ via: "new", label: "A new agent", detail: "" }] })`)
		b.js(popText + `.focus()`)
		b.typeText("About the other")
		b.js(`document.querySelector("#ds-send").click()`)
		b.until("the other is sent", popTitle+`.includes("closed")`)
		b.js(`document.querySelector(".sheet .sh-h [data-ask-agent]").click()`)
		b.until("its words are there", popText+`.value === "Something else entirely"`)
		b.js(`document.querySelector("#ds-send").click()`)
		b.until("it's sent", popTitle+`.includes("closed")`)
		talk, _ := b.e.s.st.TalkOn(id)
		n := 0
		for _, m := range talk {
			if m.Text == "Something else entirely" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("asked %d times", n)
		}
	})
}

// Closing the pop-up gives the keyboard back to the item.
func TestPageScrollsAfterThePopUpCloses(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		if strings.HasSuffix(t.Name(), "/page") {
			t.Skip("its own page scrolls from anywhere")
		}
		open()
		b.click(".sheet .sh-h [data-ask-agent]")
		b.until("the pop-up opens", popTitle+` === "Ask an agent"`)
		b.js(`document.querySelector("[data-ds-close]").click()`)
		if got := b.js(`document.activeElement.className`); got != "sh-b" {
			t.Errorf("the keyboard is with %q", got)
		}
	})
}

// A new answer doesn't move what you're reading below it, and counts as seen
// only once its start has been on screen, even after you ask something else.
// If docket doesn't hear that, it's told again.
func TestPageAnswersAreSeenFromTheirStart(t *testing.T) {
	inViews(t, "open", func(t *testing.T, b *browser, id string, open func()) {
		st := b.e.s.st
		st.DB.Exec(`UPDATE talk SET status='answered'`)
		for _, k := range []string{"b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s"} {
			sha := strings.Repeat(k, 64)
			st.AddEvidence(store.Evidence{SHA256: sha, ItemID: id, Name: k + ".bin", Mime: "application/octet-stream"})
			st.DB.Exec(`UPDATE evidence SET fetched=1 WHERE sha256=?`, sha)
		}
		open()
		b.js(`(() => { const s = document.createElement("style"); s.textContent = "* { overflow-anchor: none !important }"; document.head.append(s); })()`)
		const box = `(document.querySelector(".sheet-page") ? document.scrollingElement : document.querySelector(".sheet .sh-b"))`
		const line = `document.querySelector(".sheet .sh-h").getBoundingClientRect().bottom`
		// Only the last 40 px of the conversation shows.
		b.js(box + `.scrollTop += document.querySelector('.sheet [data-part="talk"]').getBoundingClientRect().bottom - ` + line + ` - 40`)
		b.settle()
		const file = `Math.round(document.querySelector('.sheet [data-part^="file-c"]').getBoundingClientRect().top)`
		before := b.js(file)
		long := strings.Repeat("A long answer, one paragraph of many.\n\n", 60)
		b.answer(id, "ans-00000000001", long)
		b.until("the answer is there", `document.querySelector(".sheet .tk-ag.new")`)
		b.settle()
		if after := b.js(file); after != before {
			t.Errorf("what you're reading moved from %s to %s", before, after)
		}
		// Its end is on screen, and then its middle: not read from the start.
		b.js(box + `.scrollTop -= 300`)
		time.Sleep(1500 * time.Millisecond)
		if b.unseen(id) != 1 {
			t.Fatal("seen, though its start was never on screen")
		}
		// You ask something else: the answer still has to be seen itself.
		st.AddTalk(store.Talk{ID: "ask-later000001", ItemID: id, Who: "you", Via: store.ViaOwn, Text: "And?", Status: store.AskAnswered})
		b.until("your question is there", `document.querySelector('.sheet [data-part="talk"]').innerText.includes("And?")`)
		b.js(`[...document.querySelectorAll(".sheet .tk")].pop().scrollIntoView({ block: "center" })`)
		time.Sleep(1500 * time.Millisecond)
		if b.unseen(id) != 1 {
			t.Fatal("seen, though only your own question was on screen")
		}
		// docket doesn't hear the first time.
		b.js(`(() => { const real = window.fetch; let drop = true; window.told = 0;
			window.fetch = async (u, o) => { if (String(u).endsWith("/seen")) { window.told++; if (drop) { drop = false; throw new TypeError("offline"); } } return real(u, o); };
			document.querySelector(".sheet .tk-ag.new .tk-h").scrollIntoView({ block: "center" }); })()`)
		b.until("docket is told", `window.told >= 1`)
		for end := time.Now().Add(12 * time.Second); b.unseen(id) > 0 && time.Now().Before(end); {
			time.Sleep(100 * time.Millisecond)
		}
		if b.unseen(id) != 0 {
			t.Errorf("still unseen, told %s times", b.js(`window.told`))
		}
	})
}

// The changes you asked for are forgotten once they're sent. A reply's
// countdown ends, and the sheet says what became of it.
func TestPageFollowsAReplyOut(t *testing.T) {
	for _, view := range []string{"overlay", "page"} {
		t.Run(view, func(t *testing.T) {
			e, f, smtp, th := replyEnv(t)
			f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
			if err := e.s.st.QueueDraft(th.ID, "draft", ""); err != nil {
				t.Fatal(err)
			}
			e.runDrafts()
			b := newBrowser(t, e)
			b.show(view, th.ItemID)
			b.click(".sheet [data-email-revise-open]")
			b.typeText("shorter please")
			b.click(`.sheet [data-part="dk-revise"] .send`)
			b.until("it's being written", `document.querySelector(".sheet [data-email-writing]")`)
			if got := b.js(`sessionStorage.getItem("docket.words.` + th.ItemID + `.dk-revise") || ""`); got != "" {
				t.Errorf("sent, but still kept: %s", got)
			}
			f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
			e.runDrafts()
			e.s.st.Bump()
			b.until("it's written", `!document.querySelector(".sheet [data-email-writing]") && document.querySelector('.sheet [data-email-do="send"]') && !document.querySelector('.sheet [data-email-do="send"]').disabled`)

			e.s.cfg.Email.SendHold.Duration = 2 * time.Second
			b.click(`.sheet [data-email-do="send"]`)
			b.until("it's on its way", `document.querySelector(".sheet [data-email-pending]")`)
			if b.js(`!!document.querySelector(".sheet [data-email-pending][data-v]")`) != "true" {
				t.Error("the sheet isn't watching for it to go out")
			}
			time.Sleep(2500 * time.Millisecond)
			e.s.sendDue(e.ctx)
			if len(smtp.Messages()) != 1 {
				t.Fatalf("sent %d", len(smtp.Messages()))
			}
			e.s.st.Bump()
			if view == "page" { // (in the list, the item is done and the next one opens)
				b.until("it says so", `!document.querySelector(".sheet [data-email-pending]") && document.querySelector(".sheet").innerText.includes("Sent")`)
			} else {
				b.until("it's no longer on its way", `!document.querySelector(".sheet [data-email-pending]")`)
			}
			if len(b.errs) > 0 {
				t.Errorf("the page threw: %s", strings.Join(b.errs, "\n"))
			}
		})
	}
}
