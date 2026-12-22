package route_test

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/djylb/pathcost/route"
)

func TestViaIdentity(t *testing.T) {
	t.Parallel()
	all := route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{3, 2}, ViaMode: route.ViaAll}
	ordered := all
	ordered.Via = []route.NodeID{2, 3}
	one := ordered
	one.ViaMode = route.ViaAny
	if route.DemandKeyForTest(all) != route.DemandKeyForTest(ordered) || route.DemandKeyForTest(all) == route.DemandKeyForTest(one) {
		t.Fatal("demand keys must distinguish modes and ignore via order")
	}
	a, b := topo(4, all, one, ordered), topo(4, one, all)
	if len(a.Demand) != 2 || !a.Equal(b) || topo(4, all).Equal(topo(4, one)) || !slices.Equal(all.Via, []route.NodeID{3, 2}) {
		t.Fatal("unexpected demand normalization", a.Demand, b.Demand, all)
	}
	checkViaLookup(t, a, b, all)
}

func checkViaLookup(t *testing.T, a, b *route.Topo, all route.Demand) {
	t.Helper()
	a.MaxHops, b.MaxHops = 3, 3
	links := route.LinkTable{}
	for _, e := range []route.Edge{{1, 2}, {1, 3}, {1, 4}, {2, 3}, {2, 4}, {3, 4}} {
		up(links, e.A, e.B, 1000)
	}
	pt, _ := route.Compute(route.Inputs{Topo: a, Links: links, Now: now}, nil, true)
	reordered, _ := route.Compute(route.Inputs{Topo: b, Links: maps.Clone(links), Now: now}, nil, true)
	if !reflect.DeepEqual(pt, reordered) {
		t.Fatal("order changed snapshot")
	}
	ps := requireFirst(t, pt, all, []route.NodeID{2, 3, 4})
	if ps.ViaMode != route.ViaAll || !slices.EqualFunc(hops(ps), [][]route.NodeID{{2, 3, 4}, {3, 2, 4}}, slices.Equal) {
		t.Fatal("all", ps)
	}
	other := ps.Clone()
	slices.Reverse(other.Via)
	if !other.Equal(ps) {
		t.Fatal("via order changed path set equality")
	}
	other.ViaMode = route.ViaAny
	if other.Equal(ps) {
		t.Fatal("path set equality ignored via mode")
	}
	if got, found := pt.Set(1, 4, all.Via); !found || got.ViaMode != route.ViaAny || !slices.Equal(got.Paths[0].Hops, []route.NodeID{2, 4}) {
		t.Fatal("any", got)
	}
}

func TestViaDiagnostics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		via, allow []route.NodeID
		reason     string
	}{
		{[]route.NodeID{3, 2}, nil, "hop limit"},
		{[]route.NodeID{2, 1, 2}, nil, "duplicate"},
		{[]route.NodeID{1, 1}, nil, "duplicate"},
		{[]route.NodeID{9}, nil, "unknown"},
		{[]route.NodeID{2}, []route.NodeID{1, 3, 4}, "excluded"},
		{[]route.NodeID{4}, []route.NodeID{1, 2, 3}, "excluded"},
		{[]route.NodeID{5}, nil, "inactive"},
		{[]route.NodeID{6}, nil, "cannot transit"},
	} {
		d := route.Demand{Src: 1, Dst: 4, ViaMode: route.ViaAll, Via: tc.via, Allow: tc.allow}
		tp := topo(6, d)
		tp.Nodes[5] = route.Node{ID: 5}
		tp.Nodes[6] = route.Node{ID: 6, Active: true}
		in := route.Inputs{Topo: tp, Now: now, Links: route.LinkTable{}}
		up(in.Links, 1, 4, 1)
		var pt *route.PathTable
		for range 2 {
			pt, _ = route.Compute(in, pt, false)
			ps, ok := pt.SetOf(d)
			if !ok || !ps.InvalidVia || len(ps.Paths) != 0 || len(ps.Why) != 1 || !strings.Contains(ps.Why[0], tc.reason) || len(pt.Probe) != 0 {
				t.Fatalf("want %q, got %+v, probes %v", tc.reason, ps, pt.Probe)
			}
		}
	}
}

