package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/mail/localmail"
)

// demoPost is the demo's mailbox: docket reads it and sends through it like
// any other, but both servers are inside this process, on loopback, so
// nothing sent from the demo goes anywhere.
type demoPost struct {
	imap, dir string
	smtp      *localmail.SMTP
	stop      func()
}

func openDemoPost(dir string, now time.Time) (*demoPost, error) {
	addr, stop, err := localmail.IMAP()
	if err != nil {
		return nil, err
	}
	smtp, err := localmail.NewSMTP(nil)
	if err != nil {
		stop()
		return nil, err
	}
	p := &demoPost{imap: addr, dir: dir, smtp: smtp, stop: stop}
	errs := []error{os.WriteFile(p.passwordFile(), []byte("password"), 0o600)}
	for i, m := range demoMails {
		if m.known { // you've written to them before
			raw := demoMessage(fmt.Sprintf("sent-%d", i), "Sam <"+demoAddress+">", m.from+" <"+m.addr+">", "Thanks", "Thanks!\n\nSam", now.Add(-20*demoDay), "")
			errs = append(errs, localmail.Append(addr, "Sent", raw, now.Add(-20*demoDay)))
		}
		errs = append(errs, p.deliver(m, now.Add(-m.ago)))
	}
	if err := errors.Join(errs...); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func (p *demoPost) Close() { p.stop(); p.smtp.Close() }

func (p *demoPost) passwordFile() string { return filepath.Join(p.dir, "mail-password") }

func (p *demoPost) deliver(m demoMail, at time.Time) error {
	return localmail.Append(p.imap, "INBOX", demoMessage(m.addr, m.from+" <"+m.addr+">", "Sam <"+demoAddress+">", m.subject, m.body, at, m.list), at)
}

// config is the [email] section that reads it.
func (p *demoPost) config() string {
	return fmt.Sprintf(`[email]
send_hold = "8s"
[[email.account]]
name = "mail"
label = "Shop"
address = %q
display_name = "Sam"
user = "username"
imap = %q
smtp = %q
security = "plain"
password_file = %q
sent_folder = "Sent"
drafts_folder = "Drafts"
`, demoAddress, p.imap, p.smtp.Addr, p.passwordFile())
}

func demoMessage(id, from, to, subject, body string, at time.Time, list string) string {
	if list != "" {
		list = "List-ID: <" + list + ">\n"
	}
	return "From: " + from + "\nTo: " + to + "\nSubject: " + subject + "\nDate: " + at.Format(time.RFC1123Z) + "\nMessage-ID: <" + strings.ReplaceAll(id, "@", ".") +
		"@demo.example>\n" + list + "Content-Type: text/plain; charset=utf-8\n\n" + body + "\n"
}

func demoMailFrom(text string) (demoMail, bool) {
	for _, m := range append([]demoMail{demoLateMail}, demoMails...) {
		if strings.Contains(text, "<"+m.addr+">") {
			return m, true
		}
	}
	return demoMail{}, false
}

// demoMailAnswer is what the email agent says to any question. docket shows
// it as plain text.
const demoMailAnswer = "I read the email, and the reply and the plan still fit it.\n\nThe demo gives this answer to every question about an email. A real agent reads the conversation and your code, and can't do anything else."

var demoThread = regexp.MustCompile(`(?s)=== (T\d+) · .*?\nLatest from: ([^\n]*)`)

// demoMailModel sorts the demo's mail and drafts its replies, the way the
// claude CLI answers docket's email calls: the prompt on stdin, JSON back.
func demoMailModel(stdin io.Reader, stdout io.Writer) error {
	b, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	prompt := string(b)
	var answer any
	if strings.HasPrefix(prompt, "You answer ") { // a question about an email, which changes nothing
		answer = map[string]string{"answer": demoMailAnswer}
	} else if _, thread, ok := strings.Cut(prompt, "\n## The thread\n"); ok {
		m, ok := demoMailFrom(thread)
		if !ok {
			return errors.New("the demo has no reply for this email")
		}
		d := m.draft
		d.Subject = "Re: " + m.subject
		if d.Questions == nil {
			d.Questions = []string{}
		}
		if strings.Contains(thread, "\n## What Sam asks now\n") {
			d.Body = m.shorter
			d.Notes = "A shorter version. The demo has one rewrite ready for each email; a real agent writes what you ask for."
		}
		// Once its work is decided, the reply says how it went.
		for said, reply := range map[string]string{"it's done and shipped": m.built, "saved it for later": m.saved, "decided not to do it": m.declined} {
			if reply != "" && strings.Contains(thread, said) {
				d.Body, d.Holding, d.Work = reply, "", demoWork{}
				d.Notes = "Rewritten to match what you decided."
			}
		}
		answer = d
	} else {
		type verdict struct {
			Key     string `json:"key"`
			Verdict string `json:"verdict"`
			Line    string `json:"line"`
			Why     string `json:"why"`
			Project string `json:"project"`
			Work    string `json:"work"`
		}
		threads := []verdict{}
		for _, t := range demoThread.FindAllStringSubmatch(prompt, -1) {
			v := verdict{Key: t[1], Verdict: "skip", Line: "Nothing for you"}
			if m, ok := demoMailFrom(t[2]); ok {
				v = verdict{t[1], m.verdict, m.line, m.why, m.project, m.draft.Work.Title}
			}
			threads = append(threads, v)
		}
		answer = map[string]any{"threads": threads}
	}
	return json.NewEncoder(stdout).Encode(map[string]any{"structured_output": answer, "total_cost_usd": 0})
}
