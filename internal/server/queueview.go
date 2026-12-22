package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/blobspire/docket/internal/store"
)

// queueView is everything the docket page shows.
type queueView struct {
	Sort    string // priority | deadline | newest | az
	Mode    string // all | now | project | place
	Project string
	Place   string
	Heading string
	Desc    string // the project's description, in a project view

	Need, Waiting      int // in this view: open items, and ones waiting on agents
	NowCount, AllCount int // open items everywhere, for the sidebar
	SideProjects       []sideEntry
	SidePlaces         []sideEntry

	Answers  []newAnswer // answers on items the lists below don't show (All view)
	Now      []itemView  // the act-now band
	Sections []section
	Snoozed  []itemView
	Email    *emailSection // the bottom of the All view, when email is set up
	Progress *progressFold // what agents finished lately, folded under the action items

	FirstRun bool // nothing has ever been filed: the empty page says how

	ProjectInfo *store.Project // project view: for the edit form
	Projects    []string       // every project name, for "move to"
}

// progressFold is the docket's folded list of recent progress entries: what
// agents finished, which never asks for the human's attention.
type progressFold struct {
	Key     string     // the fold's name, so it stays open or closed
	Entries []itemView // newest first
	Today   int        // posted since midnight
}

// progressDays is how far back the docket's Progress fold reaches; the
// timeline keeps everything.
const progressDays = 3

type sideEntry struct {
	Name, Desc string
	Count      int
	HasNow     bool
	On         bool
	URL        string
}

// section is one project's part of the docket (or, in a project view, the
// whole list): its open items, then the ones waiting on agents, folded.
type section struct {
	Title, Desc, URL string // no Title: the view's own list
	Key              string // the view's own list: which project
	Rows             []itemView
	Waiting          []itemView
	Stuck            int // waiting items whose answer hasn't reached the agent
}

// WaitKey names a section's "Waiting on agents" fold, so it stays open or
// closed across refreshes.
func (s section) WaitKey() string {
	if s.Title == "" {
		return "view:" + s.Key
	}
	return "p:" + s.Title
}

// itemView is one row (or the item sheet): the item and what its row shows.
type itemView struct {
	Ranked
	List        string // docket | stash | list (the other pages)
	ShowProject bool
	Images      []store.Evidence // fetched images, for thumbnails and the viewer
	Docs        int              // other attachments
	Delivery    store.Delivery   // its answer's latest delivery
	LastAction  string           // the human's latest logged action on it
	Projects    []string         // where it can be moved
	Person      string
	Idea        string          // the idea it proposes a plan for (docket propose)
	Email       *emailItem      // an email reply: its thread
	Check       *emailCheck     // an alert about email: when docket tries again
	Talk        *talkView       // its conversation with agents (on its sheet)
	TalkState   store.TalkState // what its row says about that conversation
	Asks        string          // on the sheet: whatItAsks
}

// AnswerVerb and AnswerWhat split Answered for templates.
func (v itemView) AnswerVerb() string { a, _ := v.Answered(); return a }
func (v itemView) AnswerWhat() string { _, b := v.Answered(); return b }

// DeliveryText and Stuck split DeliveryNote for templates.
func (v itemView) DeliveryText() string { a, _ := v.DeliveryNote(); return a }
func (v itemView) Stuck() bool          { _, b := v.DeliveryNote(); return b }

