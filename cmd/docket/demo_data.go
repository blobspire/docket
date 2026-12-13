package main

import (
	"time"

	"github.com/blobspire/docket/internal/store"
)

// What `docket demo` shows. Every name, number, quote and company is invented.

const (
	demoMin  = time.Minute
	demoHour = time.Hour
	demoDay  = 24 * time.Hour
)

// demoProject is a project, and the machine and session its agent runs on.
type demoProject struct {
	name, desc, machine, dir string
	words                    []string // what sends a dictated idea here
}

var demoProjects = []demoProject{
	{"pathfinder", "Search that understands what you meant", "workstation", "/home/sam/code/pathfinder", []string{"search", "find", "rank", "result", "query", "typo", "model"}},
	{"storefront", "The online shop: catalog, cart and checkout", "macbook", "/Users/sam/code/storefront", []string{"shop", "store", "cart", "checkout", "price", "order", "gift", "product", "customer"}},
	{"mobile-app", "The shop's iOS and Android app", "macbook", "/Users/sam/code/mobile-app", []string{"app", "phone", "widget", "notification", "screen", "ios", "android"}},
	{"greenhouse", "Sensors, pumps and tomatoes", "homelab", "/home/sam/code/greenhouse", []string{"plant", "water", "tomato", "greenhouse", "sensor", "pump", "temperature", "garden"}},
	{"infra", "Servers, builds and backups", "homelab", "/home/sam/code/infra", []string{"server", "build", "deploy", "backup", "ci", "disk", "database"}},
}

func demoProjectNamed(name string) demoProject {
	for _, p := range demoProjects {
		if p.name == name {
			return p
		}
	}
	return demoProjects[1]
}

// demoSession is one pretend Claude Code session.
type demoSession struct {
	id, name, project, state string
	lead                     string
	quiet                    time.Duration // since its last event, when it isn't busy
	share                    int64         // how much of the week's tokens it used
}

var demoSessions = []demoSession{
	{"demo-pathfinder", "pathfinder-lead", "pathfinder", "busy", "pathfinder", 0, 34},
	{"demo-storefront", "checkout-redesign", "storefront", "busy", "", 0, 21},
	{"demo-mobile-app", "android-release", "mobile-app", "idle", "", 18 * demoMin, 12},
	{"demo-greenhouse", "greenhouse-keeper", "greenhouse", "busy", "greenhouse", 0, 5},
	{"demo-infra", "night-shift", "infra", "idle", "", 2 * demoHour, 9},
	{"demo-evals", "search-evals", "pathfinder", "busy", "", 0, 13},
	{"demo-images", "image-cleanup", "storefront", "idle", "", 47 * demoMin, 6},
}

// demoItem is one item. An open one can be answered: after is how the agent
// closes it then, and then is the progress it posts next.
type demoItem struct {
	store.Item
	ago    time.Duration
	after  string
	then   string
	charts []string // demo/<name>.svg
	answer string   // a past item: what was decided
	stash  bool
}

