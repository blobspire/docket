package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Login is what claude says about who's signed in on this machine.
type Login struct {
	In      bool
	Expires time.Time // when it has to be signed in to again: zero if never, or Known is false
	Known   bool      // claude said when it expires (or that it doesn't)
}

// Out reports that claude can't be used: nobody is signed in, or the login
// has run out.
func (l Login) Out(now time.Time) bool {
	return !l.In || l.Known && !l.Expires.IsZero() && !l.Expires.After(now)
}

// SignedOut is the error for a session that wasn't started because claude
// is signed out on its machine. It may cross machines as text (IsSignedOut).
const SignedOut = "Claude is signed out on this machine"

// IsSignedOut reports whether an error's text is (or wraps) SignedOut.
func IsSignedOut(text string) bool { return strings.Contains(text, SignedOut) }

// CheckLogin asks claude who's signed in, which runs no model. An error
// means it can't tell, not that claude is signed out.
func CheckLogin(ctx context.Context, claude string) (Login, error) {
	cmd := exec.CommandContext(ctx, claude, "auth", "status")
	cmd.Env = append(os.Environ(), "DOCKET_INTERNAL=1")
	cmd.WaitDelay = time.Second // don't wait on a child that keeps its output open
	out, _ := cmd.Output()      // exits 1 when signed out, and still says so
	var st struct {
		In      *bool           `json:"loggedIn"`
		Expires json.RawMessage `json:"loginExpiresAt"` // a time or null; absent on an older claude
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return Login{}, err
	}
	if st.In == nil {
		return Login{}, errors.New("claude didn't say whether it's signed in")
	}
	l := Login{In: *st.In}
	switch at := ""; {
	case len(st.Expires) == 0:
	case string(st.Expires) == "null":
		l.Known = true
	case json.Unmarshal(st.Expires, &at) == nil:
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			l.Expires, l.Known = t, true
		}
	}
	return l, nil
}