// whatItAsks identifies what an item asks: it changes when that does, and
// not when the item is answered, closed or opened again, or as its files
// are copied over.
func whatItAsks(it store.Item, files []store.Evidence) string {
	var names []string
	for _, f := range files {
		names = append(names, f.Name+" "+f.SHA256)
	}
	sort.Strings(names)
	b, _ := json.Marshal([]any{it.Kind, it.Title, it.Body, it.Options, it.Recommend, names})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// NoStash reports an item docket closes itself once its condition clears
// (a watchdog alert, a failing login): stashing it means nothing.
func (v itemView) NoStash() bool {
	return v.Source == "watchdog" || v.Source == "stop_failure" || v.Kind == "rule"
}

// Waiting reports a docket item whose answer is with its agent.
func (v itemView) Waiting() bool {
	return v.Status == "answered" || v.Status == "delivered"
}

// CanHandOff reports an item still waiting on the human that its agent could
// be asked to do itself (a task or an issue it filed): its dock and its row
// offer "Have the agent do it".
func (v itemView) CanHandOff() bool {
	return canHandOff(v.Item) && !v.Kept() && !v.Waiting()
}

// Closed reports an item that's no longer on the docket's to-do list.
func (v itemView) Closed() bool { return closedStatus(v.Status) }

// Kept reports an item on the Stash, closed, or a progress entry: nothing on
// it waits for the human.
func (v itemView) Kept() bool { return v.Stashed() || v.Closed() || v.Logged() }

// Logged reports a progress entry: a line on the project's timeline.
func (v itemView) Logged() bool { return v.Status == store.StatusLogged }

// Stashed reports an item on the Stash.
func (v itemView) Stashed() bool {
	return v.StashedAt >= store.StashCutoff() && v.Status != "open" && v.Status != "snoozed" && v.Status != "maybe"
}

// settleTime is how long after filing a change still counts as part of the
// filing (the agent adding to what it just filed, docket filling in the
// project): a row says "updated" only for changes after that.
const settleTime = 10 * time.Minute

// UpdatedAgo is when the item last changed ("6d ago"), which its row shows
// beside when it was filed. It's empty when nothing changed after the filing,
// or when the two would read the same. A week with no change fades the row
// (Stale), so this is what explains a faded row.
func (v itemView) UpdatedAgo() string {
	return updatedAgo(time.Now(), v.CreatedAt, v.UpdatedAt)
}

func updatedAgo(now time.Time, created, updated int64) string {
	if updated-created < int64(settleTime/time.Second) {
		return ""
	}
	if u := agoAt(now, updated); u != agoAt(now, created) {
		return u
	}
	return ""
}

// Thumbs is the images a row shows (two at most).
func (v itemView) Thumbs() []store.Evidence {
	if len(v.Images) > 2 {
		return v.Images[:2]
	}
	return v.Images
}

// MoreImages is how many images the row's thumbnails leave out.
func (v itemView) MoreImages() int {
	if len(v.Images) > 2 {
		return len(v.Images) - 2
	}
	return 0
}

// Answered describes the human's answer in their own terms: "You chose" and
// the option, "You replied" and the words, "You approved".
func (v itemView) Answered() (verb, what string) {
	verb, what, _ = v.answerParts()
	return verb, what
}

// StashNote is what a stashed item's banner says of a close since the
// stash: one the agent made after the human stashed it while it waited on
// the agent ("" otherwise).
func (v itemView) StashNote() string {
	if !v.Closed() || v.LastAction != store.StashKept {
		return ""
	}
	return v.ClosedHow()
}

// AnswerNote is the note the human typed with a choice, an approval or a
// decline ("" if none).
func (v itemView) AnswerNote() string {
	_, _, note := v.answerParts()
	return clip(note, 80)
}

func (v itemView) answerParts() (verb, what, note string) {
	a := strings.TrimSpace(v.Answer)
	switch {
	case a == "":
		return "", "", ""
	case strings.HasPrefix(a, "Chose: "):
		// The longest option that fits: "v1.2" is a prefix of "v1.2.1".
		best, note := "", ""
		for _, o := range v.Options {
			if rest, ok := strings.CutPrefix(a, "Chose: "+o+"."); ok && len(o) >= len(best) {
				best, note = o, strings.TrimSpace(rest)
			}
		}
		if best != "" {
			return "You chose", best, note
		}
		return "You chose", strings.TrimSuffix(strings.TrimPrefix(a, "Chose: "), "."), ""
	case strings.HasPrefix(a, "Approved."):
		return "You approved it", "", strings.TrimSpace(strings.TrimPrefix(a, "Approved."))
	case strings.HasPrefix(a, "Declined: don't do this."):
		return "You declined it", "", strings.TrimSpace(strings.TrimPrefix(a, "Declined: don't do this."))
	case strings.HasPrefix(a, "Declined: "):
		return "You declined it", "", ""
	case strings.HasPrefix(a, handOffMark):
		return "You handed it back", clip(handOffNote(a), 80), ""
	}
	return "You replied", clip(a, 80), ""
}

// DeliveryNote says where a waiting item's answer is, and whether it's stuck.
func (v itemView) DeliveryNote() (note string, stuck bool) {
	if v.Status == "delivered" {
		if v.Session.State == "busy" {
			return "The agent is on it", false
		}
		return "Delivered, no reply yet", false
	}
	if v.Delivery.Status == "dropped" && v.Delivery.Error == store.NeverAcked {
		return "Sent " + strconv.Itoa(v.Delivery.Attempts) + " times, but the laptop never confirmed it got it", true
	}
	if v.Delivery.Status == "dropped" {
		return "It won't reach the agent: " + firstNonEmptyStr(clip(strings.TrimSpace(v.Delivery.Error), 90), "its session is gone"), true
	}
	if e := strings.TrimSpace(v.Delivery.Error); e != "" && v.Delivery.Status == "pending" {
		return "Not delivered yet: " + clip(e, 90), true
	}
	// A session without docket's hooks can't confirm it (nor is it retried).
	if v.Delivery.Status == "sent" && v.Session.ID != "" && !v.Session.HasPlugin {
		return "Sent; this session has no docket hooks to confirm it", false
	}
	// Sent, retried, and still never confirmed: it may never have arrived.
	if v.Delivery.Status == "sent" && v.Delivery.Attempts >= 4 && time.Since(time.Unix(v.Delivery.SentAt, 0)) > 15*time.Minute {
		return "Sent, but the agent never confirmed it", true
	}
	return "On its way to the agent", false
}

// ClosedHow says how a closed (or stashed) item got that way.
func (v itemView) ClosedHow() string {
	res := strings.TrimRight(strings.TrimSpace(v.Resolution), ".")
	how := v.closedHow(res)
	// The agent closed it after the human's close (not a record an older
	// docket's reopen left behind).
	if agentToo := v.AgentClosedAt > 0 && v.AgentClosedAt >= v.ResolvedAt && v.Closed(); !agentToo {
	} else if n := strings.TrimRight(strings.TrimSpace(v.AgentNote), "."); n != "" {
		how += "; the agent's note: " + n
	} else {
		how += "; the agent closed it too"
	}
	return how
}

func (v itemView) closedHow(res string) string {
	// A stash that kept an item waiting on its agent (stashKept) closed
	// nothing: if it's closed now, the agent closed it.
	if verb, what := v.Answered(); verb != "" && (v.Waiting() || v.LastAction == "answer" || v.LastAction == "choose" || v.LastAction == "approve" || v.LastAction == "decline" ||
		v.LastAction == store.StashKept) {
		if what != "" {
			verb += " “" + what + "”"
		}
		if n := v.AnswerNote(); n != "" {
			verb += ", with the note “" + n + "”"
		}
		if v.Delivery.Status == "dropped" && v.Delivery.Error == store.NeverAcked {
			verb += " (the laptop never confirmed it got it)"
		} else if v.Delivery.Status == "dropped" && v.Delivery.CreatedAt >= v.AnsweredAt {
			verb += " (it never went out)"
		}
		if v.Status == "done" && res != "Stashed" {
			if res != "" && res != "resolved by the agent" {
				verb += "; the agent closed it: " + res
			} else {
				verb += "; the agent closed it"
			}
		}
		return verb
	}
	switch v.Status {
	case "done":
		switch {
		case v.LastAction == "stash":
			return "You stashed it"
		case v.LastAction == "done" || v.LastAction == "unstash":
			if res != "" && res != "Stashed" {
				return "You marked it done: " + res
			}
			return "You marked it done"
		case strings.HasPrefix(res, "merged into "):
			return "Merged into " + strings.TrimPrefix(res, "merged into ")
		case v.NoStash() && v.Kind != "rule" && res != "" && res != "resolved by the agent":
			// docket closes its own alerts (an agent can too): what it wrote
			// says why, so no "The agent closed it".
			r, n := utf8.DecodeRuneInString(res)
			return string(unicode.ToUpper(r)) + res[n:]
		case res == "" || res == "resolved by the agent":
			return "The agent closed it"
		}
		return "The agent closed it: " + res
	case "dismissed":
		if v.LastAction == "noise" {
			if _, note, ok := strings.Cut(res, "time: "); ok {
				return "Not worth your time: “" + note + "”"
			}
			return "Not worth your time"
		}
		if res != "" {
			return "Dismissed: " + res
		}
		return "Dismissed"
	case "expired":
		// docket writes "expired: no longer relevant…"; keep one "Expired".
		if r := strings.TrimSpace(res); len(r) >= 8 && strings.EqualFold(r[:8], "expired:") {
			res = strings.TrimSpace(r[8:])
		}
		if res != "" && !strings.EqualFold(res, "expired") {
			return "Expired: " + res
		}
		return "Expired"
	}
	return res
}

// SessionTitle names the session an item came from.
func (v itemView) SessionTitle() string {
	if v.Session.Name != "" {
		return v.Session.Name
	}
	if v.Session.Cwd != "" {
		return project(v.Session.Cwd)
	}
	if v.Cwd != "" {
		return project(v.Cwd)
	}
	return ""
}

// SessionState says what the item's session is doing, in words.
func (v itemView) SessionState() string {
	switch v.Session.State {
	case "busy":
		return "working"
	case "idle":
		return "idle"
	case "waiting":
		if v.Session.WaitingFor != "" {
			return "waiting: " + v.Session.WaitingFor
		}
		return "waiting"
	case "ended":
		if v.Session.EndedAt > 0 {
			return "ended " + age(time.Now(), v.Session.EndedAt) + " ago"
		}
		return "ended"
	}
	return v.Session.State
}

// sessionIDOK is what a Claude Code session id looks like. Anything else
// (an agent can report any id) never goes into a command to paste.
var sessionIDOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// ResumeCommand resumes the item's ended session in a terminal.
func (v itemView) ResumeCommand() string {
	if v.Session.State != "ended" || !sessionIDOK.MatchString(v.Session.ID) || !printable(v.Session.Cwd) {
		return ""
	}
	cmd := "claude --resume " + shellQuote(v.Session.ID)
	if cwd := v.Session.Cwd; cwd != "" {
		cmd = "cd " + shellQuote(cwd) + " && " + cmd
	}
	return cmd
}

// printable reports text with no control characters: quoting stops the
// shell, but not a terminal reading escape codes from a paste.
func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return true
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// Link builds a docket URL that keeps the current sort.
func (q *queueView) Link(project, place string, now bool) string {
	return q.link(project, place, now, false)
}

// link leaves the default sort out of the URL unless explicit, which the
// sort menu wants: choosing Priority must say so, to replace a remembered
// choice.
func (q *queueView) link(project, place string, now, explicit bool) string {
	v := url.Values{}
	switch {
	case now:
		v.Set("view", "now")
	case project != "":
		v.Set("p", project)
	case place != "":
		v.Set("place", place)
	}
	if q.Sort != "" && (explicit || q.Sort != "priority") {
		v.Set("sort", q.Sort)
	}
	if len(v) == 0 {
		return "/"
	}
	return "/?" + v.Encode()
}

// SortLink is the current view with another sort order.
func (q *queueView) SortLink(by string) string {
	saved := q.Sort
	q.Sort = by
	defer func() { q.Sort = saved }()
	return q.link(q.Project, q.Place, q.Mode == "now", true)
}

// SortName is the current sort order, as the menu names it.
func (q *queueView) SortName() string {
	return map[string]string{"priority": "Priority", "deadline": "Deadline", "newest": "Newest", "az": "A–Z"}[q.Sort]
}

// Empty reports a view with nothing that needs the human.
func (q *queueView) Empty() bool { return q.Need == 0 }

// rows turns ranked items into rows, with their thumbnails and deliveries.
func (s *Server) rows(rs []Ranked, list string, showProject bool, projects []string) []itemView {
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.ID
	}
	ev := s.st.EvidenceFor(ids)
	ds := s.st.LatestDeliveries(ids) // a closed item's too: one that never went out says so
	var last map[string]string
	if list != "docket" {
		last = s.st.LastDecisions(ids)
	}
	ideas := s.st.IdeaItems()
	talk := s.st.TalkStates()
	out := make([]itemView, len(rs))
	for i, r := range rs {
		v := itemView{Ranked: r, List: list, ShowProject: showProject, Delivery: ds[r.ID], LastAction: last[r.ID], Person: s.cfg.Person, Idea: ideas[r.ID], TalkState: talk[r.ID]}
		if projects != nil {
			v.Projects = withProject(projects, projectName(r.Item))
		}
		for _, e := range ev[r.ID] {
			if e.Fetched && strings.HasPrefix(e.Mime, "image/") {
				v.Images = append(v.Images, e)
			} else if !e.Gone {
				v.Docs++
			}
		}
		out[i] = v
	}
	return out
}

