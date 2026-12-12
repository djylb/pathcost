package route_test

import (
	"slices"
	"testing"

	"github.com/djylb/pathcost/route"
)

func isPinDown(why []string) bool {
	return slices.Equal(why, []string{"pin_down"})
}

func TestPinSpan(t *testing.T) {
	t.Parallel()
	pin := []route.NodeID{4, 2, 3}
	for _, tc := range []struct {
		src, dst route.NodeID
		hops     []route.NodeID
	}{
		{1, 5, []route.NodeID{4, 2, 3, 5}}, {4, 5, []route.NodeID{2, 3, 5}},
		{1, 2, []route.NodeID{4, 2}}, {4, 3, []route.NodeID{2, 3}},
		{2, 3, []route.NodeID{3}}, {3, 2, nil}, {1, 1, nil},
	} {
		d := route.Demand{Src: tc.src, Dst: tc.dst, Pin: pin, PinStrict: true}
		tp := topo(5, d)
		tp.MaxHops = 4
		pt, _ := route.Compute(route.Inputs{Topo: tp, Now: now}, nil, true)
		ps, ok := pt.SetOf(d)
		switch {
		case tc.src == tc.dst:
			if ok {
				t.Fatal("self demand")
			}
		case tc.hops == nil:
			if !ok || len(ps.Paths) != 0 || !isPinDown(ps.Why) {
				t.Fatalf("reverse %+v", ps)
			}
		default:
			requirePinSpan(t, pt, ps, ok, tc.src, tc.hops)
		}
	}
}

// requirePinSpan checks a strict pin that holds: one pinned path over hops,
// priced for every class, with each of its links probed.
func requirePinSpan(t *testing.T, pt *route.PathTable, ps route.PathSet, ok bool, src route.NodeID, hops []route.NodeID) {
	t.Helper()
	if !ok || !ps.PreferFirst || !ps.Pinned || len(ps.Paths) != 1 || !slices.Equal(ps.Paths[0].Hops, hops) {
		t.Fatalf("%d -> %d: %+v", src, hops[len(hops)-1], ps)
	}
	p := ps.Paths[0]
	if len(p.Links) != len(hops) || p.CostUs == 0 || p.BulkCostUs == 0 || p.RtCostUs == 0 {
		t.Fatalf("missing costs %+v", p)
	}
	requireProbed(t, pt, src, hops)
}

func requireProbed(t *testing.T, pt *route.PathTable, src route.NodeID, hops []route.NodeID) {
	t.Helper()
	prev := src
	for _, n := range hops {
		if !slices.Contains(pt.Probe[prev], n) {
			t.Fatalf("missing %d -> %d: %v", prev, n, pt.Probe)
		}
		prev = n
	}
}

func TestPinPolicies(t *testing.T) {
	t.Parallel()
	strict := route.Demand{Src: 1, Dst: 4, Pin: []route.NodeID{3, 2}, PinStrict: true}
	fallback := strict
	fallback.PinStrict = false
	other := strict
	other.Pin = []route.NodeID{2, 3}
	free := route.Demand{Src: 1, Dst: 4}
	tp := topo(4, strict, fallback, other, free, strict)
	tp.MaxHops, tp.Candidates = 3, 2
	links := route.LinkTable{}
	in := route.Inputs{Topo: tp, Links: links, Now: now}
	pt, _ := route.Compute(in, nil, true)
	if _, ok := pt.SetOf(free); ok {
		t.Fatal("unknown edge leaked to ordinary search")
	}
	up(links, 1, 4, 1)
	up(links, 1, 3, 50000)
	up(links, 3, 2, 50000)
	up(links, 2, 4, 50000)
	check := func(down bool) {
		t.Helper()
		pt, _ = route.Compute(in, pt, false)
		requirePolicies(t, pt, strict, fallback, down)
	}
	check(false)
	down(links, 3, 2)
	check(true)
	up(links, 3, 2, 50000)
	check(false)
	in.Offline = map[route.NodeID]bool{3: true}
	check(true)
	in.Offline = nil
	check(false)
}

