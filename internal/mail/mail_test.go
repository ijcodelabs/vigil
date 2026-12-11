package mail

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCheck(t *testing.T) {
	s := Settings{Host: " smtp.example.com ", From: "vigil <vigil@example.com>"}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if s.Security != "starttls" || s.Port != 587 || s.Host != "smtp.example.com" {
		t.Fatalf("defaults: %+v", s)
	}
	for _, bad := range []Settings{
		{Host: "", From: "a@example.com"},
		{Host: "smtp.example.com/x", From: "a@example.com"},
		{Host: "smtp.example.com", From: "not an address"},
		{Host: "smtp.example.com", From: "a@example.com", Security: "ssl3"},
		{Host: "smtp.example.com", From: "a@example.com", Port: 70000},
		{Host: "smtp.example.com", From: "a@example.com", Username: "a\r\nRCPT TO:<x@example.org>"},
	} {
		if err := bad.Check(); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	v6 := Settings{Host: "2001:db8::25", From: "a@example.com", Security: "tls"}
	if err := v6.Check(); err != nil || v6.Port != 465 {
		t.Errorf("IPv6 host: %v %+v", err, v6)
	}
}

// fakeRelay is just enough of an SMTP server to take one message.
func fakeRelay(t *testing.T) (addr string, got chan map[string]string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan map[string]string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r, w := bufio.NewReader(c), c
		res := map[string]string{}
		say := func(s string) { w.Write([]byte(s + "\r\n")) }
		say("220 fake ESMTP")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
			switch {
			case cmd == "EHLO":
				res["hello"] = strings.TrimPrefix(line, "EHLO ")
				say("250-fake")
				say("250 AUTH PLAIN")
			case cmd == "AUTH":
				raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "AUTH PLAIN "))
				res["auth"] = string(raw)
				say("235 ok")
			case cmd == "MAIL":
				res["from"] = line
				say("250 ok")
			case cmd == "RCPT":
				res["rcpt"] += line + ";"
				say("250 ok")
			case cmd == "DATA":
				say("354 go on")
				var b strings.Builder
				for {
					l, err := r.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					b.WriteString(l)
				}
				res["data"] = b.String()
				say("250 queued")
			case cmd == "QUIT":
				say("221 bye")
				got <- res
				return
			default:
				say("502 no")
			}
		}
	}()
	return ln.Addr().String(), got
}

func TestSend(t *testing.T) {
	addr, got := fakeRelay(t)
	host, port, _ := net.SplitHostPort(addr)
	p, _ := strconv.Atoi(port)
	set := Settings{Host: host, Port: p, Security: "none", Username: "vigil", From: "Vigil <vigil@example.com>", Hello: "vigil.example.com"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := Send(ctx, set, "placeholder-password", Message{To: []string{"Ops <ops@example.com>"}, Subject: "Test from vigil – ok", Body: "line one\n.dot line\n",
		Headers: map[string]string{"List-Unsubscribe": "<https://vigil.example.com/status/unsubscribe/x>", "List-Unsubscribe-Post": "List-Unsubscribe=One-Click"}})
	if err != nil {
		t.Fatal(err)
	}
	res := <-got
	if res["hello"] != "vigil.example.com" || res["auth"] != "\x00vigil\x00placeholder-password" {
		t.Errorf("hello/auth: %q %q", res["hello"], res["auth"])
	}
	if res["from"] != "MAIL FROM:<vigil@example.com>" || res["rcpt"] != "RCPT TO:<ops@example.com>;" {
		t.Errorf("envelope: %q %q", res["from"], res["rcpt"])
	}
	data := res["data"]
	for _, want := range []string{"From: \"Vigil\" <vigil@example.com>\r\n", "To: ops@example.com\r\n", "Subject: =?utf-8?q?", "@example.com>\r\n", "\r\n\r\nline one\r\n..dot line\r\n",
		"List-Unsubscribe: <https://vigil.example.com/status/unsubscribe/x>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n"} {
		if !strings.Contains(data, want) {
			t.Errorf("message lacks %q:\n%s", want, data)
		}
	}
}

func TestSendRefusesBadInput(t *testing.T) {
	set := Settings{Host: "127.0.0.1", Port: 1, Security: "none", From: "a@example.com"}
	if err := Send(context.Background(), set, "", Message{To: []string{"x@example.com"}, Subject: "a\r\nBcc: y@example.com"}); err == nil || !strings.Contains(err.Error(), "subject") {
		t.Errorf("subject with a line break: %v", err)
	}
	for _, h := range []map[string]string{{"Bcc": "y@example.com"}, {"X-A": "b\r\nBcc: y@example.com"}, {"Bad Name": "x"}} {
		if err := Send(context.Background(), set, "", Message{To: []string{"x@example.com"}, Headers: h}); err == nil || !strings.Contains(err.Error(), "header") {
			t.Errorf("header %v: %v", h, err)
		}
	}
	if err := Send(context.Background(), set, "", Message{To: []string{"nobody"}}); err == nil {
		t.Error("bad recipient accepted")
	}
}

// A message with an HTML version is multipart/alternative: text first,
// HTML second, both readable back by a standard MIME parser, with no line
// over SMTP's limit however long the HTML's lines are.
func TestComposeHTML(t *testing.T) {
	from, _ := mail.ParseAddress("vigil <vigil@example.com>")
	long := "<p>" + strings.Repeat("x", 3000) + "</p>"
	raw := compose(from, []string{"ops@example.com"}, Message{Subject: "Report", Body: "Plain ünïcode\n", HTML: "<b>Bold</b> ünïcode\n" + long}, time.Now())
	for _, l := range strings.Split(string(raw), "\r\n") {
		if len(l) > 998 {
			t.Fatalf("a line of %d characters", len(l))
		}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("content type %q %v", mt, err)
	}
	r := multipart.NewReader(msg.Body, params["boundary"])
	var got []string
	for {
		p, err := r.NextPart() // decodes quoted-printable by itself
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		got = append(got, p.Header.Get("Content-Type")+"|"+string(b))
	}
	if len(got) != 2 || got[0] != "text/plain; charset=utf-8|Plain ünïcode\r\n" ||
		!strings.HasPrefix(got[1], "text/html; charset=utf-8|<b>Bold</b> ünïcode\r\n<p>xxx") || !strings.HasSuffix(got[1], "x</p>") {
		t.Errorf("parts: %q", got)
	}
}
