// Package errtrack says which errors are the same fault: it reads an error
// (a log line, perhaps with a stack trace joined to it, or a span's
// exception) and gives a fingerprint that stays the same each time the
// same code fails, whatever the message says, which host it ran on or
// where the program is installed. It does no I/O; the server's scan loop
// (internal/server/errors.go) feeds it.
//
// With a stack trace the fingerprint is the error type and the frames,
// with line numbers, addresses, numbers and path prefixes taken out:
// line numbers move with every edit, the message holds values (an id, a
// file name), the frames do not. Without one it is the message made into
// a template (numbers, ids and quoted values replaced), as the log
// pattern code in the server does.
package errtrack

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Error is what Parse found in a text.
type Error struct {
	// Type is the error's class: ValueError, java.lang.IllegalStateException,
	// TypeError, panic. Empty when none was recognised.
	Type string
	// Message is the error's own text, as written (the first line of the
	// text when there is no stack).
	Message string
	// Frames are the normalised stack frames, in the order the language
	// prints them. Empty without a stack.
	Frames []string
	// Lang is go, python, java or js when a stack was recognised.
	Lang string
}

const (
	maxFrames  = 40  // a fingerprint looks at this many frames
	maxTitle   = 200 // runes
	maxPattern = 300 // bytes of a message made into a template
)

var (
	goHeaderRe  = regexp.MustCompile(`(?:^|\s)(panic|fatal error)(?: serving \S+)?: (.*)$`)
	goRoutineRe = regexp.MustCompile(`^goroutine \d+ \[`)
	goFileRe    = regexp.MustCompile(`^\t(\S+\.go):\d+`)
	pyTraceRe   = regexp.MustCompile(`^\s*Traceback \(most recent call last\):`)
	pyFrameRe   = regexp.MustCompile(`^\s*File "([^"]+)", line \d+(?:, in (.+))?`)
	javaFrameRe = regexp.MustCompile(`^\s+at ([\w$./<>\-]+)\(([^)]*)\)\s*$`)
	jsFrameRe   = regexp.MustCompile(`^\s+at (?:async )?(?:(.+?) \((.*)\)|(\S+))\s*$`)
	moreRe      = regexp.MustCompile(`^\s*\.\.\. \d+ (?:more|common frames omitted)`)
	causedRe    = regexp.MustCompile(`^\s*(?:Caused by|Suppressed): (.*)$`)
	// typeMsgRe splits "pkg.SomeError: the message". The type is one word
	// or a dotted name, which tells "ValueError: x" from "could not: x".
	typeMsgRe = regexp.MustCompile(`^([A-Za-z_$][\w$]*(?:\.[\w$]+)*)(?::\s*(.*))?$`)
	// inlineTypeRe finds a type named in a line without a stack:
	// "handler failed: KeyError: 'x'".
	inlineTypeRe = regexp.MustCompile(`\b([A-Za-z_][\w.]*(?:Error|Exception|Exit|Interrupt|Fault))\b(?::|$)`)

	uuidRe   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	addrRe   = regexp.MustCompile(`(?i)\b0x[0-9a-f]+\b`)
	hexRe    = regexp.MustCompile(`(?i)\b[0-9a-f]{8,}\b`)
	hexRe6   = regexp.MustCompile(`(?i)\b[0-9a-f]{6,}\b`)
	digitsRe = regexp.MustCompile(`\d+`)
	numRe    = regexp.MustCompile(`[-+]?\d+(?:[.,:]\d+)*`)
	quotedRe = regexp.MustCompile(`"[^"\n]{0,80}"|'[^'\n]{0,80}'|` + "`[^`\\n]{0,80}`")
	emailRe  = regexp.MustCompile(`[\w.%+-]+@[\w.-]+\.[A-Za-z]{2,}`)
	urlRe    = regexp.MustCompile(`\b[a-z][a-z0-9+.-]*://\S+`)
	pathRe   = regexp.MustCompile(`(?:^|[\s(=:])((?:[A-Za-z]:)?(?:[/\\][\w.@+-]+){2,}[/\\]?)`)
	spaceRe  = regexp.MustCompile(`\s+`)
)

// Parse reads an error from a text that may hold a stack trace.
func Parse(text string) Error {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if e, ok := parseGo(lines); ok {
		return e
	}
	if e, ok := parsePython(lines); ok {
		return e
	}
	if e, ok := parseFramed(lines); ok {
		return e
	}
	first := strings.TrimSpace(lines[0])
	e := Error{Message: first}
	if m := inlineTypeRe.FindStringSubmatch(first); m != nil {
		e.Type = m[1]
	}
	return e
}

