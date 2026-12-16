package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary stands in for the agent: its process is the hook's
// "agent" ancestor.
func testAgent(t *testing.T) string {
	t.Helper()
	t.Setenv("DOCKET_HOME", t.TempDir())
	old := hookParent
	hookParent = os.Getpid
	t.Cleanup(func() { hookParent = old })
	name := strings.ToLower(filepath.Base(comm(os.Getpid())))
	if name == "" {
		t.Skip("no ps here")
	}
	return name
}

func TestRegisterListAndUnregister(t *testing.T) {
	agent := testAgent(t)
	id := "019b2a7e-1c3d-7a11-9f00-3c1d2e4f5a6b"
	if err := Register(agent, id, "/w/robot", "busy", "%3"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(RegistryDir(), id+".json")
	fi, _ := os.Stat(p)
	if err := Register(agent, id, "/w/robot", "busy", "%3"); err != nil {
		t.Fatal(err)
	}
	if fi2, _ := os.Stat(p); !fi2.ModTime().Equal(fi.ModTime()) {
		t.Fatal("an unchanged session was written again")
	}
	Register(agent, id, "/w/robot", "idle", "%3")
	// A session whose process is gone is forgotten.
	dead := Live{ID: "019b2a7e-0000-7000-8000-000000000000", Agent: agent, PID: 999999, Kind: "interactive"}
	b, _ := json.Marshal(dead)
	os.WriteFile(filepath.Join(RegistryDir(), dead.ID+".json"), b, 0o600)
	got := listOwn()
	if len(got) != 1 || got[0].ID != id || got[0].Status != "idle" || got[0].Agent != agent || got[0].PID != os.Getpid() {
		t.Fatalf("listed %+v", got)
	}
	if _, err := os.Stat(filepath.Join(RegistryDir(), dead.ID+".json")); err == nil {
		t.Fatal("a dead session stayed")
	}
	Unregister(id)
	if len(listOwn()) != 0 {
		t.Fatal("still listed after its end")
	}
	if err := Register(agent, "../../etc", "/", "busy", ""); err == nil {
		t.Fatal("a bad id was accepted")
	}
	if err := Register("no-such-agent", id, "/", "busy", ""); err == nil {
		t.Fatal("registered without its process")
	}
}

func TestHeadlessIsRemembered(t *testing.T) {
	agent := testAgent(t)
	id := "019b2a7e-1c3d-7a11-9f00-aaaaaaaaaaaa"
	// go test runs without a terminal, so this process counts as a job.
	h := Headless(agent, id)
	if h {
		if _, err := os.Stat(filepath.Join(RegistryDir(), id+".headless")); err != nil {
			t.Fatal("not remembered")
		}
		if !Headless("no-such-agent", id) {
			t.Fatal("the mark wasn't used")
		}
		Unregister(id)
		if _, err := os.Stat(filepath.Join(RegistryDir(), id+".headless")); err == nil {
			t.Fatal("mark left after the end")
		}
	}
	// A registered (interactive) session is never headless.
	id2 := "019b2a7e-1c3d-7a11-9f00-bbbbbbbbbbbb"
	os.MkdirAll(RegistryDir(), 0o700)
	os.WriteFile(filepath.Join(RegistryDir(), id2+".json"), []byte("{}"), 0o600)
	if Headless(agent, id2) {
		t.Fatal("a registered session counted as a job")
	}
}