// withProject makes sure an item's own project is among the choices, so its
// "move to" select shows where it is (an archived or unsorted one included).
func withProject(names []string, p string) []string {
	for _, n := range names {
		if n == p {
			return names
		}
	}
	out := append(append([]string(nil), names...), p)
	sort.Slice(out, func(i, j int) bool { return projectLess(out[i], out[j]) })
	return out
}

func (s *Server) buildQueue(query url.Values) (*queueView, error) {
	open, waiting, snoozed, err := s.Queue()
	if err != nil {
		return nil, err
	}
	// Email replies live in their own sections at the bottom, never in a
	// project's section, the Act now band or the counts.
	open, emailOpen := splitEmail(open)
	waiting, emailWait := splitEmail(waiting)
	q := &queueView{Sort: query.Get("sort"), Project: store.Slug(query.Get("p")), Place: store.Slug(query.Get("place"))}
	if !sortOK(q.Sort) {
		q.Sort = "priority"
	}
	switch {
	case query.Get("view") == "now":
		q.Mode = "now"
	case q.Project != "":
		q.Mode = "project"
	case q.Place != "":
		q.Mode = "place"
	default:
		q.Mode = "all"
	}

	// Sidebar: every known project (muted when nothing needs you there),
	// then places in use. An archived project drops out of the sidebar once
	// nothing is open in it.
	projects, _ := s.st.Projects(true)
	desc := map[string]string{}
	count, hasNow, placeCount := map[string]int{}, map[string]bool{}, map[string]int{}
	for _, p := range projects {
		desc[p.Name] = p.Description
		if !p.Archived {
			count[p.Name] += 0
		}
	}
	for _, r := range open {
		p := projectName(r.Item)
		count[p]++
		q.AllCount++
		if r.Urgency == "now" {
			hasNow[p] = true
			q.NowCount++
		}
		if r.Place != "" {
			placeCount[r.Place]++
		}
	}
	for _, r := range waiting {
		count[projectName(r.Item)] += 0 // its project stays in the sidebar
	}
	var names []string
	for p := range count {
		names = append(names, p)
	}
	sort.Slice(names, func(i, j int) bool { return projectLess(names[i], names[j]) })
	// Where items can be moved: real projects ("unsorted" only shows as an
	// unsorted item's own current place).
	for _, n := range names {
		if n != store.Unsorted {
			q.Projects = append(q.Projects, n)
		}
	}
	for _, p := range names {
		q.SideProjects = append(q.SideProjects, sideEntry{Name: p, Desc: desc[p], Count: count[p], HasNow: hasNow[p], On: q.Mode == "project" && q.Project == p, URL: q.Link(p, "", false)})
	}
	var places []string
	for p := range placeCount {
		places = append(places, p)
	}
	sort.Strings(places)
	for _, p := range places {
		q.SidePlaces = append(q.SidePlaces, sideEntry{Name: p, Count: placeCount[p], On: q.Mode == "place" && q.Place == p, URL: q.Link("", p, false)})
	}

	// What this view shows.
	in := func(r Ranked) bool {
		switch q.Mode {
		case "now":
			return r.Urgency == "now"
		case "project":
			return projectName(r.Item) == q.Project
		case "place":
			return r.Place == q.Place
		}
		return true
	}
	var shown, wait, snz []Ranked
	for _, r := range open {
		if in(r) {
			shown = append(shown, r)
		}
	}
	if q.Mode != "now" {
		for _, r := range waiting {
			if in(r) {
				wait = append(wait, r)
			}
		}
		for _, r := range snoozed {
			if in(r) {
				snz = append(snz, r)
			}
		}
	}
	SortItems(shown, q.Sort)
	// The longest-waiting answer first.
	sort.SliceStable(wait, func(i, j int) bool { return wait[i].AnsweredAt < wait[j].AnsweredAt })
	SortItems(snz, q.Sort)
	q.Need, q.Waiting = len(shown), len(wait)

	byProj := q.Mode != "project"
	var now, rest []Ranked
	for _, r := range shown {
		if r.Urgency == "now" && q.Mode != "now" {
			now = append(now, r)
		} else {
			rest = append(rest, r)
		}
	}
	q.Now = s.rows(now, "docket", byProj, q.Projects)
	q.Snoozed = s.rows(snz, "docket", byProj, q.Projects)

	switch q.Mode {
	case "all":
		q.Heading = "All"
		q.FirstRun = q.Need == 0 && !s.st.AnyFiled()
	case "now":
		q.Heading = "Act now"
	case "project":
		q.Heading = q.Project
		q.Desc = desc[q.Project]
		if p, ok := s.st.GetProject(q.Project); ok {
			q.ProjectInfo = &p
		}
	case "place":
		q.Heading = q.Place
		q.Desc = "Everything that needs you there, so one trip covers it."
	}
	switch q.Mode {
	case "now":
		if len(rest) > 0 {
			q.Sections = []section{{Rows: s.rows(rest, "docket", true, q.Projects)}}
		}
	case "project":
		sec := section{Key: q.Project, Rows: s.rows(rest, "docket", false, q.Projects), Waiting: s.rows(wait, "docket", false, q.Projects)}
		sec.countStuck()
		if len(sec.Rows)+len(sec.Waiting) > 0 {
			q.Sections = []section{sec}
		}
	default:
		q.Sections = s.byProject(rest, wait, desc, q)
	}
	if q.Mode == "all" || q.Mode == "project" {
		q.Progress = s.progressFold(q.Project)
	}
	if q.Mode == "all" {
		listed := map[string]bool{}
		for _, rs := range [][]Ranked{open, waiting, snoozed, emailOpen, emailWait} {
			for _, r := range rs {
				listed[r.ID] = true
			}
		}
		q.Answers = s.newAnswers(s.st.TalkStates(), listed)
	}
	if q.Mode == "all" && s.cfg.Email.On() {
		q.Email = s.buildEmail(emailOpen, emailWait, q.Projects)
	}
	return q, nil
}