var demoItems = []demoItem{
	{Item: store.Item{ID: "dk-pay00001", Kind: "issue", Project: "storefront", Component: "checkout", Urgency: "now", Title: "Card payments are failing: the payment key expired",
		Body: "Every card payment has failed since the live key expired, **9 minutes ago**. About 14 orders are stuck so far, and no one has been charged twice.\n\nOnly you can roll the key:\n\n1. Open the payment provider's dashboard and roll the live key\n2. Save it as the `PAYMENT_KEY` secret\n3. Press **Done**, and I redeploy and retry the stuck orders"},
		ago: 9 * demoMin, after: "Redeployed with the new key. All 14 stuck orders went through.", then: "Card payments are back: all 14 stuck orders went through"},

	{Item: store.Item{ID: "dk-path0002", Kind: "review", Project: "pathfinder", Component: "ranking", Urgency: "soon", Title: "Pathfinder v2 finds the right product first 71% of the time, up from 58%",
		Options: []string{"Try it on 10% of shoppers", "Roll it out to everyone", "Fix one-word searches first"}, Recommend: "Try it on 10% of shoppers", Record: "experiments/pathfinder-v2/report.md @ 8c41f0e",
		Body: "Tested on 5,000 real searches it had never seen.\n\n- **Typos**, like *\"hedphones\"*: 31% to **68%**\n- **Descriptions**, like *\"keep soup hot on a hike\"*: 44% to **73%**\n- **Weak spot:** one-word searches slipped from 61% to 58%. I think it's overthinking them, and a fix takes about a day.\n\nI'd try it on 10% of shoppers while I fix that."},
		ago: 26 * demoMin, charts: []string{"accuracy", "clusters", "kinds", "speed"},
		after: "Set up as you chose. I'll bring you the first real numbers in three days.", then: "Pathfinder v2 is answering its first real searches"},

	{Item: store.Item{ID: "dk-ship0003", Kind: "ask", Project: "storefront", Component: "checkout", Urgency: "soon", Title: "Ship the one-page checkout today, or wait for Monday?",
		Options: []string{"Ship to 10%", "Ship today", "Wait for Monday"}, Recommend: "Ship to 10%",
		Body: "It's ready, and all 214 tests pass. One risk is left: **wallet payments** were only tested in the sandbox.\n\n| Option | Upside | Risk |\n|---|---|---|\n| **Ship to 10%** | real wallet data by tonight | two checkouts to watch for a day |\n| **Ship today** | live for the weekend sale | wallets untested on live cards |\n| **Wait for Monday** | someone on call if it breaks | misses the sale |\n\nI'd ship to 10%, then go to 100% tomorrow if errors stay under 0.5%."},
		ago: 42 * demoMin, after: "Done as you chose. I'm watching the error rate and will file the result tomorrow.", then: "One-page checkout: your call is in, and I'm watching the error rate"},

	{Item: store.Item{ID: "dk-tank0004", Kind: "human_task", Project: "greenhouse", Component: "watering", Place: "greenhouse", Title: "Refill the greenhouse tank: the pump stops in two days",
		Body: "It's at 39% and dropping 12 points a day in this heat. The pump shuts off at 15%, and the tomatoes are the first to suffer.\n\n- Fill to the **blue line**, about 40 litres\n- While you're there: sensor 3 has slipped out of the soil again"},
		ago: 2 * demoHour, charts: []string{"water"}, after: "The tank reads 96%, and sensor 3 is back in the soil. Thanks!", then: "Greenhouse tank is at 96%, good for six days"},

	{Item: store.Item{ID: "dk-gpus0005", Kind: "ask", Project: "pathfinder", Component: "training", Title: "Spend about $140 on GPUs to train the full-size model?", Options: []string{"Approve", "Not yet"}, Recommend: "Approve",
		Body: "The small version matched the plan, so this is the real run: 9 hours on 4 GPUs. It stops itself at **$160**."},
		ago: 3 * demoHour, after: "Noted, and done as you said."},

	{Item: store.Item{ID: "dk-terms006", Kind: "human_task", Project: "mobile-app", Component: "release", Title: "Accept the app store's new developer agreement",
		Body: "Uploads are blocked until the account holder accepts it. It takes about a minute.\n\nVersion 4.2 is signed and waiting. I upload it as soon as this is done."},
		ago: 4 * demoHour, after: "Version 4.2 is uploaded and in review.", then: "App version 4.2 is in store review"},

	{Item: store.Item{ID: "dk-cold0007", Kind: "review", Project: "mobile-app", Component: "performance", Title: "The app opens in 1.1 s, down from 2.9 s", Record: "bench/cold-start/results.md @ 3f2a1c9",
		Body: "Median of 50 launches on a mid-range phone.\n\n- **Biggest win:** the feed loads after the first paint (1.2 s)\n- **Also:** fonts are bundled, and two SDKs start later\n- **Caveat:** older phones improve less (4.0 s to 2.6 s)"},
		ago: 6 * demoHour, after: "Thanks. It ships in 4.3."},

	{Item: store.Item{ID: "dk-disk0008", Kind: "human_task", Project: "infra", Component: "backups", Place: "office", Title: "Swap the failing disk in the backup server",
		Body: "Disk 3 is close to failing. The spare is on the shelf above the server, and the bay light blinks amber.\n\nThe rebuild starts on its own."},
		ago: 26 * demoHour, after: "The rebuild finished with no errors.", then: "Backup server is healthy again: disk 3 rebuilt"},

	// Progress: what agents finished. It never asks for attention.
	{Item: store.Item{ID: "dk-prog0011", Kind: "progress", Project: "infra", Title: "Builds take 4 minutes now, down from 11", Next: "Caching the test database"}, ago: 2 * demoHour},
	{Item: store.Item{ID: "dk-prog0012", Kind: "progress", Project: "storefront", Title: "Cleaned up 3,200 product photos: same size, same background", Next: "Writing descriptions for the ones without any"}, ago: 5 * demoHour},
	{Item: store.Item{ID: "dk-prog0013", Kind: "progress", Project: "pathfinder", Title: "Finished labelling 12,000 searches for training", Next: "Training Pathfinder v2"}, ago: 30 * demoHour},
	{Item: store.Item{ID: "dk-prog0014", Kind: "progress", Project: "greenhouse", Title: "Fans now start on humidity as well as heat", Next: "A forecast for the water tank"}, ago: 52 * demoHour},

	// The past: decided, or kept on the Stash.
	{Item: store.Item{ID: "dk-week0021", Kind: "review", Project: "storefront", Component: "launch", Title: "Launch week: 12,400 sign-ups, and the newsletter did it", Record: "reports/launch-week.md",
		Body: "Thursday's newsletter brought in 3,600 people in one day, more than the ads did all week.\n\n- **Newsletter:** $0.40 per sign-up\n- **Ads:** $3.10 per sign-up"},
		ago: 3 * demoDay, charts: []string{"launch"}, stash: true},
	{Item: store.Item{ID: "dk-quot0022", Kind: "review", Project: "storefront", Component: "website", Title: "A customer quote you can use on the homepage",
		Body: "> I typed \"thing for my dad who has everything\" and it actually found something.\n\nFrom a five-star review. They said yes to being quoted by first name."},
		ago: 4 * demoDay, stash: true},
	{Item: store.Item{ID: "dk-talk0023", Kind: "review", Project: "pathfinder", Component: "demo day", Title: "Outline for your demo day talk: 5 minutes, 6 slides", Record: "talks/demo-day/outline.md",
		Body: "1. A search that fails today: *\"hedphones\"*\n2. Why keywords can't fix it\n3. Live demo\n4. 58% to 71%\n5. What's next\n6. Questions"},
		ago: 30 * demoHour, stash: true},
	{Item: store.Item{ID: "dk-past0024", Kind: "ask", Project: "storefront", Component: "checkout", Title: "Keep guest checkout, or require an account?", Options: []string{"Keep guest checkout", "Require an account"}, Recommend: "Keep guest checkout",
		Body: "38% of orders come from guests, and 1 in 5 of them makes an account later."},
		ago: 2*demoDay + 3*demoHour, answer: "Chose: Keep guest checkout."},
	{Item: store.Item{ID: "dk-past0025", Kind: "ask", Project: "greenhouse", Component: "watering", Title: "Water at 5:00 or 21:00?", Options: []string{"5:00", "21:00"}, Recommend: "5:00",
		Body: "Mornings lose a little more to the sun. Evenings leave the leaves wet all night, which invites mildew."},
		ago: 4*demoDay + demoHour, answer: "Chose: 5:00."},
}

