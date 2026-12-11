package incidents

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/entities"
)

func withEntities(labels map[string]string, spec string, extra map[string]string) Signal {
	ann := map[string]string{entities.Annotation: spec}
	for k, v := range extra {
		ann[k] = v
	}
	return FromAlert(alerting.ActiveAlert{Alert: alerting.Alert{Labels: labels, Annotations: ann}})
}

func sshAlert(name, agent, from string) Signal {
	return withEntities(map[string]string{"alertname": name, "agent": agent, "ssh_from": from, "category": "security", "severity": "warning"},
		"ip=ssh_from, host=agent", nil)
}

func byTitleKey(t *testing.T, tr *Tracker, key string) Incident {
	t.Helper()
	in, err := tr.ByKey(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// One address failing SSH on three hosts is linked across them; an
// incident a week and more away is not, nor one about another address.
func TestEntitiesAndRelated(t *testing.T) {
	tr := newTracker(t)
	a := sshAlert("SshLoginAfterFailures", "web-1", "203.0.113.7")
	b := sshAlert("SshRootLogin", "web-2", "203.0.113.7")
	c := sshAlert("SshLoginAfterFailures", "web-3", "198.51.100.9")
	// A detection: its address comes from an annotation, and changes
	// between passes while the alert stays the same.
	det := withEntities(map[string]string{"alertname": "outbound_to_rare_port", "agent": "web-3", "source": "security", "severity": "warning"},
		"host=agent, ip=addr, file=path", map[string]string{"addr": "203.0.113.7"})
	if err := tr.Sync(ctx, []Signal{a, b, c, det}, t0, true); err != nil {
		t.Fatal(err)
	}
	det2 := withEntities(det.Labels, "host=agent, ip=addr, file=path", map[string]string{"addr": "192.0.2.44"})
	if err := tr.Sync(ctx, []Signal{a, b, c, det2}, t0.Add(15*time.Second), true); err != nil {
		t.Fatal(err)
	}
	ia, idet := byTitleKey(t, tr, a.Key), byTitleKey(t, tr, det.Key)
	ents, err := tr.Entities(ctx, idet.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []entities.Entity{{Type: entities.IP, Value: "203.0.113.7"}, {Type: entities.IP, Value: "192.0.2.44"}, {Type: entities.Host, Value: "web-3"}}
	if !reflect.DeepEqual(ents, want) {
		t.Errorf("detection's entities: %v", ents)
	}
	rel, err := tr.Related(ctx, ia.ID, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string][]entities.Entity{}
	for _, r := range rel {
		names[r.Incident.Labels["alertname"]+"@"+r.Incident.Agent] = r.Shared
	}
	if len(rel) != 2 || names["SshRootLogin@web-2"] == nil || names["outbound_to_rare_port@web-3"] == nil {
		t.Errorf("related to a: %v", names)
	}
	// web-3's two incidents share the host and nothing else with a.
	rc, _ := tr.Related(ctx, byTitleKey(t, tr, c.Key).ID, t0.Add(time.Minute))
	if len(rc) != 1 || rc[0].Incident.ID != idet.ID || !reflect.DeepEqual(rc[0].Shared, []entities.Entity{{Type: entities.Host, Value: "web-3"}}) {
		t.Errorf("related to c: %+v", rc)
	}

	// Eight days later the same address again: a new incident, too far
	// from the first to be linked to it while that one was short.
	if err := tr.Sync(ctx, nil, t0.Add(10*time.Minute), true); err != nil { // all resolved
		t.Fatal(err)
	}
	later := sshAlert("SshPasswordGuessing", "web-4", "203.0.113.7")
	if err := tr.Sync(ctx, []Signal{later}, t0.Add(8*24*time.Hour), true); err != nil {
		t.Fatal(err)
	}
	rel, _ = tr.Related(ctx, ia.ID, t0.Add(8*24*time.Hour))
	if len(rel) != 2 {
		t.Errorf("an incident 8 days after one that ended within the hour is related: %d", len(rel))
	}
	rl, _ := tr.Related(ctx, byTitleKey(t, tr, later.Key).ID, t0.Add(8*24*time.Hour))
	if len(rl) != 0 {
		t.Errorf("the later one is related to %d", len(rl))
	}
	with, err := tr.WithEntity(ctx, entities.Entity{Type: entities.IP, Value: "203.0.113.7"}, 10)
	if err != nil || len(with) != 4 || with[0].Labels["alertname"] != "SshPasswordGuessing" {
		t.Errorf("with the address: %d %v", len(with), err)
	}
	if _, err := tr.Related(ctx, 999, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown incident: %v", err)
	}

	// Pruning the incidents takes their entities along.
	if err := tr.Prune(ctx, t0.Add(9*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var n int
	tr.db.QueryRow(`SELECT COUNT(*) FROM incident_entities`).Scan(&n)
	if n != 2 { // the open one's ip and host
		t.Errorf("%d entities left after pruning", n)
	}
}

func TestVerdicts(t *testing.T) {
	tr := newTracker(t)
	sig := func(name, agent string) Signal { return sshAlert(name, agent, "203.0.113.7") }
	noisy1, noisy2, noisy3 := sig("SshRootLogin", "web-1"), sig("SshRootLogin", "web-2"), sig("SshRootLogin", "web-3")
	good := sig("SshLoginAfterFailures", "web-1")
	plain := alert(diskFull, false)
	det := alert(detection, false)
	all := []Signal{noisy1, noisy2, noisy3, good, plain, det}
	if err := tr.Sync(ctx, all, t0, true); err != nil {
		t.Fatal(err)
	}
	id := func(s Signal) int64 { return byTitleKey(t, tr, s.Key).ID }

	if err := tr.SetVerdict(ctx, id(plain), VerdictReal, "", "ada", t0); !errors.Is(err, ErrNotSecurity) {
		t.Errorf("verdict on a disk alert: %v", err)
	}
	if err := tr.SetVerdict(ctx, 999, VerdictReal, "", "ada", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("verdict on nothing: %v", err)
	}
	if err := tr.SetVerdict(ctx, id(good), "maybe", "", "ada", t0); err == nil {
		t.Error("an unknown verdict was taken")
	}
	// Given while open is fine; changing it replaces it.
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(tr.SetVerdict(ctx, id(noisy1), VerdictReal, "", "ada", t0.Add(time.Minute)))
	must(tr.SetVerdict(ctx, id(noisy1), VerdictFalseAlarm, "our own backup job", "ada", t0.Add(2*time.Minute)))
	must(tr.SetVerdict(ctx, id(noisy2), VerdictBenign, "planned maintenance", "ada", t0.Add(2*time.Minute)))
	must(tr.SetVerdict(ctx, id(good), VerdictReal, "", "ada", t0.Add(2*time.Minute)))
	must(tr.SetVerdict(ctx, id(det), VerdictFalseAlarm, "", "ada", t0.Add(2*time.Minute)))

	in, events, err := tr.Get(ctx, id(noisy1))
	if err != nil || in.Verdict != VerdictFalseAlarm || in.VerdictNote != "our own backup job" || in.VerdictBy != "ada" || !in.Security {
		t.Errorf("incident: %+v %v", in, err)
	}
	var verdictEvents []string
	for _, e := range events {
		if e.Type == "verdict" {
			verdictEvents = append(verdictEvents, e.Detail)
		}
	}
	if !reflect.DeepEqual(verdictEvents, []string{"ada: real", "ada: false alarm (our own backup job)"}) {
		t.Errorf("history: %v", verdictEvents)
	}

	// All resolve; noisy3 has no verdict and is asked for.
	must(tr.Sync(ctx, nil, t0.Add(10*time.Minute), true))
	need, err := tr.NeedVerdict(ctx, t0, 10)
	if err != nil || len(need) != 1 || need[0].ID != id(noisy3) {
		t.Errorf("need a verdict: %+v %v", need, err)
	}

	rates, err := tr.VerdictRates(ctx, t0.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := []RuleVerdicts{
		{Rule: "ShadowRead", Source: "detection", Judged: 1, False: 1, FalseAlarmRate: 1, NotRealRate: 1},
		{Rule: "SshRootLogin", Source: "rule", Judged: 2, False: 1, Benign: 1, Unjudged: 1, FalseAlarmRate: 0.5, NotRealRate: 1},
		{Rule: "SshLoginAfterFailures", Source: "rule", Judged: 1, Real: 1},
	}
	for i := range rates {
		rates[i].Last = time.Time{}
	}
	if !reflect.DeepEqual(rates, want) {
		t.Errorf("rates:\n got %+v\nwant %+v", rates, want)
	}

	// The verdicts outlive the incidents.
	must(tr.Prune(ctx, t0.Add(time.Hour)))
	rates, _ = tr.VerdictRates(ctx, t0.Add(-time.Hour))
	if len(rates) != 3 || rates[1].Judged != 2 || rates[1].Unjudged != 0 {
		t.Errorf("after pruning the incidents: %+v", rates)
	}
	// A period that starts after they fired counts none.
	if rates, _ := tr.VerdictRates(ctx, t0.Add(time.Hour)); len(rates) != 0 {
		t.Errorf("later period: %+v", rates)
	}
	must(tr.PruneVerdicts(ctx, t0.Add(time.Hour)))
	if rates, _ := tr.VerdictRates(ctx, t0.Add(-time.Hour)); len(rates) != 0 {
		t.Errorf("after pruning the verdicts: %+v", rates)
	}
}
