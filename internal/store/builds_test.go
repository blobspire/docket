package store

import (
	"testing"
)

// Builds that were under way before docket recorded them are recorded, once:
// the ones started for docket's own proposal, where it's known which machine
// they're on.
func TestUpgradeRecordsBuildsUnderWay(t *testing.T) {
	s := open(t)
	for _, c := range []struct {
		id, reason, dictation, source, filedBy, run, session, sessionIs string
		want                                                            bool
	}{
		{id: "idea-building", run: "idea-building-1", session: "sid-building", sessionIs: "idea-building", want: true},
		{id: "idea-starting", run: "idea-starting-2", want: true},
		{id: "idea-notyet01"},
		{id: "idea-taken001", run: "idea-taken001-1", session: "sid-someone", sessionIs: ""},
		{id: "idea-itsplan1", run: "idea-itsplan1-1", session: "sid-plan", sessionIs: "idea-itsplan1", source: "cli", filedBy: "sid-plan"},
		{id: "idea-dictated", run: "idea-dictated-1", dictation: "dict-1"},
		{id: "idea-another1", run: "idea-another1-1", reason: "because"},
	} {
		if c.reason == "" {
			c.reason = EmailIdeaMark + c.id
		}
		if c.source == "" {
			c.source = "email"
		}
		item, _, err := s.UpsertItem(Item{ID: "dk-" + c.id, Kind: "ask", Source: c.source, SessionID: c.filedBy, Title: c.id, Project: "site"})
		if err != nil {
			t.Fatal(err)
		}
		if c.session != "" {
			if err := s.PatchSession(c.session, SessionPatch{Machine: Str("box"), Idea: Str(c.sessionIs)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.AddIdea(Idea{ID: c.id, DictationID: c.dictation, Reason: c.reason, Project: "site", Title: c.id, Route: "build", Status: IdeaBuilding,
			SessionName: c.run, SessionID: c.session, Machine: "box", ItemID: item}); err != nil {
			t.Fatal(err)
		}
		s.DB.Exec(`DELETE FROM kv WHERE k='upgrade:builds'`)
		for range 2 {
			if err := upgradeBuilds(s.DB); err != nil {
				t.Fatal(err)
			}
		}
		var machine, for_ string
		err = s.DB.QueryRow(`SELECT machine, item_id FROM email_builds WHERE idea_id=? AND run=?`, c.id, c.run).Scan(&machine, &for_)
		if (err == nil) != c.want || c.want && (machine != "box" || for_ != item) {
			t.Errorf("%s: recorded %v, want %v (on %q, for %q)", c.id, err == nil, c.want, machine, for_)
		}
		if x, _, _ := s.GetSession(c.session); c.session != "" && (x.Run == c.run) != c.want {
			t.Errorf("%s: its session's run is %q", c.id, x.Run)
		}
	}

	// Only once: after that, each is recorded as it's started.
	s.DB.Exec(`DELETE FROM email_builds`)
	if err := upgradeBuilds(s.DB); err != nil {
		t.Fatal(err)
	}
	var n int
	if s.DB.QueryRow(`SELECT COUNT(*) FROM email_builds`).Scan(&n); n != 0 {
		t.Errorf("recorded %d again", n)
	}
}
