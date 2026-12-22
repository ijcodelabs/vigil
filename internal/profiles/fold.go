package profiles

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/model"
)

// Source is the value of the log store's "source" field on profile rows;
// only the server's profile endpoint may set it.
const Source = "profile"

// Folder adds samples up per service, process, container, kind and stack
// until Flush, so a window's rows are one per distinct stack and not one
// per report of the profiler.
type Folder struct {
	// MaxStacks bounds the distinct stacks kept per window; the samples
	// of stacks past it are counted in Dropped.
	MaxStacks int

	mu      sync.Mutex
	counts  map[key]int64
	dropped int64
}

type key struct {
	service, process, container, kind, unit, stack string
}

func (f *Folder) Add(samples []Sample) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = map[key]int64{}
	}
	limit := f.MaxStacks
	if limit <= 0 {
		limit = 20000
	}
	for _, s := range samples {
		k := key{s.Service, s.Process, s.Container, s.Kind, s.Unit, strings.Join(s.Frames, ";")}
		if _, ok := f.counts[k]; !ok && len(f.counts) >= limit {
			f.dropped += s.Value
			continue
		}
		f.counts[k] += s.Value
	}
}

// Flush returns the window's rows, stamped at, and starts a new window.
// dropped is what MaxStacks left out.
func (f *Folder) Flush(at time.Time) (rows []model.LogEntry, dropped int64) {
	f.mu.Lock()
	counts, dropped := f.counts, f.dropped
	f.counts, f.dropped = nil, 0
	f.mu.Unlock()
	ts := at.UnixNano()
	rows = make([]model.LogEntry, 0, len(counts))
	for k, n := range counts {
		fields := map[string]string{"samples": strconv.FormatInt(n, 10), "kind": k.kind, "process": k.process}
		if k.unit != "" {
			fields["unit"] = k.unit
		}
		if k.container != "" {
			fields["container_id"] = k.container
		}
		rows = append(rows, model.LogEntry{Time: ts, Msg: k.stack,
			Stream: map[string]string{"source": Source, "service": k.service}, Fields: fields})
	}
	return rows, dropped
}
