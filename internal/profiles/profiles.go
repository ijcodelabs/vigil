// Package profiles reads OTLP profiles (the development signal, as the
// OpenTelemetry eBPF profiler sends it) and folds them into stack counts:
// for each service and stack, how many samples in a window. vigil keeps
// profiles that way, as rows of the log store, one per folded stack, and
// draws flame graphs by adding the rows up.
//
// The request is read field by field with protowire, like internal/otlpwire,
// because the generated packages for this signal are not part of the stable
// OTLP module. Field numbers follow opentelemetry-proto's
// profiles/v1development as the collector v0.166 sends it: the dictionary
// (strings, functions, locations, stacks, attributes) is shared by the whole
// request.
package profiles

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

// Sample is one stack with its count, as decoded.
type Sample struct {
	Service string
	Process string // the executable's name
	// Container is the container id, when the process runs in one.
	Container string
	// Kind is the profile's sample type ("samples" for CPU time sampled at
	// a fixed rate, "off_cpu" for time spent waiting), Unit its unit.
	Kind, Unit string
	// Frames, root first.
	Frames []string
	Value  int64
}

// MaxFrames bounds a stack; deeper ones keep their root and leaf ends.
const MaxFrames = 256

type dictionary struct {
	strings   []string
	functions []function
	mappings  []string // file name
	locations []location
	stacks    [][]int32
	attrs     []attr
}

type function struct{ name, file int64 }

type location struct {
	mapping int64
	address uint64
	fn      int64 // -1: no line
	attrs   []int64
}

type attr struct {
	key   int64
	value string
}

func (d *dictionary) str(i int64) string {
	if i < 0 || i >= int64(len(d.strings)) {
		return ""
	}
	return d.strings[i]
}

func (d *dictionary) attr(i int64) (string, string) {
	if i < 0 || i >= int64(len(d.attrs)) {
		return "", ""
	}
	return d.str(d.attrs[i].key), d.attrs[i].value
}

