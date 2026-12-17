package server

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	mimepkg "mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/store"
)

//go:embed web/*
var webFS embed.FS

// fontVer is the version in the font's URL (app.css, layout.html): change
// all three together when the font file changes.
const fontVer = "4"

// staticVer changes whenever the stylesheet or script does, so their
// versioned URLs can be cached for good.
var staticVer = func() string {
	h := sha256.New()
	for _, f := range []string{"web/app.css", "web/app.js", "web/dictate.js", "web/pcm-worklet.js"} {
		b, _ := webFS.ReadFile(f)
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:10]
}()

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"staticVer":   func() string { return staticVer },
	"has":         strings.Contains,
	"age":         func(unix int64) string { return age(time.Now(), unix) },
	"ago":         func(unix int64) string { return agoAt(time.Now(), unix) },
	"md":          renderMarkdown,
	"kindClass":   kindClass,
	"until":       until,
	"dueState":    dueState,
	"dueLabel":    dueLabel,
	"list":        func(v ...string) []string { return v },
	"closed":      func(status string) bool { return status == "done" || status == "dismissed" || status == "expired" },
	"projectName": projectName,
	"mdShort":     renderMarkdownShort,
	"trimDot":     func(s string) string { return strings.TrimRight(strings.TrimSpace(s), ".") },
	"recommended": recommended,
	"project":     project,
	"kindName":    kindName,
	"isURL":       isURL,
	"lower":       strings.ToLower,
	"add":         func(a, b int) int { return a + b },
	"secs":        func(ms int64) int64 { return (ms + 999) / 1000 },
	"addrs":       editAddrs,
	"pct":         func(f float64) string { return strconv.FormatFloat(f, 'f', 0, 64) + "%" },
	"tokens": func(n int64) string {
		switch {
		case n >= 1_000_000_000:
			return strconv.FormatFloat(float64(n)/1e9, 'f', 1, 64) + "B"
		case n >= 1_000_000:
			return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + "M"
		case n >= 1000:
			return strconv.FormatFloat(float64(n)/1e3, 'f', 0, 64) + "k"
		}
		return strconv.FormatInt(n, 10)
	},
	"winName": func(w string) string {
		return map[string]string{"five_hour": "5-hour", "seven_day": "weekly"}[w]
	},
	"closedAt": closedAt,
	"bytes": func(n int64) string {
		switch {
		case n >= 1<<20:
			return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
		case n >= 1<<10:
			return strconv.FormatInt(n>>10, 10) + " KB"
		}
		return strconv.FormatInt(n, 10) + " B"
	},
	"tilde": func(p string) string {
		for _, home := range []string{"/Users/", "/home/"} {
			if rest, ok := strings.CutPrefix(p, home); ok {
				if _, after, ok := strings.Cut(rest, "/"); ok {
					return "~/" + after
				}
				return "~"
			}
		}
		return p
	},
	"reply": func(id, placeholder string, hide bool) replyForm {
		return replyForm{ID: id, Placeholder: placeholder, Hide: hide}
	},
	// followUp is the box for more words once the agent has the answer. It
	// has its own name, so words typed for the answer don't turn up in it.
	"followUp": func(id string) replyForm {
		return replyForm{ID: id, Placeholder: "Add a follow-up for the agent", Box: "followup"}
	},
	// askForm is the dock's question box for an item the human dealt with.
	"askForm": func(id string) replyForm {
		return replyForm{ID: id, Placeholder: "Ask the agent about this", Action: "ask"}
	},
	"asks":      asks,
	"asking":    asking,
	"askStatus": askStatus,
	"replyHint": func(kind string) string {
		switch kind {
		case "review", "fyi":
			return "Reply with anything to change"
		case "human_task":
			return "Reply to the agent, e.g. with what you found"
		}
		return "Reply to the agent"
	},
	"doneHint": func(v itemView) string {
		switch {
		case v.SessionID == "" || v.Source != "cli":
			return "Close it"
		case v.Kind == "human_task" || v.Kind == "blocker":
			return "Close it, and tell the agent it's done"
		}
		return "Close it. The agent hears it's done the next time its session is active."
	},
	"imgs": func(es []store.Evidence) string {
		type img struct {
			Src  string `json:"src"`
			Name string `json:"name"`
		}
		out := make([]img, len(es))
		for i, e := range es {
			out[i] = img{"/blob/" + e.SHA256 + "?type=" + url.QueryEscape(e.Mime), e.Name}
		}
		b, _ := json.Marshal(out)
		return string(b)
	},
	"isImage": func(m string) bool { return strings.HasPrefix(m, "image/") },
	"isVideo": func(m string) bool { return strings.HasPrefix(m, "video/") },
	"rcURL":   rcURL,
	"hm":      func(unix int64) string { return time.Unix(unix, 0).Format("15:04") },
	"clock": func(unix int64) string {
		if unix == 0 {
			return ""
		}
		return time.Unix(unix, 0).Format("Mon Jan 2 15:04")
	},
	"paras": func(s string) []string {
		var out []string
		for _, p := range strings.Split(strings.TrimSpace(s), "\n\n") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	},
}).ParseFS(webFS, "web/*.html"))

