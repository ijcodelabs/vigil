package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/mail"
)

// Scheduled reports: a dashboard or the SLA report, sent by email daily,
// weekly or monthly at an hour in a time zone. Admins make them; the mail
// goes to the addresses on the schedule, which need no vigil account. The
// loop sends a report once per due time: a server that was down over one
// or more due times sends the latest one once when it is back.

const (
	maxReportRecipients = 20
	maxReportSchedules  = 200
	reportRetries       = 3                // sends of one due time before it is given up
	reportRetryAfter    = 10 * time.Minute // between them
)

// reportRanges are the ranges a dashboard report can cover, as the time
// range picker offers them (seconds).
var reportRanges = map[int64]bool{3600: true, 10800: true, 21600: true, 43200: true, 86400: true, 172800: true,
	604800: true, 2592000: true}

// ReportSchedule is what is sent, when and to whom.
type ReportSchedule struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"` // dashboard or slo
	Subject string `json:"subject,omitempty"`
	// Dashboard: which one, the range up to the moment of sending (seconds),
	// and the variables' values (empty or absent: All).
	Dashboard string            `json:"dashboard,omitempty"`
	Last      int64             `json:"last,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`
	// SLO: last_month (the default), this_month (so far) or last_quarter.
	Period string `json:"period,omitempty"`

	Every   string   `json:"every"`             // daily, weekly or monthly (on the 1st)
	Weekday int      `json:"weekday,omitempty"` // weekly: 0 Sunday … 6 Saturday
	Hour    int      `json:"hour"`              // 0-23, in Zone
	Zone    string   `json:"zone"`              // IANA, e.g. Europe/Berlin
	To      []string `json:"to"`
	Paused  bool     `json:"paused,omitempty"`

	// Kept by the server.
	CreatedBy string     `json:"created_by,omitempty"`
	Created   time.Time  `json:"created,omitzero"`
	Next      *time.Time `json:"next,omitempty"`
	LastSent  *time.Time `json:"last_sent,omitempty"`
	LastError string     `json:"last_error,omitempty"`
}

// check normalises a schedule and says what is wrong with it.
func (r *ReportSchedule) check(dashboards func(string) (*Dashboard, error)) error {
	r.Subject = strings.TrimSpace(r.Subject)
	if len(r.Subject) > 200 || strings.ContainsAny(r.Subject, "\r\n") {
		return errors.New("the subject is one line of up to 200 characters")
	}
	switch r.Kind {
	case "dashboard":
		if r.Last == 0 {
			r.Last = 86400
		}
		if !reportRanges[r.Last] {
			return errors.New("last is the range in seconds: 1, 3, 6, 12, 24 or 48 hours, 7 or 30 days")
		}
		d, err := dashboards(r.Dashboard)
		if err != nil {
			return err
		}
		if err := checkVariables(d, r.Variables); err != nil {
			return err
		}
		r.Period = ""
	case "slo":
		if r.Period == "" {
			r.Period = "last_month"
		}
		if r.Period != "last_month" && r.Period != "this_month" && r.Period != "last_quarter" {
			return errors.New("period is last_month, this_month or last_quarter")
		}
		r.Dashboard, r.Last, r.Variables = "", 0, nil
	default:
		return errors.New("kind is dashboard or slo")
	}
	switch r.Every {
	case "daily", "monthly":
		r.Weekday = 0
	case "weekly":
		if r.Weekday < 0 || r.Weekday > 6 {
			return errors.New("weekday is 0 (Sunday) to 6 (Saturday)")
		}
	default:
		return errors.New("every is daily, weekly or monthly")
	}
	if r.Hour < 0 || r.Hour > 23 {
		return errors.New("hour is 0 to 23")
	}
	if r.Zone == "" {
		r.Zone = "UTC"
	}
	if _, err := time.LoadLocation(r.Zone); err != nil {
		return fmt.Errorf("time zone %q is not known", r.Zone)
	}
	if len(r.To) == 0 || len(r.To) > maxReportRecipients {
		return fmt.Errorf("between 1 and %d recipients", maxReportRecipients)
	}
	seen := map[string]bool{}
	var to []string
	for _, a := range r.To {
		addr, err := mail.Address(a)
		if err != nil {
			return err
		}
		if k := strings.ToLower(addr); !seen[k] {
			seen[k] = true
			to = append(to, addr)
		}
	}
	r.To = to
	return nil
}

