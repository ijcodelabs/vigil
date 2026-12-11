package entities

import (
	"reflect"
	"testing"
)

func TestParseSpec(t *testing.T) {
	f, err := ParseSpec(" ip=ssh_from, user = ssh_user,,host=agent ")
	if err != nil || !reflect.DeepEqual(f, []Field{{IP, "ssh_from"}, {User, "ssh_user"}, {Host, "agent"}}) {
		t.Errorf("%v %v", f, err)
	}
	if f, err := ParseSpec(""); err != nil || len(f) != 0 {
		t.Errorf("empty: %v %v", f, err)
	}
	for _, bad := range []string{"ip", "ip=", "address=ssh_from", "=x"} {
		if _, err := ParseSpec(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestFromAlert(t *testing.T) {
	labels := map[string]string{"alertname": "SshPasswordLogin", "agent": "web-1", "ssh_from": "203.0.113.7", "ssh_user": "deploy"}
	ann := map[string]string{Annotation: "ip=ssh_from, user=ssh_user, host=agent, file=path", "path": "/etc/cron.d/x"}
	got := FromAlert(labels, ann)
	want := []Entity{{IP, "203.0.113.7"}, {User, "deploy"}, {Host, "web-1"}, {File, "/etc/cron.d/x"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	// A label wins over an annotation of the same name; a missing field
	// and a value that is not of its type are left out.
	got = FromAlert(map[string]string{"addr": "198.51.100.1"}, map[string]string{Annotation: "ip=addr, ip=nothing, ip=bad", "addr": "192.0.2.1", "bad": "nope"})
	if !reflect.DeepEqual(got, []Entity{{IP, "198.51.100.1"}}) {
		t.Errorf("got %v", got)
	}
	if got := FromAlert(labels, map[string]string{Annotation: "bogus"}); got != nil {
		t.Errorf("a bad spec gave %v", got)
	}
	if got := FromAlert(labels, nil); got != nil {
		t.Errorf("no spec gave %v", got)
	}
}

func TestNormalize(t *testing.T) {
	for _, c := range []struct {
		typ, in, out string
		ok           bool
	}{
		{IP, "203.0.113.7", "203.0.113.7", true},
		{IP, "203.0.113.7:51000", "203.0.113.7", true},
		{IP, "::ffff:203.0.113.7", "203.0.113.7", true},
		{IP, "2001:db8::1", "2001:db8::1", true},
		{IP, "127.0.0.1", "", false},
		{IP, "::1", "", false},
		{IP, "example.com", "", false},
		{Email, "Ada@Example.com", "ada@example.com", true},
		{Email, "ada", "", false},
		{Hash, " ABCDEF01 ", "abcdef01", true},
		{User, "-", "", false},
		{User, "", "", false},
		{"nope", "x", "", false},
	} {
		got, ok := Normalize(c.typ, c.in)
		if got != c.out || ok != c.ok {
			t.Errorf("%s %q: %q %v", c.typ, c.in, got, ok)
		}
	}
}