// rcURL is a session's Remote Control link on claude.ai.
func rcURL(bridge string) string {
	if bridge == "" {
		return ""
	}
	return "https://claude.ai/code/" + bridge
}

// closedAt is when an item closed, as the human would put it.
func closedAt(it store.Item) int64 {
	at := it.UpdatedAt
	switch {
	case it.Status == "delivered":
	case it.ResolvedAt > 0:
		at = it.ResolvedAt
	case it.AnsweredAt > 0:
		at = it.AnsweredAt
	}
	// One that aged off the Stash closed then.
	if off := it.StashedAt + store.StashSeconds; it.StashedAt > 0 && off <= time.Now().Unix() && off > at {
		at = off
	}
	return at
}

// kindName is how an item's type reads on the page: what it asks of the
// human, in one word.
func kindName(k string) string {
	switch k {
	case "ask", "approval":
		return "Decide"
	case "human_task":
		return "Do"
	case "review", "fyi":
		return "Review"
	case "issue", "health":
		return "Problem"
	case "blocker":
		return "Waiting"
	case "rule":
		return "Rule"
	case "email":
		return "Reply"
	case store.KindProgress:
		return "Progress"
	}
	return k
}

func kindClass(k string) string { return strings.ToLower(kindName(k)) }

// until is a short "in 2d" / "in 5h" for a future unix time.
func until(unix int64) string {
	d := time.Until(time.Unix(unix, 0))
	switch {
	case d < 0:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes())+1)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// dueState is "overdue", "today", "soon" (within 3 days) or "".
func dueState(due string) string {
	if due == "" {
		return ""
	}
	today := time.Now().Format("2006-01-02")
	switch {
	case due < today:
		return "overdue"
	case due == today:
		return "today"
	case due <= time.Now().AddDate(0, 0, 3).Format("2006-01-02"):
		return "soon"
	}
	return ""
}

// dueLabel reads a deadline the way people say it: today, tomorrow, Fri, Nov 20.
func dueLabel(due string) string {
	t, err := time.ParseInLocation("2006-01-02", due, time.Local)
	if err != nil {
		return due
	}
	// Count calendar days in UTC, so a DST change (a 23- or 25-hour day)
	// doesn't make tomorrow read as today.
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	switch days := int(day.Sub(today).Hours() / 24); {
	case days == 0:
		return "today"
	case days == 1:
		return "tomorrow"
	case days == -1:
		return "yesterday"
	case days > 1 && days < 7:
		return t.Format("Mon")
	}
	return t.Format("Jan 2")
}