// demoNoise is what the human said wasn't worth asking, and why.
var demoNoise = []struct {
	item store.Item
	note string
	ago  time.Duration
}{
	{store.Item{ID: "dk-nois0031", Kind: "ask", Project: "infra", Title: "OK to rename the build job from ci-2 to build?"}, "Names like this are yours to pick", 3 * demoDay},
	{store.Item{ID: "dk-nois0032", Kind: "review", Project: "mobile-app", Title: "Merged the pull request that updates the icons"}, "Merged work is progress, not something for me to review", 5 * demoDay},
}

var demoRules = []store.Rule{
	{ID: "rule-demo1", Scope: "all", Text: "Try risky changes on 10% of people first, and say what would make you stop."},
	{ID: "rule-demo2", Scope: "all", Text: "Pick names, colors and file layouts yourself. Ask only when a choice is hard to undo."},
	{ID: "rule-demo3", Scope: "pathfinder", Text: "Report the searches that got worse, not just the average."},
	{ID: "rule-demo4", Scope: "greenhouse", Text: "Never run the pump between 10:00 and 16:00."},
}

// demoProposals are rules waiting for approval; the last one is what "Propose
// rules" comes up with.
var demoProposals = []demoRule{
	{"Give the cost and a hard limit whenever you ask to spend money.", "all", []string{"You approved the GPU test run after asking \"what's the most this could cost?\"", "You asked the same about the photo service"}},
	{"Put the answer in the first sentence of a review, then the numbers.", "all", []string{"\"Just tell me whether it's better\"", "\"Lead with the result next time\""}},
}

