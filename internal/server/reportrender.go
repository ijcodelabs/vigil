package server

import (
	_ "embed"
	"fmt"
	"html"
	"html/template"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A dashboard or an SLA report as a page without script: the HTML of a
// scheduled email (inline styles and tables, which every mail program
// draws) and the page behind a share link, which adds a line chart drawn
// here as inline SVG. vigil has no renderer of chart images, and mail
// programs drop SVG, so the email has a text sparkline per series instead
// of a picture. The plain-text part of the email is made from the same
// view.

//go:embed report.html
var reportHTML string

var reportTmpl = template.Must(template.New("report").Parse(reportHTML))

const reportTopSeries = 10 // series listed under a timeseries panel

type reportView struct {
	Web      bool // a share page (charts, refresh) rather than an email
	Refresh  int  // seconds; a share page with a moving range
	Title    string
	Subtitle string
	Link     string // open it in vigil (email only)
	Panels   []panelView
	Footer   []string
}

type panelView struct {
	Title string
	Note  string
	Error string
	Stat  *cellView
	Chart template.HTML
	Head  []string
	Rows  [][]cellView
	Lines []lineView
}

type cellView struct {
	Text   string
	Color  string // a level colour, for stat and table cells
	Num    bool   // right-aligned
	Mono   bool
	Swatch string // a series' colour in the chart
}

type lineView struct{ Time, Msg, Src string }

var chartColors = []string{"#5794f2", "#73bf69", "#f2cc0c", "#ff7383", "#b877d9", "#ff9830", "#4ec9c0", "#e06bb0", "#8ab8ff", "#96d98d", "#ffcb7d", "#c4a2e8"}

const (
	levelOK   = "#1f9d55"
	levelWarn = "#d97706"
	levelBad  = "#dc2626"
)

// panelViews turns what the panels showed into what the page lists.
func panelViews(data []panelData, loc *time.Location, web bool) []panelView {
	out := make([]panelView, 0, len(data))
	for _, pd := range data {
		p := pd.Panel
		v := panelView{Title: p.Title}
		switch {
		case pd.Skipped != "":
			v.Note = pd.Skipped
		case pd.Err != "":
			v.Error = "This panel could not be read: " + pd.Err
		case p.Type == "timeseries":
			timeseriesView(&v, pd, web)
		case p.Type == "stat":
			if len(pd.Values) == 0 {
				v.Note = "No data in this time range."
				break
			}
			val := pd.Values[0].Value
			c := &cellView{Text: fmtUnit(val, p.Unit)}
			if p.Warn != nil || p.Crit != nil {
				c.Color = levelOK
				if p.Crit != nil && val >= *p.Crit {
					c.Color = levelBad
				} else if p.Warn != nil && val >= *p.Warn {
					c.Color = levelWarn
				}
			}
			v.Stat = c
			if len(pd.Values) > 1 {
				v.Note = fmt.Sprintf("The first of %d results.", len(pd.Values))
			}
		case p.Type == "table":
			tableView(&v, pd)
		case p.Type == "logs":
			if len(pd.Lines) == 0 {
				v.Note = "No log lines in this time range."
			}
			for _, l := range pd.Lines {
				t := l["_time"]
				if ts, err := time.Parse(time.RFC3339Nano, t); err == nil {
					t = ts.In(loc).Format("Jan 2 15:04:05")
				}
				src := firstOf(l, "container", "unit", "app", "rule", "source")
				if a := l["agent"]; a != "" {
					src = strings.Trim(a+" · "+src, " ·")
				}
				v.Lines = append(v.Lines, lineView{Time: t, Msg: clip(l["_msg"], 500), Src: src})
			}
		}
		out = append(out, v)
	}
	return out
}

func firstOf(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if m[k] != "" {
			return m[k]
		}
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// timeseriesView lists the series with the highest mean, each with its
// last value, lowest, mean and highest over the range.
func timeseriesView(v *panelView, pd panelData, web bool) {
	if len(pd.Series) == 0 {
		v.Note = "No data in this time range."
		return
	}
	type ranked struct {
		s                  seriesData
		color              string
		last, lo, hi, mean float64
	}
	all := make([]ranked, len(pd.Series))
	for i, s := range pd.Series {
		r := ranked{s: s, color: chartColors[i%len(chartColors)]}
		r.last, r.lo, r.hi, r.mean = s.stats()
		all[i] = r
	}
	sort.SliceStable(all, func(i, j int) bool { return nanLow(all[i].mean) > nanLow(all[j].mean) })
	top := all[:min(len(all), reportTopSeries)]
	if web {
		var series []seriesData
		var colors []string
		for _, r := range top {
			series, colors = append(series, r.s), append(colors, r.color)
		}
		v.Chart = lineChart(series, colors, pd.Panel.Unit, pd.Panel.Min)
	}
	v.Head = []string{"Series", "", "Last", "Min", "Mean", "Max"}
	u := pd.Panel.Unit
	for _, r := range top {
		swatch := ""
		if web {
			swatch = r.color
		}
		v.Rows = append(v.Rows, []cellView{{Text: r.s.Name, Mono: true, Swatch: swatch}, {Text: sparkline(r.s.V, 24), Mono: true},
			{Text: fmtUnit(r.last, u), Num: true}, {Text: fmtUnit(r.lo, u), Num: true}, {Text: fmtUnit(r.mean, u), Num: true}, {Text: fmtUnit(r.hi, u), Num: true}})
	}
	if pd.Total > len(top) {
		v.Note = fmt.Sprintf("The %d of %d series with the highest mean.", len(top), pd.Total)
	}
}

func nanLow(f float64) float64 {
	if math.IsNaN(f) {
		return math.Inf(-1)
	}
	return f
}

// tableView is the interface's table: one row per series, label columns,
// then a value column per query, rows matched across queries by labels.
func tableView(v *panelView, pd panelData) {
	p := pd.Panel
	if len(pd.Values) == 0 {
		v.Note = "No data in this time range."
		return
	}
	logs := p.Source == "logs"
	type col struct {
		q     int
		name  string
		title string
	}
	named := map[int][]string{}
	for _, r := range pd.Values {
		if n := r.Labels["__name__"]; logs && n != "" && !contains(named[r.Q], n) {
			named[r.Q] = append(named[r.Q], n)
		}
	}
	var cols []col
	for i, q := range p.Queries {
		names := named[i]
		if len(names) > 1 {
			for _, n := range names {
				cols = append(cols, col{i, n, n})
			}
			continue
		}
		title := "Value"
		if len(p.Queries) > 1 {
			title = q.Legend
			if title == "" {
				title = "Value " + strconv.Itoa(i+1)
			}
		}
		name := ""
		if len(names) == 1 {
			name = names[0]
		}
		cols = append(cols, col{i, name, title})
	}
	type row struct {
		labels map[string]string
		cells  map[string]float64
	}
	var order []string
	rows := map[string]*row{}
	for _, r := range pd.Values {
		key := seriesName(withoutName(r.Labels))
		if rows[key] == nil {
			rows[key] = &row{labels: r.Labels, cells: map[string]float64{}}
			order = append(order, key)
		}
		name := ""
		if logs {
			name = r.Labels["__name__"]
		}
		rows[key].cells[strconv.Itoa(r.Q)+":"+name] = r.Value
	}
	labelCols := p.Columns
	if len(labelCols) == 0 {
		seen := map[string]bool{}
		for _, k := range order {
			for l := range rows[k].labels {
				if l != "__name__" && !seen[l] {
					seen[l] = true
					labelCols = append(labelCols, l)
				}
			}
		}
		sort.Strings(labelCols)
	}
	v.Head = append(append([]string{}, labelCols...), make([]string, len(cols))...)
	for i, c := range cols {
		v.Head[len(labelCols)+i] = c.title
	}
	for n, k := range order {
		if n == reportMaxRows {
			v.Note = fmt.Sprintf("The first %d of %d rows.", reportMaxRows, len(order))
			break
		}
		r := rows[k]
		var cells []cellView
		for _, l := range labelCols {
			cells = append(cells, cellView{Text: r.labels[l], Mono: true})
		}
		for _, c := range cols {
			val, ok := r.cells[strconv.Itoa(c.q)+":"+c.name]
			if !ok {
				cells = append(cells, cellView{Num: true})
				continue
			}
			q := p.Queries[c.q]
			unit := q.Unit
			if unit == "" {
				unit = p.Unit
			}
			cells = append(cells, cellView{Text: fmtUnit(val, unit), Num: true, Color: cellLevel(q, val)})
		}
		v.Rows = append(v.Rows, cells)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func withoutName(l map[string]string) map[string]string {
	out := make(map[string]string, len(l))
	for k, v := range l {
		if k != "__name__" {
			out[k] = v
		}
	}
	return out
}

// cellLevel colours a table cell as the interface does: with red below
// yellow, low values are the bad ones.
func cellLevel(q Query, v float64) string {
	if q.Warn == nil && q.Crit == nil {
		return ""
	}
	low := q.Warn != nil && q.Crit != nil && *q.Crit < *q.Warn
	past := func(t *float64) bool {
		if t == nil {
			return false
		}
		if low {
			return v <= *t
		}
		return v >= *t
	}
	switch {
	case past(q.Crit):
		return levelBad
	case past(q.Warn):
		return levelWarn
	}
	return levelOK
}

// fmtUnit writes a value in its unit, as lib.js does.
func fmtUnit(n float64, unit string) string {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return "–"
	}
	scaled := func(steps []string, base float64, digits int) string {
		x, i := n, 0
		for math.Abs(x) >= base && i < len(steps)-1 {
			x /= base
			i++
		}
		if i == 0 {
			return strings.TrimSpace(fmtNum(x) + " " + steps[0])
		}
		if math.Abs(x) >= 100 {
			digits = 0
		}
		return strconv.FormatFloat(x, 'f', digits, 64) + " " + steps[i]
	}
	fixed := func(x float64, d int) string { return strconv.FormatFloat(x, 'f', d, 64) }
	a := math.Abs(n)
	switch unit {
	case "yesno":
		if n >= 1 {
			return "yes"
		}
		return "no"
	case "percent":
		if a >= 100 {
			return fixed(n, 0) + "%"
		}
		return fixed(n, 1) + "%"
	case "ratio":
		return fixed(n*100, 1) + "%"
	case "bytes":
		return scaled([]string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}, 1024, 1)
	case "bytes/s":
		return scaled([]string{"B/s", "KiB/s", "MiB/s", "GiB/s", "TiB/s"}, 1024, 1)
	case "ops/s":
		return scaled([]string{"/s", "k/s", "M/s"}, 1000, 1)
	case "cores":
		if a >= 10 {
			return fixed(n, 1)
		}
		return fixed(n, 2)
	case "ms":
		if a >= 1000 {
			return fixed(n/1000, 2) + " s"
		}
		if a >= 10 {
			return fixed(n, 0) + " ms"
		}
		return fixed(n, 1) + " ms"
	case "seconds":
		switch {
		case a < 1:
			if a < 0.01 {
				return fixed(n*1000, 2) + " ms"
			}
			return fixed(n*1000, 0) + " ms"
		case a < 120:
			if a < 10 {
				return fixed(n, 2) + " s"
			}
			return fixed(n, 0) + " s"
		case a < 7200:
			return fixed(n/60, 1) + " min"
		case a < 172800:
			return fixed(n/3600, 1) + " h"
		}
		return fixed(n/86400, 1) + " d"
	}
	return scaled([]string{"", "k", "M", "B", "T"}, 1000, 2)
}

// fmtNum is a plain number with up to four decimals (two from 100 on) and
// thousands separated, as the interface writes it.
func fmtNum(n float64) string {
	a := math.Abs(n)
	if a != 0 && (a >= 1e15 || a < 1e-4) {
		return strconv.FormatFloat(n, 'e', 3, 64)
	}
	d := 4
	if a >= 100 {
		d = 2
	}
	s := strconv.FormatFloat(n, 'f', d, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	whole, frac, _ := strings.Cut(s, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if frac != "" {
		whole += "." + frac
	}
	if whole == "0" {
		sign = ""
	}
	return sign + whole
}

var sparkBars = []rune("▁▂▃▄▅▆▇█")

// sparkline draws a series as a row of block characters, the mean of each
// of n buckets: a shape that survives any mail program, HTML or not.
func sparkline(vals []float64, n int) string {
	if len(vals) == 0 {
		return ""
	}
	if len(vals) < n {
		n = len(vals)
	}
	buckets := make([]float64, n)
	for i := range buckets {
		a, b := i*len(vals)/n, (i+1)*len(vals)/n
		sum := 0.0
		for _, v := range vals[a:b] {
			sum += v
		}
		buckets[i] = sum / float64(b-a)
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range buckets {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	out := make([]rune, n)
	for i, v := range buckets {
		k := 0
		if hi > lo {
			k = int(math.Round((v - lo) / (hi - lo) * float64(len(sparkBars)-1)))
		}
		out[i] = sparkBars[k]
	}
	return string(out)
}

// lineChart draws series as an SVG line chart with a y axis of four
// values and the start, middle and end times under it. Every text in it
// is escaped; the page's CSP allows no script, so it is only a picture.
func lineChart(series []seriesData, colors []string, unit string, minY *float64) template.HTML {
	const w, h, left, right, top, bottom = 720.0, 220.0, 70.0, 10.0, 10.0, 24.0
	var t0, t1 int64 = math.MaxInt64, math.MinInt64
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range series {
		for i, t := range s.T {
			t0, t1 = min(t0, t), max(t1, t)
			lo, hi = math.Min(lo, s.V[i]), math.Max(hi, s.V[i])
		}
	}
	if t0 > t1 {
		return ""
	}
	if minY != nil {
		lo = math.Min(*minY, lo)
	}
	if hi == lo {
		hi, lo = hi+1, lo-1
	}
	if t1 == t0 {
		t1 = t0 + 1
	}
	x := func(t int64) float64 { return left + float64(t-t0)/float64(t1-t0)*(w-left-right) }
	y := func(v float64) float64 { return top + (1-(v-lo)/(hi-lo))*(h-top-bottom) }
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="100%%" role="img" style="display:block;max-width:%.0fpx">`, w, h, w)
	for i := 0; i <= 3; i++ {
		v := lo + (hi-lo)*float64(i)/3
		fmt.Fprintf(&b, `<line x1="%.0f" x2="%.0f" y1="%.1f" y2="%.1f" stroke="#8884" stroke-width="1"/>`, left, w-right, y(v), y(v))
		fmt.Fprintf(&b, `<text x="%.0f" y="%.1f" text-anchor="end" font-size="11" fill="#888">%s</text>`, left-6, y(v)+4, html.EscapeString(fmtUnit(v, unit)))
	}
	span := time.Duration(t1-t0) * time.Second
	layout := "15:04"
	if span > 36*time.Hour {
		layout = "Jan 2 15:04"
	}
	for i, anchor := range []string{"start", "middle", "end"} {
		t := t0 + (t1-t0)*int64(i)/2
		fmt.Fprintf(&b, `<text x="%.0f" y="%.0f" text-anchor="%s" font-size="11" fill="#888">%s UTC</text>`, x(t), h-6, anchor,
			time.Unix(t, 0).UTC().Format(layout))
	}
	// A gap of more than three steps and a twentieth of the range is a gap
	// in the line; shorter ones (a missed scrape) are drawn across.
	gap := max(3*(int64(span.Seconds())/reportPoints+1), int64(span.Seconds())/20)
	for i, s := range series {
		var segs [][]string
		for j, t := range s.T {
			if j == 0 || t-s.T[j-1] > gap {
				segs = append(segs, nil)
			}
			segs[len(segs)-1] = append(segs[len(segs)-1], fmt.Sprintf("%.1f,%.1f", x(t), y(s.V[j])))
		}
		fmt.Fprintf(&b, `<g stroke="%s" fill="none" stroke-width="1.5"><title>%s</title>`, colors[i], html.EscapeString(s.Name))
		for _, seg := range segs {
			if len(seg) == 1 { // a point on its own: a dot, or it would not show
				xy := strings.Split(seg[0], ",")
				fmt.Fprintf(&b, `<circle cx="%s" cy="%s" r="2" fill="%s" stroke="none"/>`, xy[0], xy[1], colors[i])
				continue
			}
			fmt.Fprintf(&b, `<polyline points="%s"/>`, strings.Join(seg, " "))
		}
		b.WriteString(`</g>`)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// reportText is the plain-text part of an email.
func reportText(v reportView) string {
	var b strings.Builder
	b.WriteString(v.Title + "\n" + v.Subtitle + "\n")
	if v.Link != "" {
		b.WriteString("Open in vigil: " + v.Link + "\n")
	}
	for _, p := range v.Panels {
		b.WriteString("\n== " + p.Title + " ==\n")
		if p.Error != "" {
			b.WriteString(p.Error + "\n")
		}
		if p.Stat != nil {
			b.WriteString(p.Stat.Text + "\n")
		}
		if len(p.Rows) > 0 {
			widths := make([]int, len(p.Head))
			for i, h := range p.Head {
				widths[i] = len([]rune(h))
			}
			for _, r := range p.Rows {
				for i, c := range r {
					widths[i] = min(60, max(widths[i], len([]rune(c.Text))))
				}
			}
			line := func(cells []string, nums []bool) {
				var parts []string
				for i, c := range cells {
					c = string([]rune(c)[:min(len([]rune(c)), 60)])
					pad := strings.Repeat(" ", max(0, widths[i]-len([]rune(c))))
					if nums != nil && nums[i] {
						parts = append(parts, pad+c)
					} else {
						parts = append(parts, c+pad)
					}
				}
				b.WriteString(strings.TrimRight(strings.Join(parts, "  "), " ") + "\n")
			}
			line(p.Head, nil)
			for _, r := range p.Rows {
				cells, nums := make([]string, len(r)), make([]bool, len(r))
				for i, c := range r {
					cells[i], nums[i] = c.Text, c.Num
				}
				line(cells, nums)
			}
		}
		for _, l := range p.Lines {
			b.WriteString(l.Time + "  " + l.Msg)
			if l.Src != "" {
				b.WriteString("  (" + l.Src + ")")
			}
			b.WriteString("\n")
		}
		if p.Note != "" {
			b.WriteString(p.Note + "\n")
		}
	}
	if len(v.Footer) > 0 {
		b.WriteString("\n--\n" + strings.Join(v.Footer, "\n") + "\n")
	}
	return b.String()
}