// Handler serves the queue UI.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.pageQueue)
	mux.HandleFunc("GET /item/{id}", s.pageItem)
	mux.HandleFunc("POST /item/{id}/act", s.act)
	mux.HandleFunc("POST /project/{name}", s.editProject)
	mux.HandleFunc("GET /timeline", s.pageTimeline)
	mux.HandleFunc("GET /stash", s.pageStash)
	mux.HandleFunc("GET /search", s.pageSearch)
	mux.HandleFunc("GET /evidence", s.pageEvidence)
	// The old "Only you" page is gone; old links land on the queue.
	mux.Handle("GET /checklist", http.RedirectHandler("/", http.StatusMovedPermanently))
	// So is Done: the timeline keeps what was dealt with, and Search finds the rest.
	mux.Handle("GET /done", http.RedirectHandler("/timeline", http.StatusMovedPermanently))
	mux.HandleFunc("GET /leads", s.pageLeads)
	mux.HandleFunc("GET /email/skipped", s.pageSkipped)
	mux.HandleFunc("POST /email/check", s.emailCheck)
	mux.HandleFunc("POST /email/seen", s.emailSeen)
	mux.HandleFunc("POST /email/read-all", s.emailReadAll)
	mux.HandleFunc("GET /email/{id}", s.pageEmail)
	mux.HandleFunc("POST /email/{id}/{action}", s.emailAct)
	mux.HandleFunc("GET /brain", s.pageBrain)
	mux.HandleFunc("POST /brain/propose", s.proposeNow)
	mux.HandleFunc("POST /rule/{id}/retire", s.retireRule)
	mux.HandleFunc("POST /lead/{name}/wake", s.wakeLead)
	mux.HandleFunc("GET /health", s.pageHealth)
	mux.HandleFunc("GET /ideas", s.pageIdeas)
	mux.HandleFunc("POST /idea/{id}/{action}", s.ideaAct)
	mux.HandleFunc("POST /dictation", s.dictationNew)
	mux.HandleFunc("GET /dictation/{id}", s.dictationGet)
	mux.HandleFunc("POST /dictation/{id}/audio", s.dictationAudio)
	mux.HandleFunc("POST /dictation/{id}/finish", s.dictationFinish)
	mux.HandleFunc("POST /dictation/{id}/do/{action}", s.dictationAct)
	mux.HandleFunc("GET /blob/{sha}", s.blob)
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"v": s.st.Version(), "check": s.checkStamp()})
	})
	mux.HandleFunc("POST /api/collect", func(w http.ResponseWriter, r *http.Request) {
		s.KickPull("")
		w.WriteHeader(http.StatusNoContent)
	})
	static, _ := fs.Sub(webFS, "web")
	files := http.StripPrefix("/static/", http.FileServer(http.FS(static)))
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		// A versioned URL (?v=…) never changes, so browsers keep it; a new
		// build links a new version.
		if strings.HasSuffix(r.URL.Path, "/") || strings.HasSuffix(r.URL.Path, ".html") {
			http.NotFound(w, r) // no directory listings, no template sources
			return
		}
		if v := r.URL.Query().Get("v"); v == staticVer || (v == fontVer && strings.HasSuffix(r.URL.Path, ".woff2")) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
	return s.guard(mux)
}

// hostOK reports whether docket answers to the name a browser asked for.
// Any website can point a name of its own at 127.0.0.1 (DNS rebinding); its
// pages are then same-origin with docket, so the Origin check passes and they
// could read the docket and answer items. Such an attack needs a public name
// the attacker controls, so addresses, names without a dot and Tailscale's own
// names are fine, and any other name has to be in the config.
func (s *Server) hostOK(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.ToLower(strings.TrimSuffix(strings.Trim(name, "[]"), "."))
	if net.ParseIP(name) != nil || !strings.Contains(name, ".") ||
		strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".ts.net") {
		return true
	}
	if u, err := url.Parse(s.cfg.PublicURL); err == nil && strings.EqualFold(u.Hostname(), name) {
		return true
	}
	if h, _, err := net.SplitHostPort(s.cfg.Listen); err == nil && strings.EqualFold(h, name) {
		return true
	}
	for _, h := range s.cfg.AllowHosts {
		if strings.EqualFold(strings.TrimSpace(h), name) {
			return true
		}
	}
	return false
}