// progressFold gathers the last few days of progress entries (one project's,
// or every project's), or nil when there are none.
func (s *Server) progressFold(project string) *progressFold {
	now := s.cfg.Now()
	items, err := s.st.RecentProgress(project, now.AddDate(0, 0, -progressDays).Unix(), 40)
	if err != nil || len(items) == 0 {
		return nil
	}
	f := &progressFold{Key: "progress:" + firstNonEmptyStr(project, "all"), Entries: s.rows(ranked(items), "list", project == "", nil)}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	for _, it := range items {
		if it.CreatedAt >= midnight {
			f.Today++
		}
	}
	return f
}

// Agent names who posted an item: its session's name, else its lead, else
// its machine.
func (v itemView) Agent() string {
	return firstNonEmptyStr(v.Session.Name, v.Lead, v.Machine)
}

func (sec *section) countStuck() {
	for _, w := range sec.Waiting {
		if _, stuck := w.DeliveryNote(); stuck {
			sec.Stuck++
		}
	}
}

func projectName(it store.Item) string {
	if it.Project == "" {
		return store.Unsorted
	}
	return it.Project
}

// sortOK is a sort order the docket page knows.
func sortOK(by string) bool {
	switch by {
	case "priority", "deadline", "newest", "az":
		return true
	}
	return false
}

