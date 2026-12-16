package agentctx

import (
	"strings"
	"testing"
)

func TestMatchAddresses(t *testing.T) {
	peers := []Peer{
		{Machine: "mac", ID: "1843852c-73c1", Name: "Arc LLM code review integration"},
		{Machine: "mac", ID: "21229394-548f", Name: "btw: what is the agent talking about?"},
		{Machine: "tealab", ID: "aa11bb22-cc33", Name: "prep-real"},
		{Machine: "tealab", ID: "dd44ee55-ff66", Name: "twin"},
		{Machine: "mac", ID: "77aa88bb-99cc", Name: "twin"},
		{Machine: "tealab", ID: "0badc0de-0000"},
	}
	machines := []string{"mac", "tealab", "aurora"}
	cases := map[string]string{
		"mac:Arc LLM code review integration":       "1843852c-73c1",
		"  arc llm code review INTEGRATION ":        "1843852c-73c1",
		"MAC: arc llm code review integration":      "1843852c-73c1",
		"btw: what is the agent talking about?":     "21229394-548f", // a colon that isn't a machine
		"mac:btw: what is the agent talking about?": "21229394-548f",
		"prep-real":                   "aa11bb22-cc33",
		"tealab:prep-real [aa11bb22]": "aa11bb22-cc33",
		"twin":                        "dd44ee55-ff66,77aa88bb-99cc",
		"twin [77aa88bb]":             "77aa88bb-99cc",
		"tealab:twin":                 "dd44ee55-ff66",
		"0badc0de":                    "0badc0de-0000",
		"tealab:0badc0":               "0badc0de-0000",
		"0badc":                       "", // too short for an id
		"aurora:prep-real":            "",
		"prep":                        "", // names match whole
		"":                            "",
	}
	for to, want := range cases {
		var got []string
		for _, p := range Match(peers, machines, to) {
			got = append(got, p.ID)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("Match(%q) = %v, want %s", to, got, want)
		}
	}
	if a := peers[5].Address(); a != "tealab:0badc0de" {
		t.Errorf("an unnamed session's address is %s", a)
	}
}

func TestRefsOfTimeOrderedIDs(t *testing.T) {
	a := Peer{Machine: "box", ID: "ses_d82f8651cffeJQTz5qUyGYaI60"}
	b := Peer{Machine: "box", ID: "ses_d82f894d4ffer1aIv2eUaiiSxS"}
	c := Peer{Machine: "box", ID: "019b2a7e-1c3d-7a11-9f00-3c1d2e4f5a6b"}
	d := Peer{Machine: "box", ID: "019b2a7e-1c3d-7b22-8e00-aabbccddeeff"}
	if a.Ref() == b.Ref() || c.Ref() == d.Ref() {
		t.Fatalf("refs collide: %s %s %s %s", a.Ref(), b.Ref(), c.Ref(), d.Ref())
	}
	peers := []Peer{a, b, c, d}
	for _, p := range peers {
		got := Match(peers, []string{"box"}, "box:["+p.Ref()+"]")
		if len(got) != 1 || got[0].ID != p.ID {
			t.Fatalf("[%s] matched %+v", p.Ref(), got)
		}
	}
	claude := Peer{Machine: "box", ID: "4f1c2d3e-aaaa-4bbb-8ccc-0123456789ab"}
	if claude.Ref() != "4f1c2d3e" {
		t.Fatalf("a Claude Code ref changed: %s", claude.Ref())
	}
}

// The start of a time-ordered id says when its session began: a shared
// machine could work it out, so it names nothing.
func TestTimeOrderedIDsArentGuessable(t *testing.T) {
	ses := Peer{Machine: "laptop", ID: "ses_d82e241e3ffeqKiL7eN2"}
	v7 := Peer{Machine: "laptop", ID: "019b2a7e-1c3d-7a11-9f00-3c1d2e4f5a6b"}
	peers := []Peer{ses, v7}
	for _, to := range []string{"ses_d82e", "ses_d82e241e", "laptop:ses_d82e241e", "019b2a7e", "laptop:[019b2a7e]", "laptop:019b2a7e-1c3d"} {
		if got := MatchID(peers, []string{"laptop"}, to); len(got) != 0 {
			t.Errorf("%q matched %v", to, got)
		}
		if got := Match(peers, []string{"laptop"}, to); len(got) != 0 {
			t.Errorf("Match %q matched %v", to, got)
		}
	}
	for _, p := range peers {
		for _, to := range []string{"laptop:[" + p.Ref() + "]", p.ID, "laptop:" + p.ID} {
			if got := MatchID(peers, []string{"laptop"}, to); len(got) != 1 || got[0].ID != p.ID {
				t.Errorf("%q matched %v", to, got)
			}
		}
	}
}