// guard refuses host names that aren't docket's, enforces the optional
// Tailscale login allowlist and blocks cross-site form posts.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hostOK(r.Host) {
			http.Error(w, fmt.Sprintf("docket doesn't answer to the name %q. If it's yours, set public_url to this address, or add the name to allow_hosts, in docket.toml on the server.", r.Host), http.StatusMisdirectedRequest)
			return
		}
		if len(s.cfg.AllowLogins) > 0 {
			login := r.Header.Get("Tailscale-User-Login")
			ok := false
			for _, a := range s.cfg.AllowLogins {
				if strings.EqualFold(a, login) {
					ok = true
				}
			}
			if !ok {
				http.Error(w, "not allowed", http.StatusForbidden)
				return
			}
		}
		if r.Method == http.MethodPost {
			if o := r.Header.Get("Origin"); o != "" {
				if u, err := url.Parse(o); err != nil || u.Host != r.Host {
					http.Error(w, "cross-site request refused", http.StatusForbidden)
					return
				}
			} else if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "microphone=(self), camera=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

type page struct {
	Title       string
	Nav         string
	Person      string
	Queue       *queueView
	One         *itemView
	Attachments []attachment
	Rows        []itemView
	Closed      []store.Item
	Item        *store.Item
	Session     *store.Session
	Evidence    []store.Evidence
	Delivery    []store.Delivery
	Machines    []machineRow
	Sessions    []store.Session
	Error       string
	Version     string
	Query       string
	Gallery     []store.EvidenceRow
	Tasks       []store.Item
	Leads       []leadRow
	Jobs        []store.Job
	Quotas      []store.Quota
	Limited     []limitView
	Spend       []Spend
	Rules       []store.Rule
	Corrections []store.Decision
	Noise       []store.Noise
	RuleCount   int
	Count       int  // open items on the docket, for the mark's badge
	Hot         bool // one of them needs action now
	StashCount  int
	Ideas       *ideasView
	IdeaCount   int      // dictations and ideas that need the human (drafts, failures)
	Mic         bool     // speech-to-text is set up: the capture sheet records
	ProjectList []string // for the capture sheet's project picker
	Email       *readerView
	Skipped     *skippedView
	Backup      *backupStatus
	Timeline    *timelineView
}

// attachment is one piece of evidence as the item sheet shows it.
type attachment struct {
	store.Evidence
	Kind  string        // image | video | doc | file | missing
	Index int           // an image's place among the item's images, for the viewer
	Type  string        // the type to serve it as when opened on its own
	Doc   template.HTML // a text document's contents, rendered
}

// maxDoc is the largest text attachment shown inline; maxMarkdown the
// largest rendered as markdown (bigger ones show as plain text).
const (
	maxDoc      = 256 << 10
	maxMarkdown = 24 << 10
)

// replyForm is the dock's answer box.
type replyForm struct {
	ID, Placeholder string
	Hide            bool   // folded until Reply (or r) opens it: the options come first
	Action          string // what it posts: answer (the default), or ask
	Box             string // its name, when that isn't what it posts
}

type leadRow struct {
	Lead
	Session  store.Session
	HasSess  bool
	Open     int
	LastWake int64
	NextWake string
}

type machineRow struct {
	store.Machine
	Mode   string
	Status string
}

func (s *Server) render(w http.ResponseWriter, name string, p page) {
	p.Person = s.cfg.Person
	if p.Version == "" { // else it was read before what the page shows
		p.Version = s.st.Version()
	}
	p.Mic = s.cfg.Transcribe.URL != ""
	p.IdeaCount = s.ideaAttention()
	if ps, err := s.st.Projects(false); err == nil {
		for _, pr := range ps {
			if pr.Name != store.Unsorted && pr.Name != s.cfg.SystemProject {
				p.ProjectList = append(p.ProjectList, pr.Name)
			}
		}
	}
	if items, err := s.st.Items("open"); err == nil {
		for _, it := range items {
			if it.Kind == "rule" {
				p.RuleCount++
				continue
			}
			if it.Kind == "email" || it.Project == emailProject {
				continue // email has its own section and never counts in the badge
			}
			p.Count++
			p.Hot = p.Hot || it.Urgency == "now"
		}
	}
	p.StashCount = s.st.StashCount()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, p); err != nil {
		s.log.Printf("render %s: %v", name, err)
	}
}

// sortCookie remembers the docket's sort order, so the docket mark and
// other plain links to / keep it.
const sortCookie = "sort"

