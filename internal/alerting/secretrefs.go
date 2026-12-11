package alerting

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/prometheus/alertmanager/config"
	"gopkg.in/yaml.v3"

	"github.com/ijcodelabs/vigil/internal/secrets"
)

// A contact's secret (a bot token, a webhook URL, a password) can be kept
// in the secret store instead of the configuration: next to the field,
// `<field>_secret: <path>#<field in the secret>` names where it is, e.g.
//
//	telegram_configs:
//	  - chat_id: -1001234567890
//	    bot_token_secret: alerts/telegram#bot_token
//
// The saved text keeps only the reference. The server reads the value and
// puts it into a copy of the text in memory before Apply, so the value never
// reaches the database, the history or a file: no Alertmanager *_file field
// (and so no temporary file) is needed. Alertmanager masks every secret
// field when it shows its configuration, so the status API shows <secret>
// for these as for the others.

// SecretSuffix marks a field that names a secret in the store.
const SecretSuffix = "_secret"

// yamlFields maps the keys of a configuration struct to their Go types,
// following inline and embedded structs. Secret fields are found from
// Alertmanager's own types, so new receivers are covered without a list to
// keep up to date, and a key is secret only where Alertmanager says so (a
// Slack api_url is, a Telegram api_url is not).
var yamlFieldCache sync.Map // reflect.Type → map[string]reflect.Type

func yamlFields(t reflect.Type) map[string]reflect.Type {
	if m, ok := yamlFieldCache.Load(t); ok {
		return m.(map[string]reflect.Type)
	}
	m := map[string]reflect.Type{}
	var add func(t reflect.Type)
	add = func(t reflect.Type) {
		for i := range t.NumField() {
			f := t.Field(i)
			tag := strings.Split(f.Tag.Get("yaml"), ",")
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			inline := len(tag) > 1 && tag[1] == "inline" || (f.Anonymous && tag[0] == "")
			switch {
			case tag[0] == "-":
			case inline && ft.Kind() == reflect.Struct:
				add(ft)
			case !f.IsExported():
			case tag[0] != "":
				m[tag[0]] = f.Type
			default:
				m[strings.ToLower(f.Name)] = f.Type
			}
		}
	}
	add(t)
	yamlFieldCache.Store(t, m)
	return m
}

func isSecretType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Name() {
	case "Secret", "SecretURL", "SecretTemplateURL":
		return strings.HasPrefix(t.PkgPath(), "github.com/prometheus/")
	}
	return false
}

// SecretField is one secret field of a configuration: written in it, or
// named in the store.
type SecretField struct {
	// Location is the field's place in the document, by keys and list
	// positions, with the name it has when written in (bot_token, not
	// bot_token_secret): receivers/2/telegram_configs/0/bot_token.
	Location    string       `json:"location"`
	Receiver    string       `json:"receiver,omitempty"` // empty for global
	Integration string       `json:"integration"`        // telegram, slack, …; global for the global section
	Index       int          `json:"index"`              // which of the receiver's integrations of that kind
	Field       string       `json:"field"`              // bot_token, or http_config/basic_auth/password
	Line        int          `json:"line"`
	Ref         *secrets.Ref `json:"ref,omitempty"` // nil: the value is written in the configuration

	key, value *yaml.Node
	list, item *yaml.Node // the receiver's list of this kind and its entry; nil for global
}

// Written is the value written in the configuration; empty for a field
// that names a secret in the store.
func (f SecretField) Written() string {
	if f.Ref != nil || f.value == nil {
		return ""
	}
	return f.value.Value
}

// RefString is how a reference is written: path#field.
func RefString(r secrets.Ref) string { return r.Path + "#" + r.Field }

// ParseRef reads path#field.
func ParseRef(s string) (secrets.Ref, error) {
	i := strings.LastIndex(s, "#")
	if i < 0 {
		return secrets.Ref{}, fmt.Errorf("%q: a secret is named path#field, like alerts/telegram#bot_token", s)
	}
	r := secrets.Ref{Path: s[:i], Field: s[i+1:]}
	if err := r.Check(); err != nil {
		return secrets.Ref{}, fmt.Errorf("%q: %w", s, err)
	}
	return r, nil
}

type doc struct {
	root   *yaml.Node
	fields []*SecretField
}

func parseDoc(text string) (*doc, error) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(text), &root); err != nil {
		return nil, err
	}
	d := &doc{root: &root}
	if len(root.Content) == 0 {
		return d, nil
	}
	if err := d.walk(root.Content[0], reflect.TypeFor[config.Config](), nil, &SecretField{}); err != nil {
		return nil, err
	}
	return d, nil
}

