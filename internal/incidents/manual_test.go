package incidents

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestManualIncidents(t *testing.T) {
	db, err := sql.Open("sqlite", t.TempDir()+"/i.db")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now()
	id, err := tr.Declare(ctx, "Checkout is slow for some customers", "warning", "ada", now)
	if err != nil {
		t.Fatal(err)
	}
	// No signal keeps it open, and the resolve pass leaves it alone.
	if err := tr.Sync(ctx, nil, now.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	in, _, err := tr.Get(ctx, id)
	if err != nil || in.State != StateOpen || in.Kind != KindManual || in.Owner != "ada" || in.Resource == "" {
		t.Fatalf("after a sync: %+v %v", in, err)
	}
	tr.SetOwner(ctx, id, "vera", "ada", now)
	tr.SetSeverity(ctx, id, "critical", "vera", now)
	tr.Note(ctx, id, "rolled back the last deploy", "vera", now)
	if err := tr.ResolveManual(ctx, id, "vera", "fixed by the rollback", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	in, events, _ := tr.Get(ctx, id)
	types := ""
	for _, e := range events {
		types += e.Type + " "
	}
	if in.State != StateResolved || in.Owner != "vera" || in.Severity != "critical" ||
		types != "declared owner severity note resolved " {
		t.Errorf("after the work: %+v, events %q", in, types)
	}
	if err := tr.ResolveManual(ctx, id, "vera", "", now); err != ErrNotFound {
		t.Errorf("resolving twice: %v", err)
	}

	// An alert's incident is not resolved by hand: its signal decides.
	sig := Signal{Key: "alert|host:a|X|1", Kind: KindAlert, Resource: "host:a", Title: "x", Since: now}
	tr.Sync(ctx, []Signal{sig}, now, true)
	al, _ := tr.ByKey(ctx, sig.Key)
	if err := tr.ResolveManual(ctx, al.ID, "vera", "", now); err != ErrNotFound {
		t.Errorf("resolving an alert's incident by hand: %v", err)
	}
}

func TestStats(t *testing.T) {
	db, _ := sql.Open("sqlite", t.TempDir()+"/i.db")
	tr, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, t0 := context.Background(), time.Now().Add(-48*time.Hour)
	sig := func(name, svc, sev string) Signal {
		l := map[string]string{"alertname": name, "service": svc, "severity": sev}
		return Signal{Key: "alert|" + name + "|" + svc, Kind: KindAlert, Resource: "service:" + svc, Severity: sev, Title: name, Labels: l, Since: t0}
	}
	a, b := sig("Errors", "shop-api", "critical"), sig("Slow", "shop-web", "warning")
	tr.Sync(ctx, []Signal{a, b}, t0, true)
	ia, _ := tr.ByKey(ctx, a.Key)
	tr.Acknowledge(ctx, ia.ID, "ada", "", t0.Add(4*time.Minute))
	tr.Sync(ctx, []Signal{b}, t0.Add(30*time.Minute), true) // a resolved after 30 min
	tr.Declare(ctx, "Payments", "critical", "ada", t0.Add(time.Hour))

	st, err := tr.StatsSince(ctx, t0.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 3 || st.BySeverity["critical"] != 2 || st.ByService["shop-api"] != 1 || st.ByService["shop-web"] != 1 ||
		st.Acked != 1 || st.AckMedian != 240 || st.Resolved != 1 || st.ResolveMed != 1800 || st.Open != 2 || st.Declared != 1 {
		t.Errorf("stats: %+v", st)
	}
	if q := quantile([]float64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}, 0.9); q != 90 {
		t.Errorf("p90 of 10..100: %v", q)
	}
}
