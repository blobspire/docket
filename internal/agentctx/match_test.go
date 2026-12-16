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