// walk finds the secret fields under n, which is read as a value of type
// t. at carries what is known of the receiver and integration n belongs to.
func (d *doc) walk(n *yaml.Node, t reflect.Type, path []string, at *SecretField) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case n.Kind == yaml.SequenceNode && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array):
		for i, c := range n.Content {
			sub := *at
			if len(path) == 3 && path[0] == "receivers" && strings.HasSuffix(path[2], "_configs") {
				sub.Integration, sub.Index, sub.list, sub.item = strings.TrimSuffix(path[2], "_configs"), i, n, c
			}
			if err := d.walk(c, t.Elem(), append(path, strconv.Itoa(i)), &sub); err != nil {
				return err
			}
		}
	case n.Kind == yaml.MappingNode && t.Kind() == reflect.Map:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if err := d.walk(n.Content[i+1], t.Elem(), append(path, n.Content[i].Value), at); err != nil {
				return err
			}
		}
	case n.Kind == yaml.MappingNode && t.Kind() == reflect.Struct:
		types := yamlFields(t)
		if len(path) == 2 && path[0] == "receivers" {
			sub := *at
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == "name" {
					sub.Receiver = n.Content[i+1].Value
				}
			}
			at = &sub
		}
		keys := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			keys[n.Content[i].Value] = true
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			name, isRef := k.Value, false
			if base, ok := strings.CutSuffix(k.Value, SecretSuffix); ok && types[k.Value] == nil && types[base] != nil && isSecretType(types[base]) {
				name, isRef = base, true
			}
			ft := types[name]
			if ft == nil {
				continue // not Alertmanager's: config.Load says so
			}
			if !isSecretType(ft) {
				if err := d.walk(v, ft, append(path, k.Value), at); err != nil {
					return err
				}
				continue
			}
			if isRef && keys[name] {
				return fmt.Errorf("line %d: %s and %s are both given; keep one", k.Line, name, k.Value)
			}
			if isRef && keys[name+"_file"] {
				return fmt.Errorf("line %d: %s_file and %s are both given; keep one", k.Line, name, k.Value)
			}
			if v.Kind != yaml.ScalarNode {
				if isRef {
					return fmt.Errorf("line %d: %s is path#field, like alerts/telegram#bot_token", k.Line, k.Value)
				}
				continue
			}
			f := *at
			f.Location, f.Line, f.key, f.value = strings.Join(append(append([]string{}, path...), name), "/"), k.Line, k, v
			if f.Integration == "" && len(path) >= 1 && path[0] == "global" {
				f.Integration = "global"
			}
			f.Field = name
			if prefix := fieldPrefix(path); prefix != "" {
				f.Field = prefix + "/" + name
			}
			if isRef {
				r, err := ParseRef(v.Value)
				if err != nil {
					return fmt.Errorf("line %d: %s: %w", k.Line, k.Value, err)
				}
				f.Ref = &r
			} else if v.Value == "" || v.Value == "<secret>" {
				continue // nothing written in
			}
			d.fields = append(d.fields, &f)
		}
	}
	return nil
}

// fieldPrefix is the part of a path inside one integration (or the global
// section): http_config/basic_auth for receivers/0/webhook_configs/1/http_config/basic_auth.
func fieldPrefix(path []string) string {
	switch {
	case len(path) >= 4 && path[0] == "receivers":
		return strings.Join(path[4:], "/")
	case len(path) >= 1 && path[0] == "global":
		return strings.Join(path[1:], "/")
	}
	return ""
}

// SecretFields lists the secret fields of a configuration, written in or
// named in the store, in the order they appear.
func SecretFields(text string) ([]SecretField, error) {
	d, err := parseDoc(text)
	if err != nil {
		return nil, err
	}
	out := make([]SecretField, 0, len(d.fields))
	for _, f := range d.fields {
		out = append(out, *f)
	}
	return out, nil
}

// SecretRefs lists the distinct secrets a configuration names.
func SecretRefs(text string) ([]secrets.Ref, error) {
	fields, err := SecretFields(text)
	if err != nil {
		return nil, err
	}
	var out []secrets.Ref
	seen := map[secrets.Ref]bool{}
	for _, f := range fields {
		if f.Ref != nil && !seen[*f.Ref] {
			seen[*f.Ref] = true
			out = append(out, *f.Ref)
		}
	}
	return out, nil
}

// Resolve puts the values of the secrets a configuration names into a copy
// of it, for Apply. lookup gives a value, or false when there is none. An
// integration whose secret has no value is left out of the copy (and a
// global field without a value is dropped), so the other contacts keep
// working; the fields left out are returned. A text that names no secret
// comes back as it is.
func Resolve(text string, lookup func(secrets.Ref) (string, bool)) (string, []SecretField, error) {
	d, err := parseDoc(text)
	if err != nil {
		return "", nil, err
	}
	refs := 0
	var missing []SecretField
	drop := map[*yaml.Node]map[*yaml.Node]bool{} // list → entries to leave out
	dropKey := map[*yaml.Node]bool{}
	for _, f := range d.fields {
		if f.Ref == nil {
			continue
		}
		refs++
		if v, ok := lookup(*f.Ref); ok {
			f.key.Value = strings.TrimSuffix(f.key.Value, SecretSuffix)
			*f.value = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v, Style: yaml.DoubleQuotedStyle}
			continue
		}
		missing = append(missing, *f)
		if f.list != nil {
			if drop[f.list] == nil {
				drop[f.list] = map[*yaml.Node]bool{}
			}
			drop[f.list][f.item] = true
		} else {
			dropKey[f.key] = true
		}
	}
	if refs == 0 {
		return text, nil, nil
	}
	for list, items := range drop {
		kept := list.Content[:0]
		for _, c := range list.Content {
			if !items[c] {
				kept = append(kept, c)
			}
		}
		list.Content = kept
	}
	if len(dropKey) > 0 {
		removeKeys(d.root, dropKey)
	}
	out, err := yaml.Marshal(d.root)
	if err != nil {
		return "", nil, err
	}
	return string(out), missing, nil
}

