package record

import "testing"

func TestAgentNameAndSessionID(t *testing.T) {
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
