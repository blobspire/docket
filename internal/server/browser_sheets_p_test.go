package server

import (
	"strings"
	"testing"
	"time"
)

// Review round 14, P7: a checked recording's words came; you add to them, close, and go to
// the Ideas page at once on a slow link (1.5 s latency). Is the addition kept?
func TestPageAnAdditionThenAwayOnASlowLink(t *testing.T) {
	for _, how := range []string{"navigate", "reload"} {
		t.Run(how, func(t *testing.T) {
			e, b := z7Dictating(t, z7Words)
			b.record(true)
			b.click("#ds-rec")
			b.until("words", popText+`.value === "DELETE THE OLD RUNS"`)
			b.js(`{ const x = ` + popText + `; x.focus(); x.setSelectionRange(999, 999); }`)
			b.typeText(" MORE")
			b.call("Network.enable", map[string]any{})
			b.call("Network.emulateNetworkConditions", map[string]any{"offline": false, "latency": 1500, "downloadThroughput": -1, "uploadThroughput": -1})
			b.key("Escape")
			time.Sleep(100 * time.Millisecond)
			if how == "navigate" {
				b.call("Page.navigate", map[string]any{"url": b.url + "/ideas"})
			} else {
				b.call("Page.reload", map[string]any{})
			}
			time.Sleep(4 * time.Second)
			b.call("Network.emulateNetworkConditions", map[string]any{"offline": false, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1})
			time.Sleep(4 * time.Second)
			ds := z7Dicts(t, e)
			t.Logf("dicts %v", ds)
			if !strings.Contains(strings.Join(ds, " "), "MORE") {
				t.Errorf("LOST: %v", ds)
			}
		})
	}
}