// projectLess sorts projects A–Z with "unsorted" last.
func projectLess(a, b string) bool {
	if (a == store.Unsorted) != (b == store.Unsorted) {
		return b == store.Unsorted
	}
	return a < b
}

// byProject splits the docket into one section per project, in the order of
// each project's most pressing item (so a project with something due soon
// comes first). Projects with only answers waiting on agents come last.
// Sorted A–Z, projects go by name instead (items in each keep priority
// order), and the waiting-only ones still come last.
func (s *Server) byProject(rest, wait []Ranked, desc map[string]string, q *queueView) []section {
	idx := map[string]int{}
	var order []string
	rows, waits := map[string][]Ranked{}, map[string][]Ranked{}
	for _, r := range rest {
		p := projectName(r.Item)
		if _, ok := idx[p]; !ok {
			idx[p] = len(order)
			order = append(order, p)
		}
		rows[p] = append(rows[p], r)
	}
	var waitOnly []string
	for _, r := range wait {
		p := projectName(r.Item)
		if _, ok := idx[p]; !ok {
			idx[p] = -1
			waitOnly = append(waitOnly, p)
		}
		waits[p] = append(waits[p], r)
	}
	sort.Slice(waitOnly, func(i, j int) bool { return projectLess(waitOnly[i], waitOnly[j]) })
	if q.Sort == "az" {
		sort.Slice(order, func(i, j int) bool { return projectLess(order[i], order[j]) })
	}
	var out []section
	for _, p := range append(order, waitOnly...) {
		sec := section{Title: p, Desc: desc[p], URL: q.Link(p, "", false), Rows: s.rows(rows[p], "docket", false, q.Projects), Waiting: s.rows(waits[p], "docket", false, q.Projects)}
		sec.countStuck()
		out = append(out, sec)
	}
	return out
}
