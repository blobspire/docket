package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
	"golang.org/x/net/html"
)

// sheetParts returns an item's pieces by name, as rendered. The open page
// swaps only named pieces, so one without a name, or with another's, would
// go stale.
func sheetParts(t *testing.T, page string) map[string]string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	attr := func(n *html.Node, k string) string {
		for _, a := range n.Attr {
			if a.Key == k {
				return a.Val
			}
		}
		return ""
	}
	parts := map[string]string{}
	add := func(n *html.Node) {
		var b strings.Builder
		html.Render(&b, n)
		k := attr(n, "data-part")
		if _, dup := parts[k]; dup || k == "" {
			t.Errorf("this piece of the item can't update on its own (its name is %q):\n%.300s", k, b.String())
		}
		parts[k] = b.String()
	}
	var walk func(n *html.Node, inside bool)
	walk = func(n *html.Node, inside bool) {
		if inside && attr(n, "data-part") != "" {
			t.Errorf("%q is inside another piece", attr(n, "data-part"))
		}
		piece := false
		switch {
		case n.Type != html.ElementNode:
		case n.Parent != nil && (attr(n.Parent, "class") == "sh-in" || attr(n.Parent, "class") == "dock"):
			add(n)
			piece = true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode && (attr(n, "class") == "sh-in" || attr(n, "class") == "dock") && strings.TrimSpace(c.Data) != "" {
				t.Errorf("text outside any piece: %q", c.Data)
			}
			walk(c, inside || piece)
		}
	}
	walk(doc, false)
	if parts["dk-actions"] == "" || parts["title"] == "" || parts["kick"] == "" {
		t.Fatalf("not an item's sheet: %v", parts)
	}
	return parts
}

