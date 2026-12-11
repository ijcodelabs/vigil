// Package mail sends email from the server through an SMTP relay: test
// messages, on-call pages, status page updates and scheduled reports. A
// message is plain text, or plain text with an HTML version beside it. The
// settings are not secret; the relay's password is read from
// the secret store by the caller and handed in for each message.
package mail

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Settings say which relay to use and who the mail is from.
type Settings struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"` // starttls (587), tls (465), none (25: only without a password)
	Username string `json:"username,omitempty"`
	From     string `json:"from"`            // "vigil <vigil@example.com>" or a bare address
	Hello    string `json:"hello,omitempty"` // the name vigil gives in EHLO; empty: localhost
}

// Check normalises the settings and says what is wrong with them.
func (s *Settings) Check() error {
	s.Host, s.Security = strings.TrimSpace(s.Host), strings.ToLower(strings.TrimSpace(s.Security))
	s.Username, s.From, s.Hello = strings.TrimSpace(s.Username), strings.TrimSpace(s.From), strings.TrimSpace(s.Hello)
	if s.Host == "" || strings.ContainsAny(s.Host, " /:\r\n") && net.ParseIP(s.Host) == nil {
		return errors.New("host is the relay's name or address, like smtp.example.com")
	}
	switch s.Security {
	case "":
		s.Security = "starttls"
	case "starttls", "tls", "none":
	default:
		return fmt.Errorf("security %q is not known (starttls, tls or none)", s.Security)
	}
	if s.Port == 0 {
		s.Port = map[string]int{"starttls": 587, "tls": 465, "none": 25}[s.Security]
	}
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("port is 1 to 65535")
	}
	if strings.ContainsAny(s.Username, "\r\n") || len(s.Username) > 320 {
		return errors.New("username is too long or has line breaks")
	}
	if s.Hello != "" && (strings.ContainsAny(s.Hello, " \r\n") || len(s.Hello) > 253) {
		return errors.New("hello is a host name, like vigil.example.com")
	}
	if _, err := mail.ParseAddress(s.From); err != nil {
		return fmt.Errorf("from is not an address: %w", err)
	}
	return nil
}

// Message is one mail: Body is the plain text; HTML, when set, is sent
// beside it as the version mail programs show (multipart/alternative), so
// a program without HTML, or a reader who prefers text, still has Body.
type Message struct {
	To      []string
	Subject string
	Body    string
	// Headers are extra header fields, like List-Unsubscribe. The ones
	// compose writes itself cannot be set here.
	Headers map[string]string
	HTML    string
}

var headerNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,62}$`)

// ownHeaders are written by compose; a caller must not add a second one.
var ownHeaders = []string{"from", "to", "cc", "bcc", "subject", "date", "message-id", "mime-version",
	"content-type", "content-transfer-encoding", "auto-submitted"}

// Address checks one recipient and returns it bare.
func Address(a string) (string, error) {
	p, err := mail.ParseAddress(strings.TrimSpace(a))
	if err != nil {
		return "", fmt.Errorf("%q is not an address", a)
	}
	return p.Address, nil
}

// Send hands one message to the relay. A password needs an encrypted
// connection (starttls or tls): net/smtp refuses to send it in the clear.
func Send(ctx context.Context, set Settings, password string, m Message) error {
	if err := set.Check(); err != nil {
		return err
	}
	from, _ := mail.ParseAddress(set.From)
	var to []string
	for _, a := range m.To {
		addr, err := Address(a)
		if err != nil {
			return err
		}
		to = append(to, addr)
	}
	if len(to) == 0 {
		return errors.New("no recipient")
	}
	if strings.ContainsAny(m.Subject, "\r\n") {
		return errors.New("the subject has line breaks")
	}
	for k, v := range m.Headers {
		if !headerNameRe.MatchString(k) || slices.Contains(ownHeaders, strings.ToLower(k)) {
			return fmt.Errorf("header %q cannot be set", k)
		}
		if strings.ContainsAny(v, "\r\n\x00") || len(v) > 900 {
			return fmt.Errorf("header %s has line breaks or is too long", k)
		}
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	addr := net.JoinHostPort(set.Host, strconv.Itoa(set.Port))
	tlsConf := &tls.Config{ServerName: set.Host, MinVersion: tls.VersionTLS12}
	d := &net.Dialer{}
	var conn net.Conn
	var err error
	if set.Security == "tls" {
		conn, err = (&tls.Dialer{NetDialer: d, Config: tlsConf}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("cannot reach %s: %w", addr, err)
	}
	// The whole conversation shares the context's deadline: a relay that
	// stops answering does not hold the caller.
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	c, err := smtp.NewClient(conn, set.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("%s did not greet as an SMTP server: %w", addr, err)
	}
	defer c.Close()
	hello := set.Hello
	if hello == "" {
		hello = "localhost"
	}
	if err := c.Hello(hello); err != nil {
		return err
	}
	if set.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the relay does not offer STARTTLS (choose tls for port 465, or none)")
		}
		if err := c.StartTLS(tlsConf); err != nil {
			return fmt.Errorf("STARTTLS: %w", err)
		}
	}
	if set.Username != "" || password != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("the relay does not offer a login (AUTH)")
		}
		if err := c.Auth(smtp.PlainAuth("", set.Username, password, set.Host)); err != nil {
			return fmt.Errorf("login refused: %w", err)
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("sender refused: %w", err)
	}
	for _, a := range to {
		if err := c.Rcpt(a); err != nil {
			return fmt.Errorf("recipient %s refused: %w", a, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(compose(from, to, m, time.Now())); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("the relay did not take the message: %w", err)
	}
	return c.Quit()
}

// compose writes the headers and body: UTF-8 text, quoted-printable free
// (8bit, which every relay of the last twenty years takes), CRLF lines.
// With an HTML version both parts are quoted-printable instead: generated
// HTML can have lines longer than the 998 characters SMTP allows.
func compose(from *mail.Address, to []string, m Message, now time.Time) []byte {
	id := make([]byte, 12)
	rand.Read(id)
	domain := "vigil.invalid"
	if at := strings.LastIndexByte(from.Address, '@'); at > 0 {
		domain = from.Address[at+1:]
	}
	var b strings.Builder
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", from.String())
	h("To", strings.Join(to, ", "))
	h("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	h("Date", now.Format(time.RFC1123Z))
	h("Message-ID", "<"+hex.EncodeToString(id)+"@"+domain+">")
	h("MIME-Version", "1.0")
	h("Auto-Submitted", "auto-generated")
	keys := make([]string, 0, len(m.Headers))
	for k := range m.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h(k, m.Headers[k])
	}
	if m.HTML == "" {
		h("Content-Type", "text/plain; charset=utf-8")
		h("Content-Transfer-Encoding", "8bit")
		b.WriteString("\r\n")
		body := crlf(m.Body)
		b.WriteString(body)
		if !strings.HasSuffix(body, "\r\n") {
			b.WriteString("\r\n")
		}
		return []byte(b.String())
	}
	boundary := "vigil-" + hex.EncodeToString(id)
	h("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	// Simplest first: mail programs show the last part they can.
	for _, part := range []struct{ typ, body string }{{"text/plain", m.Body}, {"text/html", m.HTML}} {
		b.WriteString("--" + boundary + "\r\n")
		h("Content-Type", part.typ+"; charset=utf-8")
		h("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		var qp strings.Builder
		w := quotedprintable.NewWriter(&qp)
		w.Write([]byte(crlf(part.body)))
		w.Close()
		b.WriteString(qp.String())
		b.WriteString("\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return []byte(b.String())
}

func crlf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}
