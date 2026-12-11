package server

import (
	"math"
	"strconv"
	"testing"
)

func apdexNear(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// The agent's bounds with cumulative counts: 10 requests at most 0.1 s,
// 40 at most 0.25 s, 60 at most 0.5 s, 80 at most 1 s, 90 at most 2.5 s,
// 100 in all.
func shopBuckets() []histBucket {
	return []histBucket{{0.1, 10}, {0.25, 40}, {0.5, 60}, {1, 80}, {2.5, 90}, {5, 95}, {30, 100}, {math.Inf(1), 100}}
}

func TestCountBelow(t *testing.T) {
	bs := shopBuckets()
	for _, c := range []struct {
		x     float64
		want  float64
		exact bool
	}{
		{0.25, 40, true},
		{1, 80, true},
		{2, 80 + 10*(1.0/1.5), false}, // between 1 and 2.5: two thirds of the way
		{0.05, 5, false},              // below the first bound: from 0
		{40, 100, false},              // past the last finite bound
	} {
		got, exact := countBelow(bs, c.x)
		if !apdexNear(got, c.want) || exact != c.exact {
			t.Errorf("countBelow(%v) = %v %v, want %v %v", c.x, got, exact, c.want, c.exact)
		}
	}
}

func TestApdexOf(t *testing.T) {
	// T = 250 ms: both T and 4T are bounds. 40 satisfied, 40 tolerating,
	// 20 ok but slow plus 20 failed frustrated out of 120.
	c := apdexOf(shopBuckets(), 120, 0.25)
	if c.Interpolated || !apdexNear(c.Satisfied, 40) || !apdexNear(c.Tolerating, 40) || !apdexNear(c.Frustrated, 40) || !apdexNear(*c.Score, 60.0/120) || c.Band != "poor" {
		t.Errorf("T=250ms: %+v score %v", c, *c.Score)
	}
	// T = 500 ms: 4T = 2 s lies between bounds.
	c = apdexOf(shopBuckets(), 100, 0.5)
	if !c.Interpolated || !apdexNear(c.Satisfied, 60) || !apdexNear(c.Tolerating, 80+10.0/1.5-60) {
		t.Errorf("T=500ms: %+v", c)
	}
	if c := apdexOf(nil, 0, 0.5); c.Score != nil || c.Band != "" {
		t.Errorf("no requests: %+v", c)
	}
	// Every request failed: no ok buckets at all.
	if c := apdexOf(nil, 10, 0.5); *c.Score != 0 || c.Frustrated != 10 || c.Band != "unacceptable" {
		t.Errorf("all failed: %+v", c)
	}
	for score, band := range map[float64]string{0.94: "excellent", 0.93: "good", 0.85: "good", 0.7: "fair", 0.5: "poor", 0.49: "unacceptable"} {
		if apdexBand(score) != band {
			t.Errorf("band of %v: %s, want %s", score, apdexBand(score), band)
		}
	}
}

func TestApdexBuild(t *testing.T) {
	ep := func(name string) map[string]string {
		return map[string]string{"service": "shop-api", "span_name": name, "kind": "server"}
	}
	var bl []map[string]string
	var bv []float64
	// GET /items: 1000 fast requests (all under 100 ms). POST /checkout:
	// 100 requests, all between 1 and 2.5 s.
	for _, b := range shopBuckets() {
		l := ep("GET /items")
		l["le"] = strconv.FormatFloat(b.le, 'g', -1, 64)
		bl, bv = append(bl, l), append(bv, 1000)
		l = ep("POST /checkout")
		l["le"] = strconv.FormatFloat(b.le, 'g', -1, 64)
		n := 0.0
		if b.le >= 2.5 {
			n = 100
		}
		bl, bv = append(bl, l), append(bv, n)
	}
	tl := []map[string]string{ep("GET /items"), ep("POST /checkout")}
	tv := []float64{1000, 110} // ten failed checkouts
	el, ev := []map[string]string{ep("POST /checkout")}, []float64{10}
	sl, sv := []map[string]string{ep("GET /items"), ep("POST /checkout")}, []float64{50, 200}
	tOf := func(string) (int, bool) { return 500, true }
	res := apdexBuild(apdexResult{Services: map[string]apdexService{}}, "shop-api", 100, tOf, bl, bv, tl, tv, el, ev, sl, sv)
	svc := res.Services["shop-api"]
	if len(svc.Endpoints) != 2 || svc.TMs != 500 || !svc.Default {
		t.Fatalf("%+v", svc)
	}
	top, next := svc.Endpoints[0], svc.Endpoints[1]
	// Checkout is a tenth of the requests but 80% of the time.
	if top.Name != "POST /checkout" || !apdexNear(top.Impact, 0.8) || !apdexNear(next.Impact, 0.2) || !apdexNear(top.Rate, 1.1) || top.Errors != 10 {
		t.Errorf("order and impact: %+v / %+v", top, next)
	}
	if !apdexNear(*next.Score, 1) || next.Band != "excellent" {
		t.Errorf("items: %+v", next)
	}
	// Checkout: 0 satisfied; under 2 s two thirds of the 100 ok (1..2.5 s
	// spread evenly), the rest and the 10 failed frustrated.
	if want := (100.0 * (1.0 / 1.5) / 2) / 110; !apdexNear(*top.Score, want) || !top.Interpolated {
		t.Errorf("checkout: %v, want %v", *top.Score, want)
	}
	if want := (1000 + 100*(1.0/1.5)/2) / 1110; !apdexNear(*svc.Score, want) || !apdexNear(svc.Requests, 1110) {
		t.Errorf("service: %v, want %v", *svc.Score, want)
	}

	// All services: no endpoints, each service its own T.
	tOf = func(s string) (int, bool) { return 2500, false }
	all := apdexBuild(apdexResult{Services: map[string]apdexService{}}, "", 100, tOf, bl, bv, tl, tv, nil, nil, nil, nil)
	if s := all.Services["shop-api"]; s.Endpoints != nil || s.TMs != 2500 || s.Default || !apdexNear(*s.Score, 1100.0/1110) || !s.Interpolated { // 10 s is no bound in these buckets
		t.Errorf("all services: %+v", s)
	}
}
