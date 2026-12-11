package server

import (
	"math"
	"testing"
	"time"
)

func TestTwoProportionZ(t *testing.T) {
	// 1% of 1000 against 5% of 1000: clearly different.
	if z := twoProportionZ(0.01, 1000, 0.05, 1000); z < 4 || z > 6 {
		t.Errorf("1%% vs 5%% of 1000: z = %v", z)
	}
	// 0 of 30 against 1 of 30: chance.
	if z := twoProportionZ(0, 30, 1.0/30, 30); math.Abs(z) >= 2 {
		t.Errorf("0 vs 1 of 30: z = %v", z)
	}
	if z := twoProportionZ(0, 100, 0, 100); z != 0 {
		t.Errorf("no failures on either side: %v", z)
	}
	if z := twoProportionZ(0.1, 0, 0.2, 10); z != 0 {
		t.Errorf("an empty side: %v", z)
	}
}

func TestJudgeRelease(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	side := func(n, errPct, p50, p95 float64) *releaseSide {
		return &releaseSide{Requests: n, ErrorPct: errPct, P50: f(p50), P95: f(p95)}
	}
	cases := []struct {
		name          string
		a, b          *releaseSide
		verdict, errs string
	}{
		{"same", side(1000, 1, 0.02, 0.1), side(1000, 1.2, 0.021, 0.11), verdictSame, verdictSame},
		{"failing more", side(1000, 1, 0.02, 0.1), side(1000, 6, 0.02, 0.1), verdictWorse, verdictWorse},
		// 0 of 40 against 1 of 40 is 2.5 points and "twice", but chance.
		{"one failure is noise", side(40, 0, 0.02, 0.1), side(40, 2.5, 0.02, 0.1), verdictSame, verdictSame},
		{"slower median", side(1000, 0, 0.02, 0.1), side(1000, 0, 0.08, 0.12), verdictWorse, verdictSame},
		{"slower by too little", side(1000, 0, 0.002, 0.004), side(1000, 0, 0.006, 0.009), verdictSame, verdictSame},
		{"faster", side(1000, 0, 0.2, 0.9), side(1000, 0, 0.05, 0.3), verdictBetter, verdictSame},
		{"faster but failing", side(1000, 0, 0.2, 0.9), side(1000, 8, 0.05, 0.3), verdictMixed, verdictWorse},
		{"too few", side(10, 0, 0.02, 0.1), side(1000, 50, 1, 2), verdictNoData, ""},
		{"new", nil, side(100, 0, 0.02, 0.1), "new", ""},
		{"gone", side(100, 0, 0.02, 0.1), nil, "gone", ""},
	}
	for _, tc := range cases {
		r := releaseRow{A: tc.a, B: tc.b}
		judgeRelease(&r)
		if r.Verdict != tc.verdict || r.Errors != tc.errs {
			t.Errorf("%s: %s (errors %q, why %q), want %s (errors %q)", tc.name, r.Verdict, r.Errors, r.Why, tc.verdict, tc.errs)
		}
		if r.Enough != (tc.verdict != verdictNoData && tc.verdict != "new" && tc.verdict != "gone") {
			t.Errorf("%s: enough = %v", tc.name, r.Enough)
		}
	}
}

func TestSortVersions(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	vs := []releaseVersion{
		{Version: "1.10.0", FirstSeen: t0.Add(2 * time.Hour), LastSeen: t0.Add(5 * time.Hour)},
		{Version: "1.9.0", FirstSeen: t0.Add(time.Hour), LastSeen: t0.Add(5 * time.Hour)},
		{Version: "2.0.0-rc1", FirstSeen: t0, LastSeen: t0.Add(30 * time.Minute)},
		{Version: "1.8.0", FirstSeen: t0, LastSeen: t0.Add(2 * time.Hour)},
	}
	sortVersions(vs)
	got := []string{}
	for _, v := range vs {
		got = append(got, v.Version)
	}
	// By first seen, not by name: 1.10.0 came after 1.9.0. Two already
	// running when the window started: the one that stopped first is older.
	want := []string{"2.0.0-rc1", "1.8.0", "1.9.0", "1.10.0"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
}
