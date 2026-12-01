package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

// An admin makes a schedule; everyone sees who is on call; a viewer takes
// a shift over (only for themselves); alerts the schedule covers carry the
// name of the person on call.
func TestOncallSchedules(t *testing.T) {
	srv, central := startServer(t, "http://127.0.0.1:1")
	boot := newClient(t, central.URL)
	boot.login("admin", "admin-token-secret")
	if code, body, _ := boot.do("PUT", "/api/v1/users/ada", `{"password":"a-long-password-1","role":"admin"}`); code != 204 {
		t.Fatalf("user: %d %s", code, body)
	}
	ada, vera := newClient(t, central.URL), newClient(t, central.URL)
	ada.login("ada", "a-long-password-1")
	if code, body, _ := ada.do("PUT", "/api/v1/users/vera", `{"password":"a-long-password-1","role":"viewer"}`); code != 204 {
		t.Fatalf("user: %d %s", code, body)
	}
	vera.login("vera", "a-long-password-1")

	// Ada and vera swap weekly; the first week started a while ago and ada had it.
	start := time.Now().UTC().AddDate(0, 0, -7*10-1).Format("2006-01-02")
	sched := fmt.Sprintf(`{"title":"Shop on call","tz":"UTC","matchers":["team=shop"],
		"layers":[{"users":["ada","vera"],"rotation":"weekly","start":%q,"handoff":"00:00"}]}`, start)
	if code, _, _ := vera.do("PUT", "/api/v1/oncall/shop", sched); code != 403 {
		t.Errorf("a viewer made a schedule: %d", code)
	}
	if code, body, _ := ada.do("PUT", "/api/v1/oncall/shop", strings.Replace(sched, `"vera"]`, `"zed"]`, 1)); code != 400 || !strings.Contains(body, "zed") {
		t.Errorf("unknown user: %d %s", code, body)
	}
	if code, body, _ := ada.do("PUT", "/api/v1/oncall/shop", sched); code != 200 {
		t.Fatalf("schedule: %d %s", code, body)
	}
	type view struct {
		Schedules []struct {
			Name   string
			Now    struct{ User string }
			Shifts []struct{ User string }
		}
		Users []string
	}
	get := func() view {
		_, body, _ := vera.do("GET", "/api/v1/oncall", "")
		var v view
		json.Unmarshal([]byte(body), &v)
		return v
	}
	v := get()
	if len(v.Schedules) != 1 || v.Schedules[0].Now.User == "" || len(v.Schedules[0].Shifts) < 2 {
		t.Fatalf("list: %+v", v)
	}
	first := v.Schedules[0].Now.User // 10 weeks and a day in: an even week, so ada
	if first != "ada" {
		t.Errorf("on call now: %s, want ada", first)
	}

	// An alert for the shop carries ada; one for someone else carries nobody.
	now := time.Now()
	srv.SendAlerts(context.Background(), []alerting.Alert{
		{Labels: map[string]string{"alertname": "CartDown", "team": "shop", "severity": "critical"}, StartsAt: now, EndsAt: now.Add(time.Hour)},
		{Labels: map[string]string{"alertname": "DiskFull", "team": "db", "severity": "warning"}, StartsAt: now, EndsAt: now.Add(time.Hour)},
	})
	oncallOf := func(name string) string {
		_, body, _ := ada.do("GET", "/alertmanager/api/v2/alerts", "")
		var alerts []struct {
			Labels      map[string]string
			Annotations map[string]string
		}
		json.Unmarshal([]byte(body), &alerts)
		for _, a := range alerts {
			if a.Labels["alertname"] == name {
				return a.Annotations["oncall"]
			}
		}
		return "missing"
	}
	if got := oncallOf("CartDown"); got != "ada" {
		t.Errorf("CartDown oncall: %q", got)
	}
	if got := oncallOf("DiskFull"); got != "" {
		t.Errorf("DiskFull oncall: %q", got)
	}

	// Vera takes the next two hours over; she cannot put ada on call.
	from, to := now.Add(-time.Minute).UTC().Format(time.RFC3339), now.Add(2*time.Hour).UTC().Format(time.RFC3339)
	if code, _, _ := vera.do("POST", "/api/v1/oncall/shop/overrides", fmt.Sprintf(`{"user":"ada","start":%q,"end":%q}`, from, to)); code != 403 {
		t.Errorf("a viewer put someone else on call: %d", code)
	}
	code, body, _ := vera.do("POST", "/api/v1/oncall/shop/overrides", fmt.Sprintf(`{"start":%q,"end":%q,"note":"ada at the dentist"}`, from, to))
	if code != 200 {
		t.Fatalf("override: %d %s", code, body)
	}
	var o struct{ ID int64 }
	json.Unmarshal([]byte(body), &o)
	if v := get(); v.Schedules[0].Now.User != "vera" {
		t.Errorf("after the override: %+v", v.Schedules[0].Now)
	}
	srv.SendAlerts(context.Background(), []alerting.Alert{
		{Labels: map[string]string{"alertname": "CartSlow", "team": "shop", "severity": "warning"}, StartsAt: now, EndsAt: now.Add(time.Hour)},
	})
	if got := oncallOf("CartSlow"); got != "vera" {
		t.Errorf("CartSlow oncall: %q", got)
	}
	if code, _, _ := vera.do("POST", "/api/v1/oncall/shop/overrides", `{"start":"2020-01-01T00:00:00Z","end":"2020-01-02T00:00:00Z"}`); code != 400 {
		t.Errorf("an override in the past: %d", code)
	}
	if code, _, _ := vera.do("DELETE", fmt.Sprintf("/api/v1/oncall/shop/overrides/%d", o.ID), ""); code != 204 {
		t.Errorf("vera removes her own override: %d", code)
	}
	if v := get(); v.Schedules[0].Now.User != "ada" {
		t.Errorf("after removing the override: %+v", v.Schedules[0].Now)
	}

	if code, _, _ := ada.do("DELETE", "/api/v1/oncall/shop", ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if v := get(); len(v.Schedules) != 0 {
		t.Errorf("after delete: %+v", v)
	}
}