func (s *Server) pageQueue(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if by := query.Get("sort"); sortOK(by) {
		http.SetCookie(w, &http.Cookie{Name: sortCookie, Value: by, Path: "/", MaxAge: 400 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	} else if c, err := r.Cookie(sortCookie); err == nil && sortOK(c.Value) {
		query.Set("sort", c.Value)
	}
	q, err := s.buildQueue(query)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	title := "docket"
	if q.Mode != "all" {
		title = q.Heading
	}
	s.render(w, "queue.html", page{Title: title, Nav: "docket", Queue: q, Error: r.URL.Query().Get("err")})
}

func (s *Server) pageItem(w http.ResponseWriter, r *http.Request) {
	// What the open page compares with is read before anything it shows: a
	// change in between is then seen at its next look, not missed.
	version, checked := s.st.Version(), s.checkStamp()
	// An item's own id shows that item (a merged one included); only an id
	// that isn't an item (an agent's re-filing alias) forwards.
	it, ok, err := s.st.GetItem(r.PathValue("id"))
	if err == nil && !ok {
		it, ok, err = s.st.ResolveItem(r.PathValue("id"))
	}
	if err != nil { // not "no such item": an open page would stop asking
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	sess, _, _ := s.st.GetSession(it.SessionID)
	ev, _ := s.st.Evidence(it.ID)
	ds, _ := s.st.ItemDeliveries(it.ID)
	projects, _ := s.st.Projects(false)
	var names []string
	for _, p := range projects {
		if p.Name != store.Unsorted {
			names = append(names, p.Name)
		}
	}
	sort.Slice(names, func(i, j int) bool { return projectLess(names[i], names[j]) })
	one := s.rows([]Ranked{{Item: it, Session: sess}}, "docket", true, names)[0]
	if it.Kind == "email" {
		one.Email = s.emailItem(it)
		one.Projects = nil // an email reply stays in Email
	}
	if one.Check = s.emailCheckFor(it); one.Check != nil {
		one.Check.Stamp = checked
	}
	one.LastAction = s.st.LastDecision(it.ID)
	one.Asks = whatItAsks(it, ev)
	var atts []attachment
	images := 0
	for _, e := range ev {
		a := attachment{Evidence: e, Kind: "file", Type: e.Mime}
		if info, err := os.Stat(s.blobPath(e.SHA256)); err == nil {
			a.Size = info.Size() // the file's, not what the agent declared
		}
		switch {
		case e.Gone || !e.Fetched:
			a.Kind = "missing"
		case strings.HasPrefix(e.Mime, "image/"):
			a.Kind, a.Index = "image", images
			images++
		case strings.HasPrefix(e.Mime, "video/"):
			a.Kind = "video"
		case textDoc(e):
			// Sized from the file itself, not what the agent declared.
			// Markdown renders only while small (some inputs take the
			// renderer seconds per kilobyte); a bigger file shows as text.
			if info, err := os.Stat(s.blobPath(e.SHA256)); err == nil && info.Size() <= maxDoc {
				if b, err := os.ReadFile(s.blobPath(e.SHA256)); err == nil {
					a.Kind = "doc"
					a.Type = "text/plain; charset=utf-8" // opened on its own, it reads as text
					n := strings.ToLower(e.Name)
					if (strings.HasSuffix(n, ".md") || strings.HasSuffix(n, ".markdown") || strings.Contains(strings.ToLower(e.Mime), "markdown")) && len(b) <= maxMarkdown {
						a.Doc = renderMarkdown(string(b))
					} else {
						a.Doc = template.HTML("<pre>" + template.HTMLEscapeString(strings.ToValidUTF8(string(b), "\uFFFD")) + "</pre>")
					}
				}
			}
		}
		atts = append(atts, a)
	}
	// Pictures first, then documents, then the rest.
	rank := map[string]int{"image": 0, "video": 1, "doc": 2, "file": 3, "missing": 4}
	sort.SliceStable(atts, func(i, j int) bool { return rank[atts[i].Kind] < rank[atts[j].Kind] })
	images = 0
	for i := range atts {
		if atts[i].Kind == "image" {
			atts[i].Index = images
			images++
		}
	}
	s.render(w, "item.html", page{Version: version, Title: it.Title, Nav: "docket", One: &one, Attachments: atts, Session: &sess, Delivery: ds, Error: r.URL.Query().Get("err")})
}

// textDoc reports evidence that reads as text: markdown, plain text, logs, CSV.
func textDoc(e store.Evidence) bool {
	m, n := strings.ToLower(e.Mime), strings.ToLower(e.Name)
	if strings.HasPrefix(m, "text/") && !strings.Contains(m, "html") {
		return true
	}
	for _, ext := range []string{".md", ".markdown", ".txt", ".log", ".csv", ".json", ".yaml", ".yml"} {
		if strings.HasSuffix(n, ext) {
			return true
		}
	}
	return false
}

// editProject saves a project's description and archived flag, or renames it
// (merging into an existing project of that name).
func (s *Server) editProject(w http.ResponseWriter, r *http.Request) {
	name := store.Slug(r.PathValue("name"))
	r.ParseForm()
	desc := strings.TrimSpace(r.FormValue("description"))
	archived := r.FormValue("archived") != ""
	target := name
	var err error
	rename := strings.TrimSpace(r.FormValue("rename"))
	switch to := store.Slug(rename); {
	case rename != "" && to == "":
		err = fmt.Errorf("%q isn't a usable project name: use letters, digits and dashes", rename)
	case to != "" && to != name:
		if err = s.st.RenameProject(name, to); err == nil {
			target = to
		}
	}
	// The description and archive box apply to the project as it's now named
	// (after a merge, the existing description is kept unless one was typed).
	if err == nil && target != store.Unsorted {
		if p, ok := s.st.GetProject(target); !ok {
			err = s.st.EnsureProject(target, desc)
		} else {
			// The form starts with this project's description; on a merge,
			// that untouched text mustn't replace the target's own. On a plain
			// save it's stored as typed (empty clears it).
			if target != name && desc == strings.TrimSpace(r.FormValue("old_description")) {
				desc = p.Description
			}
			// Likewise the archive box: an untouched box keeps the target's own flag.
			if target != name && archived == (r.FormValue("old_archived") != "") {
				archived = p.Archived
			}
			err = s.st.SetProject(target, desc, archived)
		}
	}
	back := "/?p=" + url.QueryEscape(target)
	if archived && err == nil {
		back = "/"
	}
	if err != nil {
		back = "/?p=" + url.QueryEscape(name) + "&err=" + url.QueryEscape(err.Error())
	}
	s.st.Bump()
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) pageStash(w http.ResponseWriter, r *http.Request) {
	stashed, _ := s.st.Stashed(300)
	s.render(w, "list.html", page{Title: "Stash", Nav: "stash", Rows: s.rows(ranked(stashed), "stash", true, nil)})
}

func ranked(items []store.Item) []Ranked {
	out := make([]Ranked, len(items))
	for i, it := range items {
		out[i] = Ranked{Item: it}
	}
	return out
}

func (s *Server) pageSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	var res []store.Item
	if q != "" {
		res, _ = s.st.Search(q, 200)
	}
	s.render(w, "search.html", page{Title: "Search", Nav: "search", Query: q, Rows: s.rows(ranked(res), "list", true, nil)})
}

func (s *Server) pageEvidence(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	rows, _ := s.st.AllEvidence(q, 300)
	s.render(w, "evidence.html", page{Title: "Evidence", Nav: "evidence", Query: q, Gallery: rows})
}

func (s *Server) pageLeads(w http.ResponseWriter, r *http.Request) {
	open, _ := s.st.Items("open", "answered", "snoozed")
	counts := map[string]int{}
	for _, it := range open {
		counts[it.Lead]++
	}
	now := s.cfg.Now()
	var rows []leadRow
	for _, l := range s.cfg.Leads {
		row := leadRow{Lead: l, Open: counts[l.Name]}
		row.Session, row.HasSess = s.leadSession(l)
		row.LastWake, _ = strconv.ParseInt(s.st.Get("lead:"+l.Name+":last_wake"), 10, 64)
		var next time.Time
		for _, spec := range l.Schedule {
			if sc, err := parseSchedule(spec); err == nil {
				base := now
				if row.LastWake > 0 {
					base = time.Unix(row.LastWake, 0).In(now.Location())
				}
				if n := sc.next(base); next.IsZero() || n.Before(next) {
					next = n
				}
			}
		}
		if !next.IsZero() && l.On() {
			row.NextWake = next.Format("Mon 15:04")
		}
		rows = append(rows, row)
	}
	jobs, _ := s.st.Jobs(100)
	s.render(w, "leads.html", page{Title: "Leads", Nav: "leads", Leads: rows, Jobs: jobs, Error: r.URL.Query().Get("err")})
}

func (s *Server) wakeLead(w http.ResponseWriter, r *http.Request) {
	l, ok := s.cfg.Lead(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	r.ParseForm()
	text := strings.TrimSpace(r.FormValue("text"))
	if text == "" {
		text = l.WakePrompt
	} else {
		text = s.cfg.Person + " says (from the docket queue): " + text
	}
	back := "/leads"
	if err := s.Wake(r.Context(), l, text); err != nil {
		back += "?err=" + url.QueryEscape(err.Error())
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) pageBrain(w http.ResponseWriter, r *http.Request) {
	rules, _ := s.st.Rules("approved")
	proposed, _ := s.st.Items("open")
	var rs []store.Item
	for _, it := range proposed {
		if it.Kind == "rule" {
			rs = append(rs, it)
		}
	}
	noise, _ := s.st.RecentNoise(50, false)
	ds, _ := s.st.DecisionsSince(time.Now().AddDate(0, 0, -14).Unix(), 500)
	var corr []store.Decision
	for i := len(ds) - 1; i >= 0; i-- {
		if ds[i].Action == "correction" {
			corr = append(corr, ds[i])
		}
	}
	msg := r.URL.Query().Get("err")
	if m := r.URL.Query().Get("msg"); m != "" {
		msg = m
	}
	s.render(w, "brain.html", page{Title: "Brain", Nav: "brain", Rules: rules, Closed: rs, Corrections: corr, Noise: noise, Error: msg})
}

func (s *Server) proposeNow(w http.ResponseWriter, r *http.Request) {
	n, err := s.ProposeRules(r.Context())
	q := "?msg=" + url.QueryEscape(strconv.Itoa(n)+" rule(s) proposed")
	if err != nil {
		q = "?err=" + url.QueryEscape(err.Error())
	} else if n == 0 {
		q = "?msg=" + url.QueryEscape("Nothing new to propose yet.")
	}
	http.Redirect(w, r, "/brain"+q, http.StatusSeeOther)
}

func (s *Server) retireRule(w http.ResponseWriter, r *http.Request) {
	q := ""
	if err := s.RetireRule(r.PathValue("id")); err != nil {
		q = "?err=" + url.QueryEscape(err.Error())
	}
	http.Redirect(w, r, "/brain"+q, http.StatusSeeOther)
}

func (s *Server) pageHealth(w http.ResponseWriter, r *http.Request) {
	ms, _ := s.st.Machines()
	var rows []machineRow
	known := map[string]bool{}
	for _, m := range ms {
		known[m.Name] = true
		cm, _ := s.cfg.Machine(m.Name)
		status := "ok"
		switch {
		case m.FailingSince > 0 && cm.Mode != "push":
			status = "unreachable since " + time.Unix(m.FailingSince, 0).Format("Mon 15:04")
		case cm.Mode == "push" && time.Since(time.Unix(m.LastSeenAt, 0)) > 5*time.Minute:
			status = "offline (last sync " + age(time.Now(), m.LastSeenAt) + " ago)"
		}
		rows = append(rows, machineRow{Machine: m, Mode: cm.Mode, Status: status})
	}
	for _, cm := range s.cfg.Machines {
		if !known[cm.Name] {
			rows = append(rows, machineRow{Machine: store.Machine{Name: cm.Name}, Mode: cm.Mode, Status: "never seen"})
		}
	}
	sess := s.sessionsByMachine(100)
	quotas, _ := s.st.Quotas()
	b := s.backupStatus()
	s.render(w, "health.html", page{Title: "Health", Nav: "health", Machines: rows, Sessions: sess, Quotas: quotas, Limited: s.LimitedSessions(), Spend: s.LeadSpend(7), Backup: &b})
}

func (s *Server) act(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	a := Action{Kind: r.FormValue("action"), Text: r.FormValue("text"), Project: r.FormValue("project"), Urgency: r.FormValue("urgency")}
	a.Decision, _ = strconv.ParseInt(r.FormValue("decision"), 10, 64)
	if o := r.FormValue("option"); o != "" {
		a.Option, _ = strconv.Atoi(o)
		a.Label = r.FormValue("label")
	}
	a.Asked = r.FormValue("asked")
	switch r.FormValue("until") {
	case "tomorrow":
		t := s.cfg.Now().AddDate(0, 0, 1)
		a.Until = time.Date(t.Year(), t.Month(), t.Day(), 9, 0, 0, 0, t.Location())
	case "week":
		a.Until = time.Now().Add(7 * 24 * time.Hour)
	case "", "hour":
		a.Until = time.Now().Add(time.Hour)
	default:
		// A specific local time, e.g. 2026-11-10T18:00.
		t, err := time.ParseInLocation("2006-01-02T15:04", r.FormValue("until"), s.cfg.loc)
		if err != nil || !t.After(time.Now()) {
			http.Error(w, "until must be hour, tomorrow, week or a future YYYY-MM-DDTHH:MM", http.StatusBadRequest)
			return
		}
		a.Until = t
	}
	before, _, _, _ := s.st.TopDecision(id)
	err := s.Decide(id, a)
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			out := map[string]string{"error": err.Error()}
			if c := (changedError{}); errors.As(err, &c) {
				out["asks"] = c.asks
			}
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(out)
			return
		}
		// The decision this logged, so the toast's Undo takes back this one
		// and nothing else (another tab may have acted since).
		// Nothing logged (a move to where it already is): nothing to undo.
		decision := ""
		if did, _, _, _ := s.st.TopDecision(id); did != before && did != 0 {
			decision = strconv.FormatInt(did, 10)
		}
		json.NewEncoder(w).Encode(map[string]string{"ok": "1", "decision": decision})
		return
	}
	back := r.FormValue("back")
	if !localPath(back) {
		back = "/"
	}
	if err != nil {
		back = "/item/" + url.PathEscape(id) + "?err=" + url.QueryEscape(err.Error())
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) blob(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	if len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(s.blobPath(sha))
	if err != nil {
		http.Error(w, "not fetched from its machine yet", http.StatusNotFound)
		return
	}
	defer f.Close()
	mime := r.URL.Query().Get("type")
	if mime == "" || strings.ContainsAny(mime, "\r\n") {
		mime = "application/octet-stream"
	}
	// Agent-made files are untrusted: whatever type they claim, in any
	// letter case, a page opened from one is inert (no script, no origin).
	// Embedding as <img> or <video> is unaffected. A PDF is the exception:
	// the browser's own viewer shows it (and runs nothing of the page's),
	// and a sandbox would stop that viewer.
	if mt, _, err := mimepkg.ParseMediaType(mime); err == nil && mt == "application/pdf" {
		mime = "application/pdf" // exactly that, never the raw value a browser might read differently
	} else {
		w.Header().Set("Content-Security-Policy", "sandbox")
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	info, _ := f.Stat()
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// recommended reports whether an option is the one the agent recommended:
// the same text, or the option starts with the recommended label ("a" for
// "a: run it again").
func recommended(option, rec string) bool {
	o, r := strings.ToLower(strings.TrimSpace(option)), strings.ToLower(strings.TrimSpace(rec))
	if r == "" {
		return false
	}
	if o == r {
		return true
	}
	if !strings.HasPrefix(o, r) {
		return false
	}
	switch o[len(r)] {
	case ':', ')', '.', ' ', '-', ',':
		return true
	}
	return false
}

// localPath reports whether a redirect target stays on this site: a path
// like /?p=x, never //host, /\host or anything with control characters,
// which browsers may treat as another host.
func localPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\") {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	u, err := url.Parse(p)
	return err == nil && u.Host == "" && u.Scheme == ""
}

// isURL reports a web address, which the sheet shows as a link (a record
// can also be a path in the project, shown as text).
func isURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// asks are the human's questions about an item still waiting for an
// answer (Ask the agent), oldest first; answered ones are in the item's text.
func asks(ds []store.Delivery) []store.Delivery {
	var out []store.Delivery
	for _, d := range ds {
		if d.Kind == "ask" && d.AnsweredAt == 0 && d.Status != "dropped" {
			out = append(out, d)
		}
	}
	return out
}

// askWait is how long a sheet keeps watching for the agent's answer to a
// question: an answer can take a resumed session a few minutes; after that
// the human can come back to it.
const askWait = time.Hour

// asking reports a question asked within askWait that's still unanswered:
// the open sheet reloads when its answer arrives.
func asking(ds []store.Delivery) bool {
	for _, d := range asks(ds) {
		if time.Since(time.Unix(d.CreatedAt, 0)) < askWait {
			return true
		}
	}
	return false
}

// askStatus says where a question is, in a few words.
func askStatus(d store.Delivery) string {
	switch d.Status {
	case "confirmed":
		return "the agent has it"
	case "sent":
		switch d.Method {
		case "resume":
			return "sent to the agent, resuming its session"
		case "mailbox":
			return "in the agent's mailbox on " + d.Machine + "; an ended session gets it when it's resumed"
		}
		return "sent to the agent"
	case "failed":
		if d.Error != "" {
			return "not delivered yet: " + d.Error
		}
		return "not delivered yet"
	case "dropped":
		return "couldn't reach the agent"
	}
	return "on its way to the agent"
}