func TestViaBootstrap(t *testing.T) {
	t.Parallel()
	d := route.Demand{Src: 1, Dst: 5, ViaMode: route.ViaAll, Via: []route.NodeID{5, 3, 4, 1, 2}}
	tp := topo(5, d)
	tp.MaxHops, tp.Candidates = 4, 1
	in := route.Inputs{Topo: tp, Now: now, Links: route.LinkTable{}}
	pt, _ := route.Compute(in, nil, false)
	ps, ok := pt.SetOf(d)
	if !ok || ps.InvalidVia || len(ps.Paths) != 0 || !slices.Equal(ps.Why, []string{"unreachable"}) {
		t.Fatal(ps)
	}
	want := map[route.NodeID][]route.NodeID{1: {2, 3, 4}, 2: {3, 4, 5}, 3: {4, 5}, 4: {5}}
	if !maps.EqualFunc(pt.Probe, want, slices.Equal) {
		t.Fatal("missing bootstrap probes", pt.Probe)
	}
	// Only the third relay can come first. The two interior links
	// were discovered from the lower ID, opposite the path direction.
	for _, e := range []route.Edge{{1, 4}, {3, 4}, {2, 3}, {2, 5}} {
		up(in.Links, e.A, e.B, 1000)
	}
	pt, _ = route.Compute(in, pt, false)
	requireFirst(t, pt, d, []route.NodeID{4, 3, 2, 5})
}

func TestViaPins(t *testing.T) {
	t.Parallel()
	d := route.Demand{Src: 1, Dst: 4, ViaMode: route.ViaAll, Via: []route.NodeID{2, 3}, Pin: []route.NodeID{3, 2}}
	tp := topo(4, d)
	tp.MaxHops = 3
	in := route.Inputs{Topo: tp, Now: now, Links: route.LinkTable{}}
	pt, _ := route.Compute(in, nil, false)
	if ps := requireFirst(t, pt, d, []route.NodeID{3, 2, 4}); !ps.Pinned {
		t.Fatal("unmeasured pin", ps)
	}
	for _, e := range []route.Edge{{1, 4}, {1, 2}, {2, 3}, {3, 4}} {
		up(in.Links, e.A, e.B, 1000)
	}
	pt, _ = route.Compute(in, pt, false)
	if ps, _ := pt.SetOf(d); !slices.EqualFunc(hops(ps), [][]route.NodeID{{3, 2, 4}, {2, 3, 4}}, slices.Equal) {
		t.Fatal("pinned alternatives", ps)
	}
	down(in.Links, 1, 3)
	pt, _ = route.Compute(in, pt, false)
	requireFirst(t, pt, d, []route.NodeID{2, 3, 4})
	d.Pin = []route.NodeID{2}
	tp.Demand = []route.Demand{d}
	pt, _ = route.Compute(in, pt, true)
	if ps := requireFirst(t, pt, d, []route.NodeID{2, 3, 4}); ps.Pinned {
		t.Fatal("pin missed a required relay")
	}
	d.PinStrict = true
	tp.Demand = []route.Demand{d}
	pt, _ = route.Compute(in, pt, true)
	if ps, _ := pt.SetOf(d); !ps.InvalidVia || len(ps.Paths) > 0 || len(pt.Probe) > 0 {
		t.Fatal("incompatible strict pin", ps, pt.Probe)
	}
}

func requireFirst(t *testing.T, pt *route.PathTable, d route.Demand, want []route.NodeID) route.PathSet {
	t.Helper()
	ps, ok := pt.SetOf(d)
	if !ok || len(ps.Paths) == 0 || !slices.Equal(ps.Paths[0].Hops, want) {
		t.Fatalf("demand %+v want %v, got %v (%v)", d, want, hops(ps), ps.Why)
	}
	return ps
}