// parseGo reads a Go panic or fatal error: "panic: msg", then "goroutine
// N [running]:" and pairs of a function line and a "\tfile.go:42 +0x1d"
// line. Only the first goroutine counts: with GOTRACEBACK=all the others
// are bystanders.
func parseGo(lines []string) (Error, bool) {
	start := -1
	for i, l := range lines {
		if goRoutineRe.MatchString(l) {
			start = i
			break
		}
	}
	if start < 0 {
		return Error{}, false
	}
	e := Error{Lang: "go"}
	for _, l := range lines[:start] {
		if m := goHeaderRe.FindStringSubmatch(l); m != nil {
			e.Type, e.Message = m[1], strings.TrimSpace(m[2])
			break
		}
	}
	if e.Type == "" {
		e.Type, e.Message = "panic", strings.TrimSpace(lines[0])
	}
	for i := start + 1; i < len(lines); i++ {
		l := lines[i]
		if strings.TrimSpace(l) == "" && len(e.Frames) > 0 {
			break // the next goroutine
		}
		m := goFileRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		fn := strings.TrimSpace(lines[i-1])
		fn = strings.TrimPrefix(fn, "created by ")
		if j := strings.Index(fn, " in goroutine "); j > 0 {
			fn = fn[:j]
		}
		if strings.HasSuffix(fn, ")") {
			if j := strings.LastIndex(fn, "("); j > 0 {
				fn = fn[:j]
			}
		}
		e.Frames = append(e.Frames, frame(fn, m[1]))
	}
	return e, len(e.Frames) > 0
}

// parsePython reads a traceback: "File "...", line N, in fn" frames and
// the exception on the last line that is not indented. Chained
// tracebacks ("During handling of the above exception...") give all their
// frames, and the type of the last one, which is what was raised.
func parsePython(lines []string) (Error, bool) {
	at := -1
	for i, l := range lines {
		if pyTraceRe.MatchString(l) {
			at = i
			break
		}
	}
	if at < 0 {
		return Error{}, false
	}
	e := Error{Lang: "python"}
	for _, l := range lines[at:] {
		if m := pyFrameRe.FindStringSubmatch(l); m != nil {
			fn := m[2]
			if fn == "" {
				fn = "?"
			}
			e.Frames = append(e.Frames, frame(fn, m[1]))
		}
	}
	for i := len(lines) - 1; i > at; i-- {
		l := lines[i]
		if strings.TrimSpace(l) == "" || l[0] == ' ' || l[0] == '\t' || l[0] == '^' || l[0] == '~' {
			continue
		}
		if m := typeMsgRe.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			e.Type, e.Message = m[1], strings.TrimSpace(m[2])
		} else if j := strings.Index(l, ": "); j > 0 && !strings.Contains(l[:j], " ") {
			e.Type, e.Message = l[:j], strings.TrimSpace(l[j+2:])
		} else {
			e.Message = strings.TrimSpace(l)
		}
		break
	}
	return e, len(e.Frames) > 0 || e.Type != ""
}

// parseFramed reads stacks whose frames start with "at ": the JVM's
// "\tat com.shop.Cart.add(Cart.java:42)" and JavaScript's
// "    at add (/app/src/cart.js:42:7)". The error is on the line before
// the first frame, after a log line's own text when the logger put one
// first.
func parseFramed(lines []string) (Error, bool) {
	var e Error
	first := -1
	for i, l := range lines {
		if m := javaFrameRe.FindStringSubmatch(l); m != nil {
			if first < 0 {
				first, e.Lang = i, "java"
			}
			e.Frames = append(e.Frames, frame(m[1], ""))
			continue
		}
		if m := jsFrameRe.FindStringSubmatch(l); m != nil {
			fn, loc := m[1], m[2]
			if m[3] != "" {
				fn, loc = "<anonymous>", m[3]
			}
			if first < 0 {
				first, e.Lang = i, "js"
			}
			e.Frames = append(e.Frames, frame(fn, jsLocation(loc)))
			continue
		}
		if first < 0 {
			continue
		}
		if m := causedRe.FindStringSubmatch(l); m != nil {
			t, _ := splitType(m[1])
			e.Frames = append(e.Frames, "caused by "+t)
		}
	}
	if first < 0 {
		return e, false
	}
	header := ""
	for i := first - 1; i >= 0; i-- {
		if h := strings.TrimSpace(lines[i]); h != "" {
			header = h
			break
		}
	}
	header = strings.TrimPrefix(header, "Uncaught ")
	if strings.HasPrefix(header, "Exception in thread ") {
		// Exception in thread "main" java.lang.IllegalStateException: msg
		if j := strings.Index(header[len(`Exception in thread "`):], `" `); j >= 0 {
			header = header[len(`Exception in thread "`)+j+2:]
		}
	}
	e.Type, e.Message = splitType(header)
	if e.Type == "" {
		e.Message = header
	}
	return e, true
}

