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