// Decode reads an ExportProfilesServiceRequest.
func Decode(req []byte) ([]Sample, error) {
	d := &dictionary{}
	var resources [][]byte
	err := fields(req, func(num protowire.Number, typ protowire.Type, b []byte, _ uint64) error {
		switch {
		case num == 1 && typ == protowire.BytesType:
			resources = append(resources, b)
		case num == 2 && typ == protowire.BytesType:
			return d.decode(b)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []Sample
	for _, rp := range resources {
		if out, err = d.resource(rp, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (d *dictionary) decode(b []byte) error {
	return fields(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		switch num {
		case 1: // mapping
			var file int64
			fields(v, func(n protowire.Number, t protowire.Type, _ []byte, x uint64) error {
				if n == 4 && t == protowire.VarintType {
					file = int64(x)
				}
				return nil
			})
			d.mappings = append(d.mappings, d.pendingString(file))
		case 2: // location
			l := location{fn: -1}
			err := fields(v, func(n protowire.Number, t protowire.Type, lb []byte, x uint64) error {
				switch {
				case n == 1 && t == protowire.VarintType:
					l.mapping = int64(x)
				case n == 2 && t == protowire.VarintType:
					l.address = x
				case n == 3 && t == protowire.BytesType && l.fn < 0:
					// The first line is the innermost function; inlined
					// callers after it are left out.
					fields(lb, func(n protowire.Number, t protowire.Type, _ []byte, x uint64) error {
						if n == 1 && t == protowire.VarintType {
							l.fn = int64(x)
						}
						return nil
					})
				case n == 4:
					l.attrs = appendInts(l.attrs, t, lb, x)
				}
				return nil
			})
			if err != nil {
				return err
			}
			d.locations = append(d.locations, l)
		case 3: // function
			var f function
			fields(v, func(n protowire.Number, t protowire.Type, _ []byte, x uint64) error {
				if t != protowire.VarintType {
					return nil
				}
				switch n {
				case 1:
					f.name = int64(x)
				case 3:
					f.file = int64(x)
				}
				return nil
			})
			d.functions = append(d.functions, f)
		case 5:
			d.strings = append(d.strings, string(v))
		case 6: // attribute
			var a attr
			fields(v, func(n protowire.Number, t protowire.Type, ab []byte, x uint64) error {
				switch {
				case n == 1 && t == protowire.VarintType:
					a.key = int64(x)
				case n == 2 && t == protowire.BytesType:
					a.value = anyValue(ab)
				}
				return nil
			})
			d.attrs = append(d.attrs, a)
		case 7: // stack
			var s []int32
			fields(v, func(n protowire.Number, t protowire.Type, sb []byte, x uint64) error {
				if n == 1 {
					for _, i := range appendInts(nil, t, sb, x) {
						s = append(s, int32(i))
					}
				}
				return nil
			})
			d.stacks = append(d.stacks, s)
		}
		return nil
	})
}

// pendingString: mappings may come before the string table in the
// message, so their file name is resolved later (kept as an index here).
func (d *dictionary) pendingString(i int64) string { return "\x00" + strconv.FormatInt(i, 10) }

func (d *dictionary) mappingName(i int64) string {
	if i < 0 || i >= int64(len(d.mappings)) {
		return ""
	}
	m := d.mappings[i]
	if strings.HasPrefix(m, "\x00") {
		n, _ := strconv.ParseInt(m[1:], 10, 64)
		m = d.str(n)
	}
	if m == "" {
		return "" // the kernel, or code with no file
	}
	return path.Base(m)
}

// frame names a location. Native code is not symbolised on the host, so
// it is named by its file alone (native true): an offset says nothing to
// a reader, splits one function into many bars, and multiplies the rows.
func (d *dictionary) frame(i int32) (name string, native bool) {
	if i < 0 || int(i) >= len(d.locations) {
		return "?", true
	}
	l := d.locations[i]
	kind := ""
	for _, a := range l.attrs {
		if k, v := d.attr(a); k == "profile.frame.type" {
			kind = v
		}
	}
	if l.fn >= 0 && l.fn < int64(len(d.functions)) {
		if name := d.str(d.functions[l.fn].name); name != "" {
			if kind == "kernel" {
				return cut(name, 200) + " [k]", false
			}
			return cut(name, 200), false
		}
	}
	m := d.mappingName(l.mapping)
	if m == "" {
		m = kind
	}
	if m == "" {
		m = "?"
	}
	return cut(m, 120), true
}

func (d *dictionary) resource(b []byte, out []Sample) ([]Sample, error) {
	res := map[string]string{}
	var scopes [][]byte
	err := fields(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		switch num {
		case 1:
			fields(v, func(n protowire.Number, t protowire.Type, kv []byte, _ uint64) error {
				if n == 1 && t == protowire.BytesType {
					k, val := keyValue(kv)
					res[k] = val
				}
				return nil
			})
		case 2:
			scopes = append(scopes, v)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	base := Sample{Service: res["service.name"], Process: res["process.executable.name"], Container: res["container.id"]}
	if p := res["process.executable.path"]; base.Process == "" && p != "" {
		base.Process = path.Base(p)
	}
	for _, sc := range scopes {
		err := fields(sc, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
			if num == 2 && typ == protowire.BytesType {
				var err error
				out, err = d.profile(v, base, out)
				return err
			}
			return nil
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (d *dictionary) profile(b []byte, base Sample, out []Sample) ([]Sample, error) {
	var samples [][]byte
	err := fields(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		switch {
		case num == 1 && typ == protowire.BytesType:
			fields(v, func(n protowire.Number, t protowire.Type, _ []byte, x uint64) error {
				if t == protowire.VarintType && n == 1 {
					base.Kind = d.str(int64(x))
				} else if t == protowire.VarintType && n == 2 {
					base.Unit = d.str(int64(x))
				}
				return nil
			})
		case num == 2 && typ == protowire.BytesType:
			samples = append(samples, v)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	for _, sb := range samples {
		s := base
		stack := int64(-1)
		var values []int64
		timestamps := 0
		var attrs []int64
		fields(sb, func(n protowire.Number, t protowire.Type, v []byte, x uint64) error {
			switch n {
			case 1:
				if t == protowire.VarintType {
					stack = int64(x)
				}
			case 2:
				attrs = appendInts(attrs, t, v, x)
			case 4:
				values = appendInts(values, t, v, x)
			case 5:
				if t == protowire.BytesType {
					timestamps += len(v) / 8
				} else if t == protowire.Fixed64Type {
					timestamps++
				}
			}
			return nil
		})
		// A value per event when the profile has them (off-CPU time),
		// else each timestamp is one sample.
		if len(values) > 0 {
			for _, v := range values {
				s.Value += v
			}
		} else {
			s.Value = int64(timestamps)
		}
		if s.Value <= 0 || stack < 0 || stack >= int64(len(d.stacks)) {
			continue
		}
		thread := ""
		for _, a := range attrs {
			switch k, v := d.attr(a); k {
			case "service.name":
				if v != "" {
					s.Service = v
				}
			case "container.id":
				if v != "" {
					s.Container = v
				}
			case "thread.name":
				thread = v
			}
		}
		locs := d.stacks[stack]
		// The profiler (v0.166) sends no process attributes: the program
		// is the outermost native frame that is not a shared library
		// (_start of the executable; start_thread in libc for other
		// threads, which goes on to the next), else the thread's name.
		if s.Process == "" {
			s.Process = d.executable(locs)
		}
		if s.Process == "" {
			s.Process = thread
		}
		if s.Service == "" {
			s.Service = s.Process
		}
		// Locations come leaf first; a flame graph reads from the root.
		frames := make([]string, 0, min(len(locs), MaxFrames))
		prevNative := ""
		for i := len(locs) - 1; i >= 0; i-- {
			if len(frames) == MaxFrames/2 && i >= MaxFrames/2 {
				frames = append(frames, "…")
				i = MaxFrames/2 - 1
			}
			name, native := d.frame(locs[i])
			if native && name == prevNative {
				continue // several unnamed frames of one file are one
			}
			prevNative = ""
			if native {
				prevNative = name
			}
			frames = append(frames, name)
		}
		s.Frames = frames
		out = append(out, s)
	}
	return out, nil
}

// executable is the file of the outermost frame, root first, that is
// neither the kernel nor a shared library.
func (d *dictionary) executable(locs []int32) string {
	for i := len(locs) - 1; i >= 0; i-- {
		l := locs[i]
		if l < 0 || int(l) >= len(d.locations) {
			continue
		}
		m := d.mappingName(d.locations[l].mapping)
		if m == "" || strings.Contains(m, ".so") || strings.HasPrefix(m, "[") {
			continue
		}
		return m
	}
	return ""
}

func keyValue(b []byte) (key, value string) {
	fields(b, func(n protowire.Number, t protowire.Type, v []byte, _ uint64) error {
		if t != protowire.BytesType {
			return nil
		}
		switch n {
		case 1:
			key = string(v)
		case 2:
			value = anyValue(v)
		}
		return nil
	})
	return key, value
}

// anyValue renders an AnyValue's scalar; arrays and maps are left empty.
func anyValue(b []byte) string {
	var out string
	fields(b, func(n protowire.Number, t protowire.Type, v []byte, x uint64) error {
		switch {
		case n == 1 && t == protowire.BytesType:
			out = string(v)
		case n == 2 && t == protowire.VarintType:
			out = strconv.FormatBool(x != 0)
		case n == 3 && t == protowire.VarintType:
			out = strconv.FormatInt(int64(x), 10)
		}
		return nil
	})
	return out
}

// appendInts reads a repeated integer field, packed or not.
func appendInts(dst []int64, t protowire.Type, b []byte, x uint64) []int64 {
	switch t {
	case protowire.VarintType:
		return append(dst, int64(x))
	case protowire.BytesType:
		for len(b) > 0 {
			v, n := protowire.ConsumeVarint(b)
			if n < 0 {
				return dst
			}
			dst = append(dst, int64(v))
			b = b[n:]
		}
	}
	return dst
}

var errTruncated = errors.New("profiles: truncated message")

// fields walks a message's fields: raw for bytes, v for varints and
// fixed-width values.
func fields(b []byte, fn func(num protowire.Number, typ protowire.Type, raw []byte, v uint64) error) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return errTruncated
		}
		b = b[n:]
		var raw []byte
		var v uint64
		switch typ {
		case protowire.VarintType:
			v, n = protowire.ConsumeVarint(b)
		case protowire.Fixed64Type:
			v, n = protowire.ConsumeFixed64(b)
		case protowire.Fixed32Type:
			var v32 uint32
			v32, n = protowire.ConsumeFixed32(b)
			v = uint64(v32)
		case protowire.BytesType:
			raw, n = protowire.ConsumeBytes(b)
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			return fmt.Errorf("profiles: field %d: %w", num, errTruncated)
		}
		b = b[n:]
		if err := fn(num, typ, raw, v); err != nil {
			return err
		}
	}
	return nil
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xc0 == 0x80 {
		n--
	}
	return s[:n]
}
