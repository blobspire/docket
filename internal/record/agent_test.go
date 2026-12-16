package record

import "testing"

func stubNearest(t *testing.T, agent string) {
	old := NearestAgent
	NearestAgent = func() string { return agent }
	t.Cleanup(func() { NearestAgent = old })
}

func TestAgentNameAndSessionID(t *testing.T) {
	stubNearest(t, "")
	for _, c := range []struct {
		env         map[string]string
		agent, sess string
	}{
		{map[string]string{"CLAUDE_CODE_SESSION_ID": "c1", "DOCKET_SESSION": "d1"}, "claude", "d1"},
		{map[string]string{"CLAUDE_CODE_SESSION_ID": "c1"}, "claude", "c1"},
		{map[string]string{"CODEX_THREAD_ID": "019b", "CLAUDE_CODE_SESSION_ID": "c1", "DOCKET_SESSION": "d1"}, "codex", "019b"},
		{map[string]string{"OPENCODE_SESSION_ID": "ses_x", "DOCKET_SESSION": "d1"}, "opencode", "ses_x"},
		{map[string]string{"DOCKET_AGENT": "codex", "CODEX_THREAD_ID": "019b"}, "codex", "019b"},
		{map[string]string{"DOCKET_AGENT": "bogus", "CLAUDE_CODE_SESSION_ID": "c1"}, "claude", "c1"},
	} {
		get := func(k string) string { return c.env[k] }
		if a, s := AgentName(get), SessionID(get); a != c.agent || s != c.sess {
			t.Errorf("%v: agent %q session %q, want %q %q", c.env, a, s, c.agent, c.sess)
		}
	}
}

// Each CLI's variables reach whatever it starts (a tmux server included):
// the nearest agent process decides.
func TestAgentFromAncestry(t *testing.T) {
	env := map[string]string{"CODEX_THREAD_ID": "019b", "OPENCODE_SESSION_ID": "ses_x", "CLAUDE_CODE_SESSION_ID": "c1", "DOCKET_SESSION": "d1"}
	get := func(k string) string { return env[k] }
	for agent, sess := range map[string]string{"claude": "d1", "codex": "019b", "opencode": "ses_x"} {
		stubNearest(t, agent)
		if a, s := AgentName(get), SessionID(get); a != agent || s != sess {
			t.Errorf("under %s: agent %q session %q", agent, a, s)
		}
	}
	// docket's hooks say which CLI runs them.
	stubNearest(t, "codex")
	env["DOCKET_AGENT"] = "claude"
	if a := AgentName(get); a != "claude" {
		t.Errorf("DOCKET_AGENT ignored: %q", a)
	}
}