// checkVariables allows values only for the dashboard's own variables, one
// line each: they go into its queries as they are.
func checkVariables(d *Dashboard, values map[string]string) error {
	for k, v := range values {
		known := false
		for _, dv := range d.Variables {
			known = known || dv.Name == k
		}
		if !known {
			return fmt.Errorf("the dashboard has no variable %q", k)
		}
		if len(v) > 200 || strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("variable %q: a value of up to 200 characters on one line", k)
		}
	}
	return nil
}

// nextRun is the first due time after t: at Hour in the schedule's zone on
// the next day that fits. Days are counted in the zone, so the hour stays
// the local one across daylight saving time. An hour that a clock change
// skips (02:30 in spring) is moved on by the zone's rules (to 03:30); an
// hour that happens twice is due once, since each local day has one due
// time.
func (r *ReportSchedule) nextRun(t time.Time) time.Time {
	loc, err := time.LoadLocation(r.Zone)
	if err != nil {
		loc = time.UTC
	}
	local := t.In(loc)
	for i := 0; i < 400; i++ {
		day := time.Date(local.Year(), local.Month(), local.Day()+i, 0, 0, 0, 0, loc)
		switch {
		case r.Every == "weekly" && int(day.Weekday()) != r.Weekday:
			continue
		case r.Every == "monthly" && day.Day() != 1:
			continue
		}
		at := time.Date(day.Year(), day.Month(), day.Day(), r.Hour, 0, 0, 0, loc)
		if at.After(t) {
			return at
		}
	}
	return time.Time{} // not reached: every kind has a day within 400
}

// describe says when a schedule sends, for the email's footer.
func (r *ReportSchedule) describe() string {
	at := fmt.Sprintf("%02d:00 %s", r.Hour, r.Zone)
	switch r.Every {
	case "weekly":
		return "every " + time.Weekday(r.Weekday).String() + " at " + at
	case "monthly":
		return "on the 1st of every month at " + at
	}
	return "every day at " + at
}

