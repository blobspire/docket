package server

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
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
		case n.Parent != nil && n.Parent.Type == html.ElementNode && attr(n.Parent, "class") == "sh-in", n.Data == "footer" && attr(n, "class") == "dock":
			add(n)
			piece = true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode && attr(n, "class") == "sh-in" && strings.TrimSpace(c.Data) != "" {
				t.Errorf("text outside any piece: %q", c.Data)
			}
			walk(c, inside || piece)
		}
	}
	walk(doc, false)
	if parts["dock"] == "" || parts["title"] == "" || parts["kick"] == "" {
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
		full("dk-part0004", "review", "done"), full("dk-part0005", "ask", "delivered"), full("dk-part0006", "rule", "open"),
		{ID: "dk-part0007", Kind: "issue", Title: "Bare", Source: "cli", Project: "admin"},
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
	for _, id := range []string{"dk-part0001", "dk-part0002", "dk-part0003", "dk-part0004", "dk-part0005", "dk-part0006", "dk-part0007"} {
		parts := sheetParts(t, getOK(t, e, "/item/"+id))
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
	st.DB.Exec(`UPDATE items SET status='snoozed', snoozed_until=? WHERE id='dk-part0003'`, time.Now().Add(time.Hour).Unix())
	if err := e.s.Decide("dk-part0007", Action{Kind: "stash"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"dk-part0003": "Snoozed until", "dk-part0007": "On your Stash", "dk-part0004": "Closed", "dk-part0005": "Waiting on the agent"} {
		if p := sheetParts(t, getOK(t, e, "/item/"+id)); !strings.Contains(p["state"], want) {
			t.Errorf("%s should say %q: %q", id, want, p["state"])
		}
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
