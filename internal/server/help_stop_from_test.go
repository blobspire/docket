package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blobspire/docket/internal/record"
	"github.com/blobspire/docket/internal/store"
)

// Review round 13: main made session.started/trusted count only from the machine a
// start was for (StartResultFrom; "start ids are guessable from their
// neighbours") and minted starts with ulid.Fresh. Ask's session.stopped
// (helper stops on a laptop) still takes any machine's report: the start is
// consumed before the machine check, so the laptop's own report later
// changes nothing.
func TestAHelperStopResultOnlyFromItsMachine(t *testing.T) {
	e := newEnv(t, askCfg)
	st := e.s.st
	st.AddStart(store.Start{ID: "01STOP0000000000000000MAC1", Machine: "mac", Op: "stop", Name: "help-x-run"})
	p, _ := json.Marshal(map[string]any{"start_id": "01STOP0000000000000000MAC1", "ok": false, "error": "no"})
	e.sendFrom(t, "lab", record.Record{Event: "session.stopped", Payload: p})
	starts, _ := st.Starts("mac", "")
	if len(starts) != 1 || starts[0].Status != "pending" {
		t.Errorf("another machine's stop report consumed the laptop's stop start: %+v", starts)
	}
}

// Review round 13: every start, stop and trust answer docket hands a
// machine has an id that can't be guessed from its neighbours' (ulid.New's
// can: the next one in the same millisecond is the last plus one).
func TestStartIDsArentGuessable(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for n, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "AddStart(store.Start{") && !strings.Contains(line, "ID: ulid.Fresh(") {
				t.Errorf("%s:%d: a start without a Fresh id: %s", f, n+1, strings.TrimSpace(line))
			}
		}
	}
}
