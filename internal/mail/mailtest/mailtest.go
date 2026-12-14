// Package mailtest is localmail for tests: its servers stop with the test,
// and anything that goes wrong starting them fails it.
package mailtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/mail/localmail"
)

type (
	SMTP = localmail.SMTP
	Sent = localmail.Sent
)

// IMAP starts an in-memory IMAP server and returns its host:port.
func IMAP(t testing.TB) string {
	t.Helper()
	addr, stop, err := localmail.IMAP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return addr
}

// Append puts a raw message (LF line ends are fine) into a folder,
// creating the folder if needed.
func Append(t testing.TB, addr, folder, raw string, date time.Time) {
	t.Helper()
	if err := localmail.Append(addr, folder, raw, date); err != nil {
		t.Fatal(err)
	}
}

// NewSMTP starts the fake SMTP server.
func NewSMTP(t testing.TB) *SMTP { t.Helper(); return newSMTP(t, nil) }

func newSMTP(t testing.TB, cfg *tls.Config) *SMTP {
	t.Helper()
	f, err := localmail.NewSMTP(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// NewSMTPStartTLS is a fake SMTP server that offers STARTTLS with a
// self-signed certificate, which a client verifying certificates refuses.
func NewSMTPStartTLS(t testing.TB) *SMTP {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return newSMTP(t, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
}
