// Package localmail runs throwaway IMAP and SMTP servers on loopback, for
// docket's tests and `docket demo`. The IMAP server is go-imap's in-memory
// backend (user "username", password "password"); the SMTP server keeps what
// it gets and delivers nothing.
package localmail

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/client"
	"github.com/emersion/go-imap/server"
)

// IMAP starts an in-memory IMAP server and returns its host:port.
func IMAP() (addr string, stop func(), err error) {
	s := server.New(&lockedBackend{Backend: memory.New()})
	s.AllowInsecureAuth = true
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	go s.Serve(l)
	addr = l.Addr().String()
	if err := empty(addr); err != nil {
		s.Close()
		return "", nil, err
	}
	return addr, func() { s.Close() }, nil
}

// The in-memory backend isn't safe for two connections at once, so these
// wrappers let one operation in at a time.
type lockedBackend struct {
	backend.Backend
	mu sync.Mutex
}

func (b *lockedBackend) Login(c *imap.ConnInfo, user, password string) (backend.User, error) {
	u, err := b.Backend.Login(c, user, password)
	if err != nil {
		return nil, err
	}
	return &lockedUser{u, &b.mu}, nil
}

type lockedUser struct {
	backend.User
	mu *sync.Mutex
}

func (u *lockedUser) ListMailboxes(subscribed bool) ([]backend.Mailbox, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	list, err := u.User.ListMailboxes(subscribed)
	for i, m := range list {
		list[i] = &lockedMailbox{m, u.mu}
	}
	return list, err
}

func (u *lockedUser) GetMailbox(name string) (backend.Mailbox, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	m, err := u.User.GetMailbox(name)
	if err != nil {
		return nil, err
	}
	return &lockedMailbox{m, u.mu}, nil
}

func (u *lockedUser) CreateMailbox(name string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.User.CreateMailbox(name)
}

type lockedMailbox struct {
	backend.Mailbox
	mu *sync.Mutex
}

func (m *lockedMailbox) Status(items []imap.StatusItem) (*imap.MailboxStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Mailbox.Status(items)
}

func (m *lockedMailbox) ListMessages(uid bool, set *imap.SeqSet, items []imap.FetchItem, ch chan<- *imap.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Mailbox.ListMessages(uid, set, items, ch)
}

func (m *lockedMailbox) SearchMessages(uid bool, c *imap.SearchCriteria) ([]uint32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Mailbox.SearchMessages(uid, c)
}

func (m *lockedMailbox) CreateMessage(flags []string, date time.Time, body imap.Literal) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Mailbox.CreateMessage(flags, date, body)
}

func (m *lockedMailbox) UpdateMessagesFlags(uid bool, set *imap.SeqSet, op imap.FlagsOp, flags []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Mailbox.UpdateMessagesFlags(uid, set, op, flags)
}

func (m *lockedMailbox) Expunge() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Mailbox.Expunge()
}

func login(addr string) (*client.Client, error) {
	c, err := client.Dial(addr)
	if err != nil {
		return nil, err
	}
	if err := c.Login("username", "password"); err != nil {
		c.Terminate()
		return nil, err
	}
	return c, nil
}

// empty removes the sample message the in-memory backend starts with, so the
// mailbox holds only what its user put there.
func empty(addr string) error {
	c, err := login(addr)
	if err != nil {
		return err
	}
	defer c.Logout()
	if _, err := c.Select("INBOX", false); err != nil {
		return err
	}
	all := new(imap.SeqSet)
	all.AddRange(1, 0)
	if err := c.Store(all, imap.FormatFlagsOp(imap.AddFlags, true), []interface{}{imap.DeletedFlag}, nil); err != nil {
		return err
	}
	return c.Expunge(nil)
}

// Append puts a raw message (LF line ends are fine) into a folder,
// creating the folder if needed.
func Append(addr, folder, raw string, date time.Time) error {
	c, err := login(addr)
	if err != nil {
		return err
	}
	defer c.Logout()
	c.Create(folder)
	raw = strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\n", "\r\n")
	return c.Append(folder, nil, date, bytes.NewBufferString(raw))
}

// SMTP is a fake SMTP server that offers AUTH PLAIN and records messages.
type SMTP struct {
	Addr string
	l    net.Listener
	mu   sync.Mutex
	sent []Sent
	tls  *tls.Config // offers STARTTLS with this
}

// Sent is one message the fake server accepted.
type Sent struct {
	From string
	To   []string
	Data string
	Auth string
}

// NewSMTP starts the fake server, offering STARTTLS if cfg isn't nil.
func NewSMTP(cfg *tls.Config) (*SMTP, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f := &SMTP{Addr: l.Addr().String(), l: l, tls: cfg}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f, nil
}

// Close stops taking connections.
func (f *SMTP) Close() error { return f.l.Close() }

// Messages returns what was sent so far.
func (f *SMTP) Messages() []Sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Sent{}, f.sent...)
}

func (f *SMTP) serve(conn net.Conn) {
	defer func() { conn.Close() }()
	r := bufio.NewReader(conn)
	w := func(s string) { conn.Write([]byte(s + "\r\n")) }
	tcfg := f.tls
	w("220 fake")
	var cur Sent
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		up := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
			w("250-fake")
			if tcfg != nil {
				w("250-STARTTLS")
			}
			w("250 AUTH PLAIN")
		case up == "STARTTLS" && tcfg != nil:
			w("220 go ahead")
			tc := tls.Server(conn, tcfg)
			if err := tc.Handshake(); err != nil {
				return
			}
			conn = tc
			r = bufio.NewReader(conn)
		case strings.HasPrefix(up, "AUTH"):
			cur.Auth = cmd
			w("235 ok")
		case strings.HasPrefix(up, "MAIL FROM:"):
			cur.From = strings.Trim(cmd[10:], "<> ")
			w("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			cur.To = append(cur.To, strings.Trim(cmd[8:], "<> "))
			w("250 ok")
		case up == "DATA":
			w("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			cur.Data = b.String()
			f.mu.Lock()
			f.sent = append(f.sent, cur)
			f.mu.Unlock()
			cur = Sent{Auth: cur.Auth}
			w("250 queued")
		case up == "QUIT":
			w("221 bye")
			return
		default:
			w("250 ok")
		}
	}
}
