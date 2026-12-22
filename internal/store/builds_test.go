package store

import (
	"errors"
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

// Only a run started while its idea is on docket's own proposal is recorded,
// and only what was started on the proposal given is called off, once.
func TestWhatsCalledOffIsWhatsRecorded(t *testing.T) {
	s := open(t)
	const idea = "idea-record01"
	file := func(id, source, by string) {
		t.Helper()
		if _, _, err := s.UpsertItem(Item{ID: id, Kind: "ask", Source: source, SessionID: by, Title: id, Project: "site"}); err != nil {
			t.Fatal(err)
		}
	}
	file("dk-proposal", "email", "")
	file("dk-itsplan1", "cli", "sid-agent001")
	if err := s.AddIdea(Idea{ID: idea, Reason: EmailIdeaMark + "t", Project: "site", Title: "x", Status: IdeaQueued}); err != nil {
		t.Fatal(err)
	}
	start := func(run, item, machine string) {
		t.Helper()
		if _, err := s.ClaimIdea(idea, func(x *Idea) error {
			x.Status, x.SessionName, x.ItemID, x.Machine = IdeaStarting, run, item, machine
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	start("build-1", "dk-proposal", "box")
	start("research-2", "", "box")
	start("plans-3", "dk-itsplan1", "box")
	start("build-4", "dk-proposal", "lab")
	s.DB.Exec(`INSERT INTO email_builds(run, idea_id, item_id, machine, created_at) VALUES ('another-5', ?, 'dk-another1', 'box', 1), ('others-6', 'idea-another1', 'dk-proposal', 'box', 1)`, idea)
	if _, err := s.ClaimIdea(idea, func(x *Idea) error { x.SessionName = "refused-7"; return errors.New("no longer queued") }); err == nil {
		t.Fatal("claimed")
	}
	var recorded string
	s.DB.QueryRow(`SELECT group_concat(run, ' ') FROM (SELECT run FROM email_builds ORDER BY rowid)`).Scan(&recorded)
	if recorded != "build-1 build-4 another-5 others-6" {
		t.Errorf("recorded %s", recorded)
	}
	off := func(edit func(*Idea) error) (out string) {
		t.Helper()
		runs, _ := s.CallOff(idea, "dk-proposal", "why", edit)
		for _, r := range runs {
			out += r.Name + "@" + r.Machine + " "
		}
		return out
	}
	if got := off(func(*Idea) error { return errors.New("not now") }); got != "" || len(s.RunsToStop()) != 0 {
		t.Errorf("refused, and it called off %s", got)
	}
	if got := off(func(x *Idea) error { x.Status = IdeaSaved; return nil }); got != "build-4@lab build-1@box " {
		t.Errorf("called off %s", got)
	}
	if got := off(func(x *Idea) error { return nil }); got != "" || len(s.RunsToStop()) != 2 {
		t.Errorf("called off again: %s, with %d to stop", got, len(s.RunsToStop()))
	}
}

// Build it chosen again on shipped work before this version built such work
// again did nothing then, so the upgrade doesn't start it now. Chosen again
// after the upgrade, it's built.
func TestUpgradeLeavesAnOldBuildAgainAlone(t *testing.T) {
	s := open(t)
	item, _, err := s.UpsertItem(Item{ID: "dk-shipped1", Kind: "ask", Source: "email", Title: "Shipped", Project: "site"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddIdea(Idea{ID: "idea-shipped1", Reason: EmailIdeaMark + "x", Project: "site", Title: "Shipped", Route: "build", Status: IdeaBuilt, ItemID: item}); err != nil {
		t.Fatal(err)
	}
	s.DB.Exec(`UPDATE ideas SET ended_at=100 WHERE id='idea-shipped1'`)
	s.DB.Exec(`UPDATE items SET status='answered', answer='Chose: Build it.', answered_at=200 WHERE id=?`, item)
	if l, _ := s.EmailIdeasToBuild(); len(l) != 1 {
		t.Fatalf("setup: %d to build", len(l))
	}
	s.DB.Exec(`DELETE FROM kv WHERE k='upgrade:builds'`)
	if err := upgradeBuilds(s.DB); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.EmailIdeasToBuild(); len(l) != 0 {
		t.Fatalf("the upgrade would build it: %+v", l)
	}
	s.DB.Exec(`UPDATE items SET answered_at=300 WHERE id=?`, item)
	if l, _ := s.EmailIdeasToBuild(); len(l) != 1 {
		t.Fatalf("chosen again after the upgrade: %d to build", len(l))
	}
}
