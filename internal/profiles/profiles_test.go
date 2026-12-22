package profiles

import (
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// msg builds a protobuf message from field writers.
type msg []byte

func (m msg) bytes(n protowire.Number, b []byte) msg {
	m = protowire.AppendTag(m, n, protowire.BytesType)
	return protowire.AppendBytes(m, b)
}

func (m msg) varint(n protowire.Number, v uint64) msg {
	m = protowire.AppendTag(m, n, protowire.VarintType)
	return protowire.AppendVarint(m, v)
}

func (m msg) packed(n protowire.Number, vs ...uint64) msg {
	var b []byte
	for _, v := range vs {
		b = protowire.AppendVarint(b, v)
	}
	return m.bytes(n, b)
}

func (m msg) fixed64s(n protowire.Number, count int) msg {
	var b []byte
	for i := range count {
		b = protowire.AppendFixed64(b, uint64(1e18)+uint64(i))
	}
	return m.bytes(n, b)
}

func anyStr(s string) []byte { return msg(nil).bytes(1, []byte(s)) }

// request is what the eBPF profiler sends for one Python process: two CPU
// stacks (counted by timestamps) and one off-CPU stack (with values).
func request() []byte {
	strs := []string{"", "samples", "count", "off_cpu", "nanoseconds", "main", "app.py",
		"handle", "fib", "/usr/lib/libc.so.6", "profile.frame.type", "python", "native",
		"do_syscall_64", "kernel", "service.name"}
	idx := map[string]uint64{}
	for i, s := range strs {
		idx[s] = uint64(i)
	}
	var dict msg
	// The mapping comes before the strings, as the profiler sends it.
	dict = dict.bytes(1, msg(nil).varint(4, idx["/usr/lib/libc.so.6"]))
	for _, s := range strs {
		dict = dict.bytes(5, []byte(s))
	}
	// attributes: 0 frame type python, 1 native, 2 kernel, 3 service.name
	for _, a := range [][2]string{{"profile.frame.type", "python"}, {"profile.frame.type", "native"},
		{"profile.frame.type", "kernel"}, {"service.name", "shop-api"}} {
		dict = dict.bytes(6, msg(nil).varint(1, idx[a[0]]).bytes(2, anyStr(a[1])))
	}
	// functions: 0 main, 1 handle, 2 fib, 3 do_syscall_64
	for _, f := range []string{"main", "handle", "fib", "do_syscall_64"} {
		dict = dict.bytes(3, msg(nil).varint(1, idx[f]).varint(3, idx["app.py"]))
	}
	line := func(fn uint64) []byte { return msg(nil).varint(1, fn).varint(2, 10) }
	// locations: 0 main, 1 handle, 2 fib (python), 3 libc (native, no
	// line), 4 kernel
	dict = dict.bytes(2, msg(nil).bytes(3, line(0)).packed(4, 0))
	dict = dict.bytes(2, msg(nil).bytes(3, line(1)).packed(4, 0))
	dict = dict.bytes(2, msg(nil).bytes(3, line(2)).packed(4, 0))
	dict = dict.bytes(2, msg(nil).varint(1, 0).varint(2, 0x1a2b).packed(4, 1))
	dict = dict.bytes(2, msg(nil).bytes(3, line(3)).varint(4, 2))
	// stacks, leaf first: 0 main>handle>fib, 1 main>handle>libc>kernel
	dict = dict.bytes(7, msg(nil).packed(1, 2, 1, 0))
	dict = dict.bytes(7, msg(nil).packed(1, 4, 3, 1, 0))

	cpu := msg(nil).bytes(1, msg(nil).varint(1, idx["samples"]).varint(2, idx["count"])).
		bytes(2, msg(nil).varint(1, 0).fixed64s(5, 7)).
		bytes(2, msg(nil).varint(1, 1).fixed64s(5, 2)).
		bytes(2, msg(nil).varint(1, 0).fixed64s(5, 3).packed(2, 3)) // tagged with service.name
	off := msg(nil).bytes(1, msg(nil).varint(1, idx["off_cpu"]).varint(2, idx["nanoseconds"])).
		bytes(2, msg(nil).varint(1, 1).packed(4, 1000, 500).fixed64s(5, 2))
	resource := msg(nil).bytes(1, msg(nil).bytes(1, []byte("process.executable.name")).bytes(2, anyStr("python3.12"))).
		bytes(1, msg(nil).bytes(1, []byte("container.id")).bytes(2, anyStr("c0ffee")))
	rp := msg(nil).bytes(1, resource).bytes(2, msg(nil).bytes(2, cpu).bytes(2, off))
	return msg(nil).bytes(1, rp).bytes(2, dict)
}

func TestDecode(t *testing.T) {
	samples, err := Decode(request())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range samples {
		got = append(got, s.Service+" "+s.Process+" "+s.Container+" "+s.Kind+"/"+s.Unit+" "+
			strings.Join(s.Frames, ";")+" = "+itoa(s.Value))
	}
	want := []string{
		"python3.12 python3.12 c0ffee samples/count main;handle;fib = 7",
		"python3.12 python3.12 c0ffee samples/count main;handle;libc.so.6;do_syscall_64 [k] = 2",
		"shop-api python3.12 c0ffee samples/count main;handle;fib = 3",
		"python3.12 python3.12 c0ffee off_cpu/nanoseconds main;handle;libc.so.6;do_syscall_64 [k] = 1500",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func TestDecodeRejectsGarbage(t *testing.T) {
	if _, err := Decode([]byte{0x0a, 0xff, 0xff}); err == nil {
		t.Error("a truncated request was taken")
	}
}

func TestDeepStackKeepsBothEnds(t *testing.T) {
	d := &dictionary{strings: []string{"", "f"}, functions: []function{{name: 1}}}
	var locs []int32
	for range 1000 {
		d.locations = append(d.locations, location{fn: 0})
		locs = append(locs, int32(len(d.locations)-1))
	}
	d.stacks = [][]int32{locs}
	p := msg(nil).bytes(2, msg(nil).varint(1, 0).fixed64s(5, 1))
	out, err := d.profile(p, Sample{Process: "x"}, nil)
	if err != nil || len(out) != 1 {
		t.Fatal(out, err)
	}
	if n := len(out[0].Frames); n != MaxFrames+1 || out[0].Frames[MaxFrames/2] != "…" {
		t.Errorf("%d frames, middle %q", n, out[0].Frames[MaxFrames/2])
	}
}

func TestFold(t *testing.T) {
	samples, _ := Decode(request())
	f := &Folder{}
	f.Add(samples)
	f.Add(samples) // a second report in the same window
	rows, dropped := f.Flush(time.Unix(100, 0))
	if dropped != 0 || len(rows) != 4 {
		t.Fatalf("%d rows, %d dropped", len(rows), dropped)
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].Msg+rows[i].Stream["service"] < rows[j].Msg+rows[j].Stream["service"]
	})
	r := rows[0]
	if r.Msg != "main;handle;fib" || r.Stream["source"] != Source || r.Stream["service"] != "python3.12" ||
		r.Fields["samples"] != "14" || r.Fields["process"] != "python3.12" || r.Fields["container_id"] != "c0ffee" || r.Time != 100e9 {
		t.Errorf("row %+v", r)
	}
	if rows, _ := f.Flush(time.Now()); len(rows) != 0 {
		t.Error("a flush did not start a new window")
	}
	f.MaxStacks = 1
	f.Add(samples)
	if rows, dropped := f.Flush(time.Now()); len(rows) != 1 || dropped != 2+3+1500 {
		t.Errorf("%d rows, %d dropped", len(rows), dropped)
	}
}

// As the profiler v0.166 sends it: no resource attributes, so the program
// is read from the stack, and a thread's name stands in for a stack that
// is all kernel.
func TestProcessFromStack(t *testing.T) {
	d := &dictionary{
		strings:   []string{"", "/usr/bin/python3.12", "/usr/lib/libc.so.6", "thread.name", "fib", "worker_thread"},
		mappings:  []string{"\x000", "\x001", "\x002"},
		functions: []function{{name: 4}, {name: 5}},
		attrs:     []attr{{key: 3, value: "python3"}, {key: 3, value: "kworker/0:1"}},
		locations: []location{
			{mapping: 1, address: 0x10, fn: -1}, // 0 _start in the executable
			{mapping: 2, address: 0x20, fn: -1}, // 1 libc
			{mapping: 0, fn: 0},                 // 2 fib (interpreted)
			{mapping: 0, fn: 1},                 // 3 kernel
		},
		stacks: [][]int32{{2, 1, 0}, {2, 0, 1}, {3}},
	}
	sample := func(stack uint64, attr uint64) msg {
		return msg(nil).varint(1, stack).packed(2, attr).fixed64s(5, 1)
	}
	p := msg(nil).bytes(2, sample(0, 0)).bytes(2, sample(1, 0)).bytes(2, sample(2, 1))
	// Through resource(), with no resource attributes at all.
	scope := msg(nil).bytes(2, p)
	out, err := d.resource(msg(nil).bytes(2, scope), nil)
	if err != nil || len(out) != 3 {
		t.Fatal(out, err)
	}
	for i, want := range []string{"python3.12", "python3.12", "kworker/0:1"} {
		if out[i].Process != want || out[i].Service != want {
			t.Errorf("sample %d: process %q service %q, want %q", i, out[i].Process, out[i].Service, want)
		}
	}
}

func TestNativeFramesMerge(t *testing.T) {
	d := &dictionary{
		strings:   []string{"", "/usr/bin/python3.12", "/usr/lib/libc.so.6", "fib"},
		mappings:  []string{"\x000", "\x001", "\x002"},
		functions: []function{{name: 3}},
		locations: []location{
			{mapping: 1, address: 0x10, fn: -1}, {mapping: 1, address: 0x20, fn: -1},
			{mapping: 2, address: 0x30, fn: -1}, {mapping: 0, fn: 0},
		},
		// leaf first: fib, python3.12 twice, libc, python3.12
		stacks: [][]int32{{3, 0, 1, 2, 0}},
	}
	p := msg(nil).bytes(2, msg(nil).varint(1, 0).fixed64s(5, 1))
	out, _ := d.profile(p, Sample{}, nil)
	if got := strings.Join(out[0].Frames, ";"); got != "python3.12;libc.so.6;python3.12;fib" {
		t.Errorf("frames %s", got)
	}
}