// requirePolicies checks the strict and fallback pins of TestPinPolicies
// while their pinned path is down or up.
func requirePolicies(t *testing.T, pt *route.PathTable, strict, fallback route.Demand, down bool) {
	t.Helper()
	a, ok := pt.SetOf(strict)
	b, found := pt.SetOf(fallback)
	if !ok || !found || len(pt.BySrc[1]) != 4 || a.Pinned == down || b.Pinned == down || len(b.Paths) == 0 || !slices.Equal(b.Paths[len(b.Paths)-1].Hops, []route.NodeID{4}) {
		t.Fatalf("down=%t %+v", down, pt.BySrc)
	}
	if down {
		requirePolicyDown(t, a, b)
		return
	}
	requirePolicyUp(t, a, b)
}

func requirePolicyDown(t *testing.T, strict, fallback route.PathSet) {
	t.Helper()
	if len(strict.Paths) != 0 || len(fallback.Paths) != 1 || !isPinDown(strict.Why) {
		t.Fatalf("unavailable: %+v %+v", strict, fallback)
	}
}

func requirePolicyUp(t *testing.T, strict, fallback route.PathSet) {
	t.Helper()
	if len(strict.Paths) != 1 || len(fallback.Paths) != 2 || !fallback.PreferFirst || !slices.Equal(fallback.Paths[0].Hops, []route.NodeID{3, 2, 4}) {
		t.Fatalf("available: %+v %+v", strict, fallback)
	}
}

func TestPinUnavailable(t *testing.T) {
	t.Parallel()
	e := route.MakeEdge(2, 3)
	for _, tc := range []struct {
		name  string
		allow []route.NodeID
		setup func(tp *route.Topo, links route.LinkTable)
	}{
		{name: "forbid", setup: func(tp *route.Topo, _ route.LinkTable) {
			tp.Cover[e] = route.Cover{Mode: route.LinkForbid}
		}},
		{name: "quota", setup: func(tp *route.Topo, _ route.LinkTable) {
			tp.Exhausted = map[route.Edge]struct{}{e: {}}
		}},
		{name: "offline", setup: func(tp *route.Topo, _ route.LinkTable) {
			delete(tp.Nodes, 2)
		}},
		{name: "no transit", setup: func(tp *route.Topo, _ route.LinkTable) {
			tp.Nodes[2] = route.Node{ID: 2, Active: true}
		}},
		{name: "allow", allow: []route.NodeID{1, 3}},
		{name: "max hops", setup: func(tp *route.Topo, _ route.LinkTable) {
			tp.MaxHops = 1
		}},
		{name: "loss", setup: func(_ *route.Topo, links route.LinkTable) {
			meas(links, 2, 3, route.LinkMeas{LossPPM: 500000})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := route.Demand{Src: 1, Dst: 3, Pin: []route.NodeID{2}, PinStrict: true, Allow: tc.allow}
			tp := topo(3, d)
			links := route.LinkTable{}
			up(links, 1, 3, 1)
			if tc.setup != nil {
				tc.setup(tp, links)
			}
			pt, _ := route.Compute(route.Inputs{Topo: tp, Links: links, Now: now}, nil, true)
			ps, ok := pt.SetOf(d)
			if !ok || ps.Pinned || len(ps.Paths) != 0 || !isPinDown(ps.Why) {
				t.Fatalf("got %+v", ps)
			}
		})
	}
}

// The ordinary search used after a failed pin must retain Allow.
func TestPinFallbackAllow(t *testing.T) {
	t.Parallel()
	d := route.Demand{Src: 1, Dst: 5, Pin: []route.NodeID{2}, Allow: []route.NodeID{1, 2, 4, 5}}
	tp := topo(5, d)
	links := route.LinkTable{}
	down(links, 1, 2)
	for _, n := range []route.NodeID{3, 4} {
		up(links, 1, n, 1)
		up(links, n, 5, 1)
	}
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: links, Now: now}, nil, true)
	ps, found := pt.SetOf(d)
	if !found || ps.Pinned || len(ps.Paths) != 1 || !slices.Equal(ps.Paths[0].Hops, []route.NodeID{4, 5}) {
		t.Fatalf("fallback escaped allow: %+v", ps)
	}
}
