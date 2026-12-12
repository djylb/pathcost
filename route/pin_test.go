package route_test

import (
	"slices"
	"testing"

	"github.com/djylb/pathcost/route"
)

func TestPinSpan(t *testing.T) {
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
		if tc.src == tc.dst {
			if ok {
				t.Fatal("self demand")
			}
			continue
		}
		if tc.hops == nil {
			if !ok || len(ps.Paths) != 0 || !slices.Equal(ps.Why, []string{"pin_down"}) {
				t.Fatalf("reverse %+v", ps)
			}
			continue
		}
		if !ok || !ps.PreferFirst || !ps.Pinned || len(ps.Paths) != 1 || !slices.Equal(ps.Paths[0].Hops, tc.hops) {
			t.Fatalf("%d -> %d: %+v", tc.src, tc.dst, ps)
		}
		p := ps.Paths[0]
		if len(p.Links) != len(tc.hops) || p.CostUs == 0 || p.BulkCostUs == 0 || p.RtCostUs == 0 {
			t.Fatalf("missing costs %+v", p)
		}
		prev := tc.src
		for _, n := range tc.hops {
			if !slices.Contains(pt.Probe[prev], n) {
				t.Fatalf("missing %d -> %d: %v", prev, n, pt.Probe)
			}
			prev = n
		}
	}
}

func TestPinPolicies(t *testing.T) {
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
		a, ok := pt.SetOf(strict)
		b, found := pt.SetOf(fallback)
		if !ok || !found || len(pt.BySrc[1]) != 4 || a.Pinned == down || b.Pinned == down || len(b.Paths) == 0 || !slices.Equal(b.Paths[len(b.Paths)-1].Hops, []route.NodeID{4}) {
			t.Fatalf("down=%t %+v", down, pt.BySrc)
		}
		if down {
			if len(a.Paths) != 0 || len(b.Paths) != 1 || !slices.Equal(a.Why, []string{"pin_down"}) {
				t.Fatalf("unavailable: %+v %+v", a, b)
			}
		} else if len(a.Paths) != 1 || len(b.Paths) != 2 || !b.PreferFirst || !slices.Equal(b.Paths[0].Hops, []route.NodeID{3, 2, 4}) {
			t.Fatalf("available: %+v %+v", a, b)
		}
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

func TestPinUnavailable(t *testing.T) {
	for _, tc := range []string{"forbid", "quota", "offline", "no transit", "allow", "max hops", "loss"} {
		t.Run(tc, func(t *testing.T) {
			d := route.Demand{Src: 1, Dst: 3, Pin: []route.NodeID{2}, PinStrict: true}
			if tc == "allow" {
				d.Allow = []route.NodeID{1, 3}
			}
			tp := topo(3, d)
			links := route.LinkTable{}
			up(links, 1, 3, 1)
			e := route.MakeEdge(2, 3)
			switch tc {
			case "forbid":
				tp.Cover[e] = route.Cover{Mode: route.LinkForbid}
			case "quota":
				tp.Exhausted = map[route.Edge]struct{}{e: {}}
			case "offline":
				delete(tp.Nodes, 2)
			case "no transit":
				tp.Nodes[2] = route.Node{ID: 2, Active: true}
			case "max hops":
				tp.MaxHops = 1
			case "loss":
				meas(links, 2, 3, route.LinkMeas{LossPPM: 500000})
			}
			pt, _ := route.Compute(route.Inputs{Topo: tp, Links: links, Now: now}, nil, true)
			ps, ok := pt.SetOf(d)
			if !ok || ps.Pinned || len(ps.Paths) != 0 || !slices.Equal(ps.Why, []string{"pin_down"}) {
				t.Fatalf("got %+v", ps)
			}
		})
	}
}

// The ordinary search used after a failed pin must retain Allow.
func TestPinFallbackAllow(t *testing.T) {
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