func removeKeys(n *yaml.Node, keys map[*yaml.Node]bool) {
	if n.Kind == yaml.MappingNode {
		kept := n.Content[:0]
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !keys[n.Content[i]] {
				kept = append(kept, n.Content[i], n.Content[i+1])
			}
		}
		n.Content = kept
	}
	for _, c := range n.Content {
		removeKeys(c, keys)
	}
}

// ErrNoSuchField is a location the configuration has no secret field at.
var ErrNoSuchField = errors.New("the configuration has no secret field there (it may have changed: reload)")

// FindSecretField returns the field at a location.
func FindSecretField(text, location string) (SecretField, error) {
	fields, err := SecretFields(text)
	if err != nil {
		return SecretField{}, err
	}
	for _, f := range fields {
		if f.Location == location {
			return f, nil
		}
	}
	return SecretField{}, ErrNoSuchField
}

var plainRef = regexp.MustCompile(`^[A-Za-z0-9._/-]+#[A-Za-z0-9._-]+$`)

// SetSecretRef changes the field at a location to name a secret in the
// store, editing only that line so the rest of the text (comments, order,
// quoting) stays as it was. A value that does not sit on one line with its
// key is refused: such a field is changed by hand.
func SetSecretRef(text, location string, ref secrets.Ref) (string, error) {
	d, err := parseDoc(text)
	if err != nil {
		return "", err
	}
	var f *SecretField
	for _, x := range d.fields {
		if x.Location == location {
			f = x
		}
	}
	if f == nil {
		return "", ErrNoSuchField
	}
	lines := strings.SplitAfter(text, "\n")
	k, v := f.key, f.value
	if k.Line != v.Line || k.Line < 1 || k.Line > len(lines) {
		return "", errors.New("this value is not on one line with its key: change it in the text by hand")
	}
	line := []rune(lines[k.Line-1])
	ks, vs := k.Column-1, v.Column-1
	if ks < 0 || vs <= ks || vs > len(line) || string(line[ks:min(ks+len([]rune(k.Value)), len(line))]) != k.Value {
		return "", errors.New("this field is not written plainly (an anchor, a tag or a quoted key): change it in the text by hand")
	}
	// The token found must read back as the value, or the edit is not made.
	// A plain value ends at a comma or a bracket only inside { } or [ ].
	ve, found := 0, false
	for _, flow := range []bool{false, true} {
		e, err := scalarEnd(line, vs, v.Style, flow)
		if err != nil {
			return "", err
		}
		var back string
		if yaml.Unmarshal([]byte(string(line[vs:e])), &back) == nil && back == v.Value {
			ve, found = e, true
			break
		}
	}
	if !found {
		return "", errors.New("this value could not be found on its line: change it in the text by hand")
	}
	val := RefString(ref)
	if !plainRef.MatchString(val) {
		b, _ := json.Marshal(val) // a JSON string is a YAML double-quoted scalar
		val = string(b)
	}
	newKey := strings.TrimSuffix(k.Value, SecretSuffix) + SecretSuffix
	edited := string(line[:ks]) + newKey + string(line[ks+len([]rune(k.Value)):vs]) + val + string(line[ve:])
	lines[k.Line-1] = edited
	out := strings.Join(lines, "")
	if _, err := FindSecretField(out, location); err != nil { // still parses, and the field is where it was
		return "", fmt.Errorf("the edited text does not read back: %w", err)
	}
	return out, nil
}

// scalarEnd finds where a one-line scalar that starts at s ends.
func scalarEnd(line []rune, s int, style yaml.Style, flow bool) (int, error) {
	switch {
	case style&yaml.DoubleQuotedStyle != 0:
		for i := s + 1; i < len(line); i++ {
			switch line[i] {
			case '\\':
				i++
			case '"':
				return i + 1, nil
			}
		}
	case style&yaml.SingleQuotedStyle != 0:
		for i := s + 1; i < len(line); i++ {
			if line[i] == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				return i + 1, nil
			}
		}
	case style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
	default: // plain: up to a comment, the end of the line, or the end of a flow item
		e := len(line)
		for i := s; i < len(line); i++ {
			c := line[i]
			if c == '\n' || c == '\r' || (c == '#' && i > s && (line[i-1] == ' ' || line[i-1] == '\t')) || (flow && (c == ',' || c == '}' || c == ']')) {
				e = i
				break
			}
		}
		for e > s && (line[e-1] == ' ' || line[e-1] == '\t') {
			e--
		}
		return e, nil
	}
	return 0, errors.New("this value spans several lines: change it in the text by hand")
}
