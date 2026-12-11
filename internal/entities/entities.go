// Package entities names the things a security alert is about (an
// address, a user, a host, a file) so that alerts about the same thing can
// be seen together: one address failing SSH on three hosts and showing up
// in the proxy's log is one story, not three alerts.
//
// A rule says which of its labels are entities with the annotation
// "entities", a comma-separated list of type=field pairs:
//
//	annotations:
//	  entities: "ip=ssh_from, user=ssh_user, host=agent"
//
// The field is looked up in the alert's labels first, then in its
// annotations (runtime detections carry the event's address and path as
// annotations, since they are not labels of the alert).
package entities

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Annotation is the annotation a rule lists its entities in.
const Annotation = "entities"

// Types of entity.
const (
	IP    = "ip"
	User  = "user"
	Host  = "host" // an agent's name
	URL   = "url"
	Hash  = "hash" // of a file
	Email = "email"
	File  = "file" // a path on a host
)

// Types lists every type, in the order they are shown.
var Types = []string{IP, User, Host, Email, URL, File, Hash}

// Entity is one thing an alert is about.
type Entity struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// Field is one pair of a spec: the entity type and the label (or
// annotation) that holds its value.
type Field struct {
	Type, From string
}

// ParseSpec reads the "entities" annotation. An empty spec has no fields.
func ParseSpec(spec string) ([]Field, error) {
	var out []Field
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		typ, from, ok := strings.Cut(part, "=")
		typ, from = strings.TrimSpace(typ), strings.TrimSpace(from)
		if !ok || from == "" {
			return nil, fmt.Errorf("entities: %q is not type=field", part)
		}
		if !slices.Contains(Types, typ) {
			return nil, fmt.Errorf("entities: %q is not a type (one of %s)", typ, strings.Join(Types, ", "))
		}
		out = append(out, Field{Type: typ, From: from})
	}
	return out, nil
}

// FromAlert lists the entities an alert names, by its "entities"
// annotation. Values that are empty or do not fit their type (an address
// that is not one, a loopback address) are left out; so is a spec that
// does not parse, which the rule file check reports when it is saved.
func FromAlert(labels, annotations map[string]string) []Entity {
	fields, err := ParseSpec(annotations[Annotation])
	if err != nil {
		return nil
	}
	var out []Entity
	for _, f := range fields {
		v, ok := labels[f.From]
		if !ok {
			v = annotations[f.From]
		}
		if v, ok := Normalize(f.Type, v); ok && !slices.Contains(out, Entity{f.Type, v}) {
			out = append(out, Entity{Type: f.Type, Value: v})
		}
	}
	return out
}

// Normalize returns the value as it is stored and looked up, and whether
// it is a value of that type at all.
func Normalize(typ, v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || v == "-" || len(v) > 1000 {
		return "", false
	}
	switch typ {
	case IP:
		a, err := netip.ParseAddr(v)
		if err != nil {
			ap, err := netip.ParseAddrPort(v)
			if err != nil {
				return "", false
			}
			a = ap.Addr()
		}
		a = a.Unmap().WithZone("")
		// The host talking to itself says nothing about who is outside.
		if a.IsLoopback() || a.IsUnspecified() {
			return "", false
		}
		return a.String(), true
	case Email:
		v = strings.ToLower(v)
		if !strings.Contains(v, "@") {
			return "", false
		}
		return v, true
	case Hash:
		return strings.ToLower(v), true
	case User, Host, URL, File:
		if len(v) > 300 && typ != URL && typ != File {
			return "", false
		}
		return v, true
	}
	return "", false
}

// LogFields maps log fields vigil itself writes to the type of entity
// they hold: the SSH integration's fields, the proxies' client address,
// and the runtime detections' remote address and path. The interface
// links these to the entity page.
var LogFields = map[string]string{
	"ssh_from":   IP,
	"ssh_user":   User,
	"client":     IP, // HAProxy's and nginx's access log
	"addr":       IP, // a runtime detection's connect or listen
	"user_email": Email,
}