func TestViaMeasurementChanges(t *testing.T) {
	t.Parallel()
	one := route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{2, 3}, ViaMode: route.ViaAny}
	all := one
	all.ViaMode = route.ViaAll
	tp := topo(4, one, all)
	tp.MaxHops, tp.Candidates = 3, 1
	links := viaLinks()
	in := route.Inputs{Topo: tp, Now: now, Links: links}
	var pt *route.PathTable
	step := func(anyHops, allHops []route.NodeID) {
		t.Helper()
		pt, _ = route.Compute(in, pt, false)
		requireFirst(t, pt, one, anyHops)
		requireFirst(t, pt, all, allHops)
	}
	a, b := []route.NodeID{2, 4}, []route.NodeID{2, 3, 4}
	c, d := []route.NodeID{3, 4}, []route.NodeID{3, 2, 4}
	step(a, b)
	up(links, 1, 2, 100000)
	step(a, b)
	if pt.Recheck != now+route.HoldMSForTest(tp) || pt.PendingCountForTest() != 2 {
		t.Fatal("independent holds", pt.Recheck, pt.PendingCountForTest())
	}
	in.Now = pt.Recheck
	step(c, d)
	down(links, 1, 3)
	step(a, b)
	if pt.PendingCountForTest() != 2 {
		t.Fatal("independent recoveries", pt.PendingCountForTest())
	}
	up(links, 1, 3, 20000)
	down(links, 1, 2)
	step(c, d)
	down(links, 2, 3)
	pt, _ = route.Compute(in, pt, false)
	requireFirst(t, pt, one, c)
	if ps, ok := pt.SetOf(all); !ok || ps.InvalidVia || len(ps.Paths) != 0 || !pt.WaitingForTest(all) || pt.WaitingForTest(one) {
		t.Fatal("lost interior link", pt.BySrc)
	}
	up(links, 2, 3, 20000)
	step(c, d)
}

func viaLinks() route.LinkTable {
	links := route.LinkTable{}
	up(links, 1, 4, 1)
	up(links, 1, 2, 1000)
	up(links, 2, 4, 9000)
	up(links, 1, 3, 20000)
	up(links, 3, 4, 1000)
	up(links, 2, 3, 20000)
	return links
}

func TestViaAnyEligibleRelay(t *testing.T) {
	t.Parallel()
	one := route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{2, 3}, ViaMode: route.ViaAny, Allow: []route.NodeID{1, 3, 4}}
	all := one
	all.ViaMode = route.ViaAll
	tp := topo(4, one, all)
	tp.MaxHops = 3
	pt, _ := route.Compute(route.Inputs{Topo: tp, Now: now, Links: viaLinks()}, nil, false)
	requireFirst(t, pt, one, []route.NodeID{3, 4})
	if ps, ok := pt.SetOf(all); !ok || !ps.InvalidVia || len(ps.Paths) > 0 {
		t.Fatal("excluded relay must prevent ViaAll", ps)
	}
}

func TestViaRecoveryRounds(t *testing.T) {
	t.Parallel()
	d := route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{2, 3}, ViaMode: route.ViaAll}
	tp := topo(4, d)
	tp.MaxHops, tp.Candidates = 3, 1
	in := route.Inputs{Topo: tp, Now: now, Links: viaLinks()}
	pt, _ := route.Compute(in, nil, true)
	initial, fallback := []route.NodeID{2, 3, 4}, []route.NodeID{3, 2, 4}
	requireFirst(t, pt, d, initial)
	down(in.Links, 1, 2)
	pt, _ = route.Compute(in, pt, false)
	requireFirst(t, pt, d, fallback)
	up(in.Links, 1, 2, 1000)
	for round := range tp.Switch.Hold {
		in.Now += tp.ProbeIntervalMS
		for edge, sides := range in.Links {
			sides[0].ProbeAt, sides[0].ProbeRTTus = in.Now, sides[0].RTTus
			in.Links[edge] = sides
		}
		pt, _ = route.Compute(in, pt, false)
		want := fallback
		if round+1 == tp.Switch.Hold {
			want = initial
		}
		if ps := requireFirst(t, pt, d, want); !ps.PreferFirst {
			t.Fatal("recovery preference lost", ps)
		}
	}
}