func initReports(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS report_schedules (id INTEGER PRIMARY KEY AUTOINCREMENT, doc TEXT NOT NULL,
		created_by TEXT NOT NULL, created INTEGER NOT NULL,
		last_slot INTEGER NOT NULL,                -- the due time last dealt with (sent or given up)
		tries INTEGER NOT NULL DEFAULT 0,          -- failed sends of the due time after last_slot
		failed_at INTEGER NOT NULL DEFAULT 0,
		last_sent INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '')`)
	if err == nil {
		err = initShares(db)
	}
	return err
}

type scheduleRow struct {
	ReportSchedule
	lastSlot, failedAt time.Time
	tries              int
}

func (s *Store) ReportSchedules() ([]scheduleRow, error) {
	rows, err := s.db.Query(`SELECT id, doc, created_by, created, last_slot, tries, failed_at, last_sent, last_error FROM report_schedules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scheduleRow
	for rows.Next() {
		var r scheduleRow
		var doc string
		var created, slot, failed, sent int64
		if err := rows.Scan(&r.ID, &doc, &r.CreatedBy, &created, &slot, &r.tries, &failed, &sent, &r.LastError); err != nil {
			return nil, err
		}
		id, by := r.ID, r.CreatedBy
		if err := json.Unmarshal([]byte(doc), &r.ReportSchedule); err != nil {
			return nil, err
		}
		r.ID, r.CreatedBy, r.Created = id, by, time.Unix(created, 0).UTC()
		r.lastSlot, r.failedAt = time.Unix(slot, 0), time.Unix(failed, 0)
		if sent > 0 {
			t := time.Unix(sent, 0).UTC()
			r.LastSent = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scheduleDoc(r ReportSchedule) string {
	r.ID, r.CreatedBy, r.Created, r.Next, r.LastSent, r.LastError = 0, "", time.Time{}, nil, nil, ""
	b, _ := json.Marshal(r)
	return string(b)
}

func (s *Store) AddReportSchedule(r ReportSchedule, by string, now time.Time) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO report_schedules (doc, created_by, created, last_slot) VALUES (?, ?, ?, ?)`,
		scheduleDoc(r), by, now.Unix(), now.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateReportSchedule replaces a schedule. Its due times count from now:
// a changed hour does not send at once for a time that passed today.
func (s *Store) UpdateReportSchedule(r ReportSchedule, now time.Time) (bool, error) {
	res, err := s.db.Exec(`UPDATE report_schedules SET doc = ?, last_slot = ?, tries = 0, failed_at = 0 WHERE id = ?`,
		scheduleDoc(r), now.Unix(), r.ID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) DeleteReportSchedule(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM report_schedules WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// reportSent records a send: slot is the due time it was for (zero for
// "Send now", which moves no due time).
func (s *Store) reportSent(id int64, slot time.Time, at time.Time, sendErr error) error {
	msg := ""
	if sendErr != nil {
		msg = clip(sendErr.Error(), 500)
	}
	if slot.IsZero() {
		if sendErr == nil {
			_, err := s.db.Exec(`UPDATE report_schedules SET last_sent = ?, last_error = '' WHERE id = ?`, at.Unix(), id)
			return err
		}
		_, err := s.db.Exec(`UPDATE report_schedules SET last_error = ? WHERE id = ?`, msg, id)
		return err
	}
	if sendErr == nil {
		_, err := s.db.Exec(`UPDATE report_schedules SET last_slot = ?, tries = 0, failed_at = 0, last_sent = ?, last_error = '' WHERE id = ?`,
			slot.Unix(), at.Unix(), id)
		return err
	}
	// A failed send is tried again later, up to reportRetries times; then
	// the due time is given up and the next one waited for.
	_, err := s.db.Exec(`UPDATE report_schedules SET failed_at = ?, last_error = ?,
		last_slot = CASE WHEN tries + 1 >= ? THEN ? ELSE last_slot END,
		tries = CASE WHEN tries + 1 >= ? THEN 0 ELSE tries + 1 END WHERE id = ?`,
		at.Unix(), msg, reportRetries, slot.Unix(), reportRetries, id)
	return err
}

// reportLoop sends the reports that are due, once a minute.
func (s *Server) reportLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		s.sendDueReports(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sendDueReports sends each schedule whose next due time has come. When
// several due times passed (the server was down), only the latest is sent.
func (s *Server) sendDueReports(ctx context.Context, now time.Time) {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	list, err := s.store.ReportSchedules()
	if err != nil {
		s.log.Warn("report schedules not read", "err", err)
		return
	}
	for _, r := range list {
		if r.Paused || ctx.Err() != nil {
			continue
		}
		due := r.nextRun(r.lastSlot)
		if due.IsZero() || due.After(now) {
			continue
		}
		if r.tries > 0 && now.Sub(r.failedAt) < reportRetryAfter {
			continue
		}
		for n := r.nextRun(due); !n.IsZero() && !n.After(now); n = r.nextRun(n) {
			due = n
		}
		err := s.sendReport(ctx, r.ReportSchedule, now)
		if err != nil {
			s.log.Warn("scheduled report not sent", "schedule", r.ID, "err", err)
		}
		if err := s.store.reportSent(r.ID, due, now, err); err != nil {
			s.log.Error("scheduled report not recorded", "schedule", r.ID, "err", err)
		}
	}
}

// sendReport makes the report and mails it.
func (s *Server) sendReport(ctx context.Context, r ReportSchedule, now time.Time) error {
	v, err := s.reportView(ctx, r, now)
	if err != nil {
		return err
	}
	var page bytes.Buffer
	if err := reportTmpl.Execute(&page, v); err != nil {
		return err
	}
	subject := r.Subject
	if subject == "" {
		subject = v.Title
	}
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return s.SendMail(sctx, mail.Message{To: r.To, Subject: subject, Body: reportText(v), HTML: page.String()})
}

func (s *Server) dashboardByID(id string) (*Dashboard, error) {
	body, found, err := s.store.Dashboard(id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("no dashboard %q", id)
	}
	d := &Dashboard{}
	if err := json.Unmarshal([]byte(body), d); err != nil {
		return nil, err
	}
	d.ID = id
	return d, nil
}

func (s *Server) externalURL() string { return strings.TrimRight(s.cfg.ExternalURL, "/") }

// reportView works out what a schedule sends now.
func (s *Server) reportView(ctx context.Context, r ReportSchedule, now time.Time) (reportView, error) {
	loc, err := time.LoadLocation(r.Zone)
	if err != nil {
		loc = time.UTC
	}
	footer := []string{"Sent by vigil " + r.describe() + ", as scheduled by " + r.CreatedBy + "."}
	if r.Kind == "slo" {
		v, err := s.sloReportView(ctx, r.Period, now)
		v.Footer = append(v.Footer, footer...)
		return v, err
	}
	d, err := s.dashboardByID(r.Dashboard)
	if err != nil {
		return reportView{}, err
	}
	from := now.Add(-time.Duration(r.Last) * time.Second)
	v := reportView{Title: d.Title, Footer: footer,
		Subtitle: rangeText(from, now, loc) + variablesText(d, r.Variables),
		Panels:   panelViews(s.runPanels(ctx, d, r.Variables, from, now), loc, false)}
	if ext := s.externalURL(); ext != "" {
		q := url.Values{"last": {strconv.FormatInt(r.Last, 10)}}
		for k, val := range r.Variables {
			if val != "" {
				q.Set("var-"+k, val)
			}
		}
		v.Link = ext + "/#/dashboards/" + url.PathEscape(d.ID) + "?" + q.Encode()
	}
	v.Footer = append(v.Footer, "Mail programs show no charts: each series has its shape as a line of bars, and its numbers over the range.")
	return v, nil
}

func rangeText(from, to time.Time, loc *time.Location) string {
	layout := "2 Jan 2006 15:04"
	return from.In(loc).Format(layout) + " to " + to.In(loc).Format(layout) + " " + zoneName(to.In(loc))
}

func zoneName(t time.Time) string {
	name, _ := t.Zone()
	if t.Location().String() != "UTC" && t.Location().String() != "Local" {
		return "(" + t.Location().String() + ")"
	}
	return name
}

func variablesText(d *Dashboard, values map[string]string) string {
	var parts []string
	for _, v := range d.Variables {
		val := values[v.Name]
		if val == "" {
			val = "All"
		}
		parts = append(parts, v.Name+": "+val)
	}
	if len(parts) == 0 {
		return ""
	}
	return " · " + strings.Join(parts, ", ")
}

// sloReportView is the SLA report as a table: the numbers the report page
// shows, one row per SLO.
func (s *Server) sloReportView(ctx context.Context, which string, now time.Time) (reportView, error) {
	month, quarter := previousPeriods(now)
	period := month
	switch which {
	case "this_month":
		period = monthPeriod(now)
	case "last_quarter":
		period = quarter
	}
	rep, err := s.sloReport(ctx, period, now)
	if err != nil {
		return reportView{}, err
	}
	v := reportView{Title: "SLA report " + rep.Period,
		Subtitle: rep.From.Format("2 Jan 2006") + " to " + rep.To.Add(-time.Second).Format("2 Jan 2006") + " (UTC)"}
	if !rep.Final {
		v.Subtitle += " · not final: the period is not over"
	}
	if ext := s.externalURL(); ext != "" {
		v.Link = ext + "/#/slos/~report/" + rep.Period
	}
	v.Panels = []panelView{sloReportPanel(rep)}
	v.Footer = []string{"Periods are calendar months and quarters in UTC. * The objective changed during the period."}
	return v, nil
}

// sloReportPanel is the report's table: one row per SLO.
func sloReportPanel(rep *SLOReport) panelView {
	p := panelView{Title: "Service level objectives",
		Head: []string{"SLO", "Service", "Objective", "Achieved", "Met", "Budget used", "Bad events", "Worst day", "Incidents", "Coverage"}}
	pct := func(f float64) string { return strconv.FormatFloat(f, 'f', 3, 64) + "%" }
	for _, r := range rep.SLOs {
		obj := pct(r.Objective)
		if r.ObjectiveChanged {
			obj += " *"
		}
		achieved, met, used, color := "–", "no events", "–", ""
		if r.Achieved != nil {
			achieved, used = pct(*r.Achieved), strconv.FormatFloat(100**r.BudgetUsed, 'f', 1, 64)+"%"
			met, color = "met", levelOK
			if !*r.Met {
				met, color = "missed", levelBad
			}
		}
		worst := ""
		if r.WorstDay != nil {
			worst = r.WorstDay.Day + " (" + pct(r.WorstDay.Achieved) + ")"
		}
		p.Rows = append(p.Rows, []cellView{{Text: r.Name, Mono: true}, {Text: r.Service}, {Text: obj, Num: true},
			{Text: achieved, Num: true, Color: color}, {Text: met, Color: color}, {Text: used, Num: true},
			{Text: fmtNum(r.Bad), Num: true}, {Text: worst}, {Text: strconv.Itoa(len(r.Incidents)), Num: true},
			{Text: strconv.FormatFloat(100*r.Coverage, 'f', 1, 64) + "%", Num: true}})
	}
	if len(rep.SLOs) == 0 {
		p.Note = "No SLO counted anything in this period."
	}
	return p
}

func (s *Server) reportRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/reports", s.admin(func(w http.ResponseWriter, r *http.Request) {
		list, err := s.store.ReportSchedules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out := []ReportSchedule{}
		dash := r.URL.Query().Get("dashboard")
		for _, row := range list {
			if dash != "" && row.Dashboard != dash {
				continue
			}
			sch := row.ReportSchedule
			if !sch.Paused {
				next := row.nextRun(row.lastSlot)
				if !next.After(time.Now()) {
					next = time.Now() // due: the loop sends it within a minute
				}
				sch.Next = &next
			}
			out = append(out, sch)
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("POST /api/v1/reports", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var in ReportSchedule
		if !readJSON(w, r, &in) {
			return
		}
		if err := in.check(s.dashboardByID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if list, err := s.store.ReportSchedules(); err == nil && len(list) >= maxReportSchedules {
			http.Error(w, fmt.Sprintf("at most %d schedules", maxReportSchedules), http.StatusConflict)
			return
		}
		id, err := s.store.AddReportSchedule(in, caller(r).User, time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.log.Info("report scheduled", "id", id, "kind", in.Kind, "dashboard", in.Dashboard, "recipients", len(in.To), "by", caller(r).User)
		writeJSON(w, map[string]int64{"id": id})
	}))
	mux.HandleFunc("PUT /api/v1/reports/{id}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		var in ReportSchedule
		if !readJSON(w, r, &in) {
			return
		}
		if err := in.check(s.dashboardByID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		in.ID = id
		ok, err := s.store.UpdateReportSchedule(in, time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no such schedule", http.StatusNotFound)
			return
		}
		s.log.Info("report schedule changed", "id", id, "by", caller(r).User)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/v1/reports/{id}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		ok, err := s.store.DeleteReportSchedule(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no such schedule", http.StatusNotFound)
			return
		}
		s.log.Info("report schedule removed", "id", id, "by", caller(r).User)
		w.WriteHeader(http.StatusNoContent)
	}))
	// Send now: to test a schedule. Due times stay as they are.
	mux.HandleFunc("POST /api/v1/reports/{id}/send", s.admin(func(w http.ResponseWriter, r *http.Request) {
		sch, ok := s.reportSchedule(w, r)
		if !ok {
			return
		}
		now := time.Now()
		err := s.sendReport(r.Context(), sch, now)
		if err := s.store.reportSent(sch.ID, time.Time{}, now, err); err != nil {
			s.log.Error("report send not recorded", "err", err)
		}
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.log.Info("report sent now", "id", sch.ID, "by", caller(r).User)
		writeJSON(w, map[string]any{"ok": true})
	}))
	// Preview: the email's HTML as it would be sent now.
	mux.HandleFunc("GET /api/v1/reports/{id}/preview", s.admin(func(w http.ResponseWriter, r *http.Request) {
		sch, ok := s.reportSchedule(w, r)
		if !ok {
			return
		}
		v, err := s.reportView(r.Context(), sch, time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if r.URL.Query().Get("format") == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(reportText(v)))
			return
		}
		pageHeaders(w)
		reportTmpl.Execute(w, v)
	}))
}

func (s *Server) reportSchedule(w http.ResponseWriter, r *http.Request) (ReportSchedule, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	list, err := s.store.ReportSchedules()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return ReportSchedule{}, false
	}
	for _, row := range list {
		if row.ID == id {
			return row.ReportSchedule, true
		}
	}
	http.Error(w, "no such schedule", http.StatusNotFound)
	return ReportSchedule{}, false
}

// pageHeaders are those of a page vigil draws without script: nothing
// loads from anywhere, nothing frames it, and no address leaves it.
func pageHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
}