type demoRule struct {
	Text     string   `json:"text"`
	Scope    string   `json:"scope"`
	Evidence []string `json:"evidence"`
}

var demoCorrections = []struct {
	text, context string
	ago           time.Duration
}{
	{"Lead with the result next time. I had to scroll for it.", "pathfinder", 20 * demoHour},
	{"Don't wait for me on button colors, just match the design.", "storefront", 2 * demoDay},
	{"What's the most this could cost? Always tell me that.", "pathfinder", 3 * demoDay},
	{"You watered at noon again. Mornings only.", "greenhouse", 6 * demoDay},
}

// demoIdea is something dictated before the demo began.
type demoIdea struct {
	store.Idea
	said     string
	ago      time.Duration
	proposal string // the plan waiting in the queue
}

var demoIdeas = []demoIdea{
	{Idea: store.Idea{ID: "idea-demogift", Project: "storefront", Title: "Gift mode: hide prices and add a note", Status: store.IdeaProposed, Route: "research", ItemID: "dk-gift0041", SessionID: "demo-images",
		Body: "Let people mark an order as a gift, so the parcel has no prices and carries a short note."},
		said: "Oh, and when I send something to my sister it shouldn't have the price on it. Let me write a little note instead.", ago: 80 * demoMin,
		proposal: "**One checkbox at checkout: \"This is a gift\".** It hides prices on the packing slip and adds a note of up to 200 characters.\n\n- **Why now:** 9% of orders already ship to a different name\n- **Changes:** the checkout page, the packing slip and the order email\n- **Time:** about 3 hours, behind a switch so you can turn it off\n- **Left out:** gift wrap, because the warehouse would have to agree"},
	{Idea: store.Idea{ID: "idea-demoleaf", Project: "greenhouse", Title: "Spot sick leaves from the webcam", Status: store.IdeaResearching, Route: "research", SessionID: "demo-greenhouse", Place: "homelab",
		Body: "Check the greenhouse camera once a day and say when a leaf looks diseased."},
		said: "Could the greenhouse camera tell me when a leaf looks sick, before the whole plant goes?", ago: 12 * demoMin},
	{Idea: store.Idea{ID: "idea-demoshop", Project: "mobile-app", Title: "Point the camera at something to find it in the shop", Status: store.IdeaSaved, Route: "save",
		Body: "Visual search in the app. Good fit for Pathfinder once v2 is live.", Note: "Pathfinder already groups product photos well, so most of the work is the camera screen. Worth doing after 4.3."},
		said: "Someday I want to point my phone at a lamp and have the app find it. Not now though.", ago: 3 * demoDay},
	{Idea: store.Idea{ID: "idea-demopost", Project: "infra", Title: "A weekly one-page summary of what every server costs", Status: store.IdeaSaved, Route: "save",
		Body: "One page, every Monday: what each server costs and which ones sit idle."},
		said: "Save this one for later: a weekly page with what the servers cost.", ago: 6 * demoDay},
	{Idea: store.Idea{ID: "idea-demotypo", Project: "storefront", Title: "Say \"did you mean\" when a search finds nothing", Status: store.IdeaBuilt, Route: "build",
		Body: "Show the closest match instead of an empty page.", Note: "Live since yesterday. Empty result pages dropped by 41%."},
		said: "When search finds nothing just suggest the closest thing, don't show an empty page.", ago: 2 * demoDay},
}

// demoArrival turns up while you watch.
var demoArrival = demoItem{Item: store.Item{ID: "dk-live0051", Kind: "ask", Project: "mobile-app", Component: "release", Title: "Call version 4.2 \"Faster\" or \"Found it\" in the release notes?",
	Options: []string{"Found it", "Faster"}, Recommend: "Found it",
	Body: "The notes lead with one headline. Search is what people will notice, so I'd go with **Found it**."},
	after: "Headline set, and the notes are in all 12 languages.", then: "Release notes for 4.2 are ready in 12 languages"}