// Whatever an item shows, each piece of it has its own name.
func TestEveryPieceOfAnItemCanUpdate(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s-part0001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w/vlm"), LastMessage: store.Str("All done.")})
	full := func(id, kind, status string) store.Item {
		return store.Item{ID: id, Kind: kind, Status: status, Title: "Item " + id, Body: "Text.", Source: "cli", SessionID: "s-part0001", Machine: "box",
			Project: "vlm", Blocks: "the run", Next: "the next step", Record: "docs/x.md", Recommend: "yes", Urgency: "now", Due: "2027-01-01", Place: "lab"}
	}
	for _, it := range []store.Item{
		full("dk-part0001", "ask", "open"), full("dk-part0002", "approval", "open"), full("dk-part0003", "human_task", "open"),
		full("dk-part0004", "review", "done"), full("dk-part0005", "ask", "delivered"), full("dk-part0006", "rule", "open"), full("dk-part0008", "ask", "open"),
		{ID: "dk-part0007", Kind: "issue", Title: "Bare", Source: "cli", Project: "admin"},
		{ID: "dk-part0009", Kind: "human_task", Title: "The agent could do it", Source: "cli", SessionID: "s-part0001", Machine: "box", Project: "vlm"},
		{ID: "dk-part0010", Kind: store.KindProgress, Status: store.StatusLogged, Title: "Phase done", Source: "cli", SessionID: "s-part0001", Machine: "box", Project: "vlm"},
	} {
		if _, _, err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}
	st.DB.Exec(`UPDATE items SET options='["yes","no"]' WHERE id='dk-part0001'`)
	for i, f := range []struct{ name, mime string }{{"a.png", "image/png"}, {"b.mp4", "video/mp4"}, {"c.md", "text/markdown"}, {"d.bin", "application/octet-stream"}} {
		putBlob(t, e, "dk-part0001", f.name, f.mime, []byte("file "+f.name), int64(i))
	}
	st.AddEvidence(store.Evidence{SHA256: strings.Repeat("e", 64), ItemID: "dk-part0001", Name: "e.log"})
	boxes := map[string]int{}
	for _, id := range []string{"dk-part0001", "dk-part0002", "dk-part0003", "dk-part0004", "dk-part0005", "dk-part0006", "dk-part0007", "dk-part0009", "dk-part0010"} {
		parts := sheetParts(t, getOK(t, e, "/item/"+id))
		if id == "dk-part0009" && !strings.Contains(parts["dk-options"], `data-act="handoff"`) {
			t.Errorf("no hand-off: the test doesn't cover it: %q", parts["dk-options"])
		}
		// A box's name says what it sends, so words never move between a
		// reply and a question.
		for name, html := range parts {
			if box := strings.TrimPrefix(name, "dk-"); strings.Contains(html, "data-reply ") || strings.Contains(html, `data-reply=""`) {
				sends := map[string]string{"followup": "answer"}[box] // more words for the agent, by the same way
				if !strings.Contains(html, `name="action" value="`+cmp.Or(sends, box)+`"`) {
					t.Errorf("%s: the box named %q sends something else: %s", id, name, html)
				}
				boxes[box]++
			}
		}
		if id != "dk-part0001" {
			continue
		}
		for _, k := range []string{"blocks", "body", "asks", "next", "record", "files", "from-h", "from", "last", "det", "move"} {
			if parts[k] == "" {
				t.Errorf("no %q piece: the test doesn't cover it", k)
			}
		}
		files := 0
		for k, p := range parts {
			if strings.HasPrefix(k, "file-") {
				files++
				if strings.Contains(p, "data-copying") != strings.Contains(p, "still being copied") {
					t.Errorf("the page has to know what's still being copied: %s", p)
				}
			}
		}
		if files != 5 {
			t.Errorf("%d of 5 files are pieces", files)
		}
	}
	if boxes["answer"] == 0 || boxes["ask"] == 0 {
		t.Errorf("the test doesn't cover both boxes: %v", boxes)
	}
	st.DB.Exec(`UPDATE items SET status='snoozed', snoozed_until=? WHERE id='dk-part0003'`, time.Now().Add(time.Hour).Unix())
	if err := e.s.Decide("dk-part0007", Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Decide("dk-part0008", Action{Kind: "answer", Text: "Yes."}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET status='pending', error='gone' WHERE item_id='dk-part0008'`)
	for id, want := range map[string]string{"dk-part0008": "hasn&#39;t reached the agent", "dk-part0003": "Snoozed until", "dk-part0007": "On your Stash", "dk-part0004": "Closed", "dk-part0005": "Waiting on the agent"} {
		if p := sheetParts(t, getOK(t, e, "/item/"+id)); !strings.Contains(p["state"], want) {
			t.Errorf("%s should say %q: %q", id, want, p["state"])
		}
	}
}

// Saving a reply to Drafts, like sending it, only takes the version shown.
func TestOnlyTheLatestDraftIsSaved(t *testing.T) {
	e, f, _, th := replyEnv(t)
	if p := sheetParts(t, getOK(t, e, "/item/"+th.ItemID)); p["em-none"] == "" && p["em-writing"] == "" {
		t.Fatalf("before the first draft: %v", p)
	}
	e.s.st.DB.Exec(`DELETE FROM email_jobs`)
	if p := sheetParts(t, getOK(t, e, "/item/"+th.ItemID)); !strings.Contains(p["em-none"], "No draft yet") {
		t.Fatalf("with no draft: %v", p)
	}
	for v := 1; v <= 2; v++ {
		f.answer(strings.Replace(nancyDraft, "%s", "false", 1))
		if err := e.s.st.QueueDraft(th.ID, "draft", ""); err != nil {
			t.Fatal(err)
		}
		e.runDrafts()
	}
	if rec := postForm(e, "/email/"+th.ID+"/save-draft", url.Values{"version": {"1"}}); rec.Code != 409 || !strings.Contains(rec.Body.String(), "the draft changed since you opened it") {
		t.Fatalf("an older draft was saved: %d %s", rec.Code, rec.Body.String())
	}
	if it, _, _ := e.s.st.GetItem(th.ItemID); strings.Contains(it.Body, "Saved draft") {
		t.Fatalf("refused, but noted as saved: %q", it.Body)
	}
	for action, form := range map[string]url.Values{
		"revise": {"version": {"1"}, "text": {"Shorter."}},
		"edit":   {"version": {"1"}, "html": {"<p>Mine.</p>"}, "to": {"nancy@example.org"}},
	} {
		if rec := postForm(e, "/email/"+th.ID+"/"+action, form); rec.Code != 409 || !strings.Contains(rec.Body.String(), "now version 2") {
			t.Fatalf("%s of an older draft: %d %s", action, rec.Code, rec.Body.String())
		}
	}
	if j, ok := e.s.st.Job(th.ID); ok && j.Kind == "revise" {
		t.Fatalf("refused, but it's being revised: %+v", j)
	}
	// The page's own check compares the buttons with the draft it shows.
	e.s.st.DB.Exec(`UPDATE email_drafts SET holding='<p>Got it, more soon.</p>'`)
	parts := sheetParts(t, getOK(t, e, "/item/"+th.ItemID))
	if strings.Count(parts["dk-options"], `data-version="2"`) != 3 || !strings.Contains(parts["em-draft-h"], `data-with="em-draft"`) || !strings.Contains(parts["em-draft"], `data-version="2"`) {
		t.Fatalf("the draft and its buttons should say version 2:\n%s\n%.300s", parts["dk-options"], parts["em-draft"])
	}

	// On its way, then failed.
	e.s.cfg.Email.SendHold.Duration = time.Hour
	if _, err := e.s.QueueSend(th.ID, 2, "reply"); err != nil {
		t.Fatal(err)
	}
	if p := sheetParts(t, getOK(t, e, "/item/"+th.ItemID)); !strings.Contains(p["em-out"], "data-email-pending") {
		t.Fatalf("on its way: %v", p["em-out"])
	}
	e.s.st.DB.Exec(`UPDATE email_outbox SET status='failed', error='no route'`)
	if p := sheetParts(t, getOK(t, e, "/item/"+th.ItemID)); !strings.Contains(p["em-failed"], "no route") {
		t.Fatalf("after it failed: %v", p)
	}
}

// Once a question is answered the page stops looking, so everything the
// answer brings is there first.
func TestAnAnswersFilesAreThereFirst(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s-first001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w/vlm")})
	st.UpsertItem(store.Item{ID: "dk-first001", Kind: "review", Title: "Result", Status: "done", Source: "cli", SessionID: "s-first001", Machine: "box", Project: "vlm"})
	if err := e.s.Decide("dk-first001", Action{Kind: "ask", Text: "Which seed?"}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`UPDATE deliveries SET status='confirmed' WHERE item_id='dk-first001'`)
	if _, err := st.DB.Exec(`CREATE TRIGGER early BEFORE UPDATE OF answered_at ON deliveries
		WHEN NOT EXISTS (SELECT 1 FROM evidence WHERE item_id='dk-first001') OR (SELECT record FROM items WHERE id='dk-first001')=''
		BEGIN SELECT RAISE(FAIL, 'answered before its file and record were saved'); END`); err != nil {
		t.Fatal(err)
	}
	p, _ := json.Marshal(map[string]any{"item_id": "dk-first001", "text": "Seed 1004.", "record": "runs/7.md",
		"evidence": []map[string]any{{"sha256": strings.Repeat("a", 64), "name": "plot.png", "mime": "image/png", "size": 10}}})
	e.send(t, record.Record{Event: "cli.add", SessionID: "s-first001", Payload: p}, ingest.Options{})
	it, _, _ := st.GetItem("dk-first001")
	ev, _ := st.Evidence("dk-first001")
	left, _ := st.UnansweredAsks("dk-first001")
	if !strings.Contains(it.Body, "Seed 1004.") || it.Record != "runs/7.md" || len(ev) != 1 || len(left) != 0 {
		t.Fatalf("body %q, record %q, %d files, %d unanswered", it.Body, it.Record, len(ev), len(left))
	}
}

// A choice is only ever the option the page showed.
func TestAChangedOptionIsntChosen(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s-opt00001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w/vlm")})
	st.UpsertItem(store.Item{ID: "dk-opt00001", Kind: "ask", Title: "Old runs?", Source: "cli", SessionID: "s-opt00001", Machine: "box", Project: "vlm", Options: []string{"Keep  all & <wait>", "Delete them"}})
	choose := func(option, label string) (int, string) {
		req := httptest.NewRequest("POST", "/item/dk-opt00001/act", strings.NewReader(url.Values{"action": {"choose"}, "option": {option}, "label": {label}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Requested-With", "fetch")
		rec := httptest.NewRecorder()
		e.s.Handler().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := choose("1", "Keep  all & <wait>"); code != 409 || !strings.Contains(body, "the options changed") {
		t.Fatalf("a changed option was chosen: %d %s", code, body)
	}
	if it, _, _ := st.GetItem("dk-opt00001"); it.Status != "open" {
		t.Fatalf("refused, but the item is %s", it.Status)
	}
	if code, body := choose("0", "Keep all & <wait>"); code != 200 {
		t.Fatalf("the option as shown: %d %s", code, body)
	}
	if it, _, _ := st.GetItem("dk-opt00001"); !strings.Contains(it.Answer, "Keep  all") {
		t.Fatalf("chose %q", it.Answer)
	}
}

// Words only go to the question they were typed for, whichever way they're
// sent. The page gets what the item asks now, to show that it's been told.
func TestWordsGoToTheirQuestion(t *testing.T) {
	for _, c := range []struct {
		kind, status string
		set          string // what else the item is
		form         url.Values
	}{
		{"ask", "open", "", url.Values{"action": {"answer"}}},
		{"ask", "open", "", url.Values{"action": {"choose"}, "option": {"1"}, "label": {"Delete them"}}},
		{"approval", "open", "options='[]'", url.Values{"action": {"approve"}}},
		{"approval", "open", "options='[]'", url.Values{"action": {"decline"}}},
		{"human_task", "open", "options='[]'", url.Values{"action": {"handoff"}}},
		{"ask", "delivered", "answer='x'", url.Values{"action": {"answer"}}},
	} {
		t.Run(c.form.Get("action")+"-"+c.status, func(t *testing.T) {
			e := newEnv(t, "")
			st := e.s.st
			const id = "dk-words001"
			st.PatchSession("s-words001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w/vlm")})
			st.UpsertItem(store.Item{ID: id, Kind: c.kind, Status: c.status, Title: "Old runs?", Source: "cli", SessionID: "s-words001", Machine: "box", Project: "vlm", Options: []string{"Keep them", "Delete them"}})
			if c.set != "" {
				st.DB.Exec(`UPDATE items SET `+c.set+` WHERE id=?`, id)
			}
			page := func() string {
				rec := httptest.NewRecorder()
				e.s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/item/"+id, nil))
				m := regexp.MustCompile(`data-q="([0-9a-f]+)"`).FindStringSubmatch(rec.Body.String())
				if m == nil {
					t.Fatal("the sheet doesn't say what it asks")
				}
				return m[1]
			}
			send := func(text, asked string) (int, map[string]string) {
				f := url.Values{"text": {text}, "asked": {asked}}
				for k, v := range c.form {
					f[k] = v
				}
				req := httptest.NewRequest("POST", "/item/"+id+"/act", strings.NewReader(f.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("X-Requested-With", "fetch")
				rec := httptest.NewRecorder()
				e.s.Handler().ServeHTTP(rec, req)
				var out map[string]string
				json.Unmarshal(rec.Body.Bytes(), &out)
				return rec.Code, out
			}
			was := page()
			st.DB.Exec(`UPDATE items SET title='Which folder should I clear?' WHERE id=?`, id)
			before, _, _ := st.GetItem(id)
			for _, asked := range []string{was, "unknown"} {
				code, out := send("Yes, all of them", asked)
				if code != 409 || !strings.Contains(out["error"], "this changed after you typed") || out["asks"] != page() || out["asks"] == was {
					t.Fatalf("asked %s (it's %s now): %d %v", asked, page(), code, out)
				}
			}
			if it, _, _ := st.GetItem(id); it.Status != before.Status || it.Answer != before.Answer {
				t.Fatalf("refused, but it's %s: %q", it.Status, it.Answer)
			}
			if ds, _ := st.ItemDeliveries(id); len(ds) != 0 {
				t.Fatalf("refused, but the agent gets %q", ds[0].Text)
			}
			if code, out := send("Yes, all of them", page()); code != 200 {
				t.Fatalf("for what it asks now: %d %v", code, out)
			}
		})
	}
}

// What an item asks isn't its state, or how far along its files are. A
// choice without words, a question and an older page aren't checked.
func TestWhatAnItemAsks(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	const id = "dk-words002"
	st.PatchSession("s-words002", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w/vlm")})
	st.UpsertItem(store.Item{ID: id, Kind: "ask", Title: "Old runs?", Body: "Pick one.", Source: "cli", SessionID: "s-words002", Machine: "box", Project: "vlm", Options: []string{"Keep them", "Delete them"}})
	st.AddEvidence(store.Evidence{SHA256: strings.Repeat("a", 64), ItemID: id, Name: "a.png", Mime: "image/png"})
	asks := func() string {
		it, _, _ := st.GetItem(id)
		files, _ := st.Evidence(id)
		return whatItAsks(it, files)
	}
	first := asks()
	for _, same := range []string{
		`UPDATE items SET status='delivered', answer='Keep them', answered_at=5, resolved_at=6, updated_at=7, urgency='now', project='x', mention_count=3`,
		`UPDATE evidence SET fetched=1, size=99`, `UPDATE evidence SET fetched=-1`,
	} {
		if _, err := st.DB.Exec(same); err != nil {
			t.Fatal(err)
		}
		if asks() != first {
			t.Errorf("not what it asks, but it counts: %s", same)
		}
	}
	seen := map[string]string{first: "at first"}
	for _, change := range []string{
		`UPDATE items SET title='New runs?'`, `UPDATE items SET body='Pick two.'`, `UPDATE items SET options='["Keep them"]'`,
		`UPDATE items SET recommend='Keep them'`, `UPDATE items SET kind='human_task'`, `UPDATE evidence SET name='b.png'`,
		`UPDATE evidence SET sha256='` + strings.Repeat("b", 64) + `'`, `DELETE FROM evidence`,
	} {
		if _, err := st.DB.Exec(change); err != nil {
			t.Fatal(err)
		}
		if was, ok := seen[asks()]; ok {
			t.Errorf("%s: it asks the same as %s", change, was)
		}
		seen[asks()] = change
	}

	st.DB.Exec(`UPDATE items SET kind='ask', status='open', answer='', answered_at=NULL, resolved_at=NULL, options='["Keep them","Delete them"]'`)
	if err := e.s.Decide(id, Action{Kind: "choose", Option: 0, Asked: first}); err != nil {
		t.Errorf("a choice without words: %v", err)
	}
	st.DB.Exec(`UPDATE items SET status='open', answer='', answered_at=NULL`)
	if err := e.s.Decide(id, Action{Kind: "answer", Text: "Keep them"}); err != nil {
		t.Errorf("from an older page: %v", err)
	}
	st.DB.Exec(`UPDATE items SET status='done', resolved_at=6`)
	if err := e.s.Decide(id, Action{Kind: "ask", Text: "Which were they?", Asked: first}); err != nil {
		t.Errorf("a question: %v", err)
	}
}

// What's been dealt with says so, whatever it asks now.
func TestAnAnsweredItemSaysSoFirst(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	const id = "dk-words003"
	st.PatchSession("s-words003", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w/vlm")})
	st.UpsertItem(store.Item{ID: id, Kind: "ask", Title: "Old runs?", Source: "cli", SessionID: "s-words003", Machine: "box", Project: "vlm", Options: []string{"Keep them", "Delete them"}})
	for status, says := range map[string]string{"answered": "already answered", "delivered": "has reached the agent", "done": "already closed"} {
		st.DB.Exec(`UPDATE items SET status=?, answer='x', answered_at=5, resolved_at=6`, status)
		for _, a := range []Action{
			{Kind: "choose", Option: 0, Label: "Another option"},
			{Kind: "choose", Option: 0, Text: "Yes", Asked: "another"},
		} {
			if err := e.s.Decide(id, a); err == nil || !strings.Contains(err.Error(), says) {
				t.Errorf("%s, %+v: %v", status, a, err)
			}
		}
	}
}

// The browser never fills in a box on the sheet itself: it doesn't know
// which question, or which box, the words were for.
func TestTheBrowserDoesntFillInTheDock(t *testing.T) {
	src, err := os.ReadFile("web/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	boxes := regexp.MustCompile(`<textarea name="text"[^>]*>`).FindAllString(string(src), -1)
	if len(boxes) < 2 {
		t.Fatalf("found %d boxes", len(boxes))
	}
	for _, box := range boxes {
		if !strings.Contains(box, `autocomplete="off"`) {
			t.Errorf("the browser can fill in %s", box)
		}
	}
}

// A database error isn't "no such item".
func TestAnItemThatCantBeReadIsntGone(t *testing.T) {
	e := newEnv(t, "")
	get := func() int {
		rec := httptest.NewRecorder()
		e.s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/item/dk-none0001", nil))
		return rec.Code
	}
	if code := get(); code != 404 {
		t.Fatalf("no such item: %d", code)
	}
	if _, err := e.s.st.DB.Exec(`ALTER TABLE items RENAME TO items_away`); err != nil {
		t.Fatal(err)
	}
	if code := get(); code != 500 {
		t.Fatalf("items can't be read: %d", code)
	}
}

// What an open page compares with is never newer than what it shows, or it
// would never look again for what it missed.
func TestAPagesStampIsNeverNewerThanIt(t *testing.T) {
	e := newEnv(t, "")
	st := e.s.st
	st.PatchSession("s-stamp001", store.SessionPatch{Machine: store.Str("box"), State: store.Str("idle"), HasPlugin: store.Bool(true), Cwd: store.Str("/w")})
	st.UpsertItem(store.Item{ID: "dk-stamp001", Kind: "ask", Title: "change 0 end", Source: "cli", SessionID: "s-stamp001", Machine: "box", Project: "w"})
	pendingQuestion(t, e, "dk-stamp001", "s-stamp001")
	var mu sync.Mutex
	made := map[string]int{st.Version(): 0} // each version, and the change it came with
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for n := 1; ; n++ {
			// Reading a version takes a few queries, and one read across a
			// change isn't a version this test knows. So there's a pause now
			// and then, long enough for a slow machine to read one.
			pause := time.Millisecond
			if n%5 == 0 {
				pause = 100 * time.Millisecond
			}
			select {
			case <-stop:
				return
			case <-time.After(pause):
			}
			mu.Lock() // (a version is noted before anyone can compare with it)
			st.DB.Exec(`UPDATE items SET title=?, updated_at=updated_at+1 WHERE id='dk-stamp001'`, fmt.Sprintf("change %d end", n))
			made[st.Version()] = n
			mu.Unlock()
		}
	}()
	shown := regexp.MustCompile(`<h2 class="sh-t"[^>]*>change (\d+) end</h2>`)
	stamp := regexp.MustCompile(`data-asking data-v="([^"]+)"`)
	known := 0
	for i := 0; i < 500 || known == 0 && i < 1500; i++ {
		page := getOK(t, e, "/item/dk-stamp001")
		s, v := shown.FindStringSubmatch(page), stamp.FindStringSubmatch(page)
		if s == nil || v == nil {
			t.Fatal("no title or no stamp on the page")
		}
		n, _ := strconv.Atoi(s[1])
		mu.Lock()
		of, ok := made[v[1]]
		mu.Unlock()
		if ok {
			known++
		}
		if of > n {
			t.Errorf("it shows change %d, with the stamp of change %d", n, of)
			break
		}
	}
	if known == 0 {
		t.Error("no page had a stamp this test knows")
	}
	close(stop)
	<-done
}