// splitType splits "Type: message" when the part before the colon looks
// like a type name.
func splitType(s string) (typ, msg string) {
	if m := typeMsgRe.FindStringSubmatch(s); m != nil {
		return m[1], strings.TrimSpace(m[2])
	}
	if j := strings.Index(s, ": "); j > 0 && !strings.ContainsAny(s[:j], " \t") {
		return s[:j], strings.TrimSpace(s[j+2:])
	}
	return "", s
}

// jsLocation drops the line and column from "file.js:42:7".
func jsLocation(loc string) string {
	for range 2 {
		if j := strings.LastIndexByte(loc, ':'); j > 0 && digitsOnly(loc[j+1:]) {
			loc = loc[:j]
		}
	}
	return loc
}

func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// frame makes a frame that is the same wherever and in whichever build
// the code ran: the function and the file's base name, without numbers.
// Numbers go because they are line numbers, addresses, generated names
// (lambda$main$0, func1) and anonymous classes (Cart$1) that renumber
// themselves when unrelated code changes.
func frame(fn, file string) string {
	fn = digitsRe.ReplaceAllString(addrRe.ReplaceAllString(strings.TrimSpace(fn), ""), "")
	if file == "" {
		return fn
	}
	if j := strings.IndexAny(file, "?#"); j > 0 {
		file = file[:j]
	}
	if j := strings.LastIndexAny(file, `/\`); j >= 0 {
		file = file[j+1:]
	}
	// A bundle's content hash (main.3f2a91.js) changes with every build.
	file = hexRe6.ReplaceAllStringFunc(file, func(h string) string {
		if strings.ContainsAny(h, "0123456789") {
			return ""
		}
		return h
	})
	return strings.TrimSpace(fn + " " + strings.TrimSpace(digitsRe.ReplaceAllString(file, "")))
}

// Template makes a message into what stays the same between messages of
// the same kind: ids, numbers, quoted values, addresses, paths, URLs and
// e-mail addresses become placeholders. Like the server's linePattern
// (the "lines like this" of a log line) it reads only the first 300
// bytes.
func Template(msg string) string {
	if len(msg) > maxPattern {
		msg = msg[:maxPattern]
		for !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
	}
	msg = urlRe.ReplaceAllString(msg, "<url>")
	msg = emailRe.ReplaceAllString(msg, "<email>")
	msg = uuidRe.ReplaceAllString(msg, "<id>")
	msg = quotedRe.ReplaceAllString(msg, "<s>")
	msg = pathRe.ReplaceAllStringFunc(msg, func(m string) string {
		if i := strings.IndexAny(m, `/\`); i > 0 && !(i == 2 && m[1] == ':') && m[0] != '/' && m[0] != '\\' {
			return m[:1] + "<path>" // keep the separator before it
		}
		return "<path>"
	})
	msg = addrRe.ReplaceAllString(msg, "<hex>")
	msg = hexRe.ReplaceAllStringFunc(msg, func(h string) string {
		if strings.ContainsAny(h, "0123456789") && strings.ContainsAny(strings.ToLower(h), "abcdef") {
			return "<hex>"
		}
		return h
	})
	msg = numRe.ReplaceAllString(msg, "<n>")
	return strings.TrimSpace(spaceRe.ReplaceAllString(msg, " "))
}

// Fingerprint names the fault: the same value each time the same error
// comes from the same service. service is where it came from (a service
// name, an app, a container), so one library error in two services is two
// issues, each with its own owner.
func Fingerprint(e Error, service string) string {
	var b strings.Builder
	b.WriteString("v1\x00")
	b.WriteString(service)
	b.WriteByte(0)
	if len(e.Frames) > 0 {
		b.WriteString(e.Lang)
		b.WriteByte(0)
		b.WriteString(e.Type)
		b.WriteByte(0)
		n := 0
		prev := ""
		for _, f := range e.Frames {
			if f == prev {
				continue // recursion: its depth is not the fault
			}
			prev = f
			b.WriteString(f)
			b.WriteByte('\n')
			if n++; n == maxFrames {
				break
			}
		}
	} else {
		b.WriteString("msg\x00")
		b.WriteString(e.Type)
		b.WriteByte(0)
		b.WriteString(Template(e.Message))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// Title is how an issue is named: "Type: message", on one line, capped.
func (e Error) Title() string {
	t := e.Message
	switch {
	case e.Type != "" && t != "" && !strings.HasPrefix(t, e.Type):
		t = e.Type + ": " + t
	case t == "":
		t = e.Type
	}
	if i := strings.IndexByte(t, '\n'); i >= 0 {
		t = t[:i]
	}
	t = strings.TrimSpace(t)
	if utf8.RuneCountInString(t) > maxTitle {
		r := []rune(t)
		t = string(r[:maxTitle-1]) + "…"
	}
	if t == "" {
		t = "(empty message)"
	}
	return t
}
