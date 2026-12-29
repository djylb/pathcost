package route_test

import (
	"cmp"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/djylb/pathcost"
	"github.com/djylb/pathcost/route"
)

func TestCompletePathPricing(t *testing.T) {
	t.Parallel()

	tp := topo(3, route.Demand{Src: 1, Dst: 3})
	tp.Candidates = 1
	lt := route.LinkTable{}
	up(lt, 1, 3, 25000)
	for _, e := range []route.Edge{{1, 2}, {2, 3}} {
		meas(lt, e.A, e.B, route.LinkMeas{RTTus: 1000, RateOutBps: 1e6})
	}
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, false)
	p := set(t, pt, 1, 3).Paths[0]
	if p.CostUs != 18384 || !slices.Equal(p.Hops, []route.NodeID{2, 3}) {
		t.Fatal(p)
	}
}

func TestVisitedPrefixAndInteriorRecovery(t *testing.T) {
	t.Parallel()

	tp := topo(6, route.Demand{Src: 1, Dst: 6, Via: []route.NodeID{5}})
	tp.MaxHops = 5
	lt := route.LinkTable{}
	for _, e := range []route.Edge{{1, 2}, {2, 4}, {4, 5}, {2, 5}, {2, 6}} {
		up(lt, e.A, e.B, 1000)
	}
	up(lt, 1, 3, 5000)
	in := route.Inputs{Topo: tp, Links: lt, Now: now}
	pt, _ := route.Compute(in, nil, false)
	up(lt, 3, 4, 5000)
	pt, _ = route.Compute(in, pt, false)
	if got := set(t, pt, 1, 6, 5).Paths; len(got) != 1 || !slices.Equal(got[0].Hops, []route.NodeID{3, 4, 5, 2, 6}) {
		t.Fatal(got)
	}
}

func TestSharedTopologyAndDemandIdentity(t *testing.T) {
	t.Parallel()

	a := route.Demand{Src: 1, Dst: 2}
	b := a
	b.Allow = []route.NodeID{}
	for _, ds := range [][]route.Demand{{a, b}, {b, a}} {
		tp := topo(2, ds...)
		tp.Switch = pathcost.Hysteresis{}
		before := *tp
		lt := route.LinkTable{}
		up(lt, 1, 2, 1000)
		if len(tp.Demand) != 2 || route.DemandKeyForTest(a) == route.DemandKeyForTest(b) {
			t.Fatal(tp.Demand)
		}
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, false)
				if _, ok := pt.SetOf(a); !ok {
					t.Error("missing unrestricted path")
				}
				if _, ok := pt.SetOf(b); ok {
					t.Error("empty allow matched")
				}
			})
		}
		wg.Wait()
		if !reflect.DeepEqual(before, *tp) {
			t.Fatal("topology changed")
		}
	}
}

func TestDirectionalUpdatesAndExpiry(t *testing.T) {
	t.Parallel()

	tp := topo(2, route.Demand{Src: 1, Dst: 2})
	tp.ProbeIntervalMS = 1
	edge := route.MakeEdge(1, 2)
	in := route.Inputs{Topo: tp, Now: 20, Links: route.LinkTable{edge: {{At: 5, Up: true, RTTus: 100000}, {At: 20, Up: true, RTTus: 10000, LossPPM: 1000}}}}
	pt, _ := route.Compute(in, nil, false)
	last := set(t, pt, 1, 2).Paths[0]
	in.Now++
	pt, _ = route.Compute(in, pt, false)
	next := set(t, pt, 1, 2).Paths[0]
	if next.CostUs >= last.CostUs {
		t.Fatal("one-sided expiry missed")
	}
	s := in.Links[edge]
	s[1].NoDatagram = true
	in.Links[edge] = s
	pt, _ = route.Compute(in, pt, false)
	p := set(t, pt, 1, 2).Paths[0]
	if p.RtCostUs <= next.RtCostUs || p.CostUs != next.CostUs {
		t.Fatal("carrier change missed")
	}
	s[1].RateInBps = 1000
	in.Links[edge] = s
	pt, _ = route.Compute(in, pt, false)
	if set(t, pt, 1, 2).Paths[0].BulkCostUs <= p.BulkCostUs {
		t.Fatal("directional bandwidth change missed")
	}
}

func TestThirdPathDuringRecovery(t *testing.T) {
	t.Parallel()

	tp := topo(4, route.Demand{Src: 1, Dst: 4})
	tp.ProbeIntervalMS = 1
	lt := route.LinkTable{}
	up(lt, 1, 4, 1_000)
	up(lt, 1, 2, 10_000)
	up(lt, 2, 4, 10_000)
	in := route.Inputs{Topo: tp, Links: lt, Now: now}
	pt, _ := route.Compute(in, nil, false)
	down(lt, 1, 4)
	pt, _ = route.Compute(in, pt, false)
	up(lt, 1, 3, 2_000)
	up(lt, 3, 4, 2_000)
	pt, _ = route.Compute(in, pt, false)
	if pt.Recheck != now+3 {
		t.Fatal(pt.Recheck)
	}
	in.Now = pt.Recheck
	pt, _ = route.Compute(in, pt, false)
	ps := set(t, pt, 1, 4)
	if !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3, 4}) || ps.PreferFirst || pt.PendingCountForTest() != 1 {
		t.Fatal(ps, pt.PendingCountForTest())
	}
}

func TestConstrainedProbePlans(t *testing.T) {
	t.Parallel()

	tp := topo(6, route.Demand{Src: 1, Dst: 6, Allow: []route.NodeID{1, 3, 6}}, route.Demand{Src: 1, Dst: 6, Allow: []route.NodeID{1, 4, 6}}, route.Demand{Src: 5, Dst: 6})
	tp.Nodes[5] = route.Node{ID: 5}
	tp.RelayProbe = 1
	tp.ProbeIntervalMS = 1
	in := route.Inputs{Topo: tp, Now: 1}
	pt, _ := route.Compute(in, nil, false)
	in.Now++
	pt, _ = route.Compute(in, pt, false)
	if !slices.Equal(pt.Probe[1], []route.NodeID{3, 4, 6}) || len(pt.Probe[5]) > 0 {
		t.Fatal(pt.Probe)
	}
}

func TestExactSegmentsAndClone(t *testing.T) {
	t.Parallel()

	tp := topo(2, route.Demand{Src: 1, Dst: 2})
	in := route.Inputs{Topo: tp, Now: now, Links: route.LinkTable{}}
	m := route.LinkMeas{RTTus: ^uint32(0), QueueUs: 1000, LossPPM: 499999}
	meas(in.Links, 1, 2, m)
	pt, _ := route.Compute(in, nil, false)
	ps := set(t, pt, 1, 2)
	cp := ps.Clone()
	cp.Paths[0].Links[0].QueueUs = 0
	if ps.Equal(cp) || ps.Paths[0].Links[0].QueueUs != 1000 {
		t.Fatal("shared links")
	}
	cp.Paths[0].Hops[0] = 9
	if ps.Equal(cp) || ps.Paths[0].Hops[0] != 2 {
		t.Fatal("mutable snapshot")
	}
	raw, _, _ := in.Link(1, 2)
	last := pathcost.Link{RTTus: 1}
	for _, c := range []pathcost.Class{pathcost.Interactive, pathcost.Bulk, pathcost.Realtime} {
		if pathcost.Path(slices.Concat(ps.Paths[0].Links, []pathcost.Link{last}), c) != pathcost.Path([]pathcost.Link{raw, last}, c) {
			t.Fatal(c)
		}
	}
}

func TestCandidateOracle(t *testing.T) {
	t.Parallel()

	// Every permutation prefix of {2,3,4} gives a simple path from 1 to 5.
	tp := topo(5, route.Demand{Src: 1, Dst: 5})
	for _, limit := range []int{2, 4} {
		tp.MaxHops = limit
		in := route.Inputs{Topo: tp, Now: now, Links: oracleMeasurements()}
		order := oracleOrder(in)
		for n := 1; n <= len(order); n++ {
			tp.Candidates = n
			pt, _ := route.Compute(in, nil, false)
			if got := hops(set(t, pt, 1, 5)); !slices.EqualFunc(got, order[:n], slices.Equal) {
				t.Fatalf("limit %d: got %v want %v", n, got, order[:n])
			}
		}
	}
}

func oracleMeasurements() route.LinkTable {
	lt := route.LinkTable{}
	for a := uint32(1); a < 5; a++ {
		for b := a + 1; b <= 5; b++ {
			meas(lt, route.NodeID(a), route.NodeID(b), route.LinkMeas{
				RTTus: 200 * (a + b), RateOutBps: uint64(a*b) * 100000,
				LossPPM: 10 * a * b, NoDatagram: a%2 == 0,
			})
		}
	}
	return lt
}

type oraclePath struct {
	hops  []route.NodeID
	links []pathcost.Link
	edges []route.Edge
}

func oraclePaths(in route.Inputs) []oraclePath {
	var paths []oraclePath
	for _, perm := range [][]route.NodeID{{2, 3, 4}, {2, 4, 3}, {3, 2, 4}, {3, 4, 2}, {4, 2, 3}, {4, 3, 2}} {
		for n := 0; n <= min(len(perm), in.Topo.MaxHops-1); n++ {
			hops := append(slices.Clone(perm[:n]), 5)
			if !slices.ContainsFunc(paths, func(p oraclePath) bool { return slices.Equal(p.hops, hops) }) {
				paths = append(paths, newOraclePath(in, hops))
			}
		}
	}
	return paths
}

func newOraclePath(in route.Inputs, hops []route.NodeID) oraclePath {
	p := oraclePath{hops: hops, links: make([]pathcost.Link, 0, len(hops)), edges: make([]route.Edge, 0, len(hops))}
	src := route.NodeID(1)
	for _, dst := range hops {
		l, _, _ := in.Link(src, dst)
		p.links = append(p.links, l)
		p.edges = append(p.edges, route.MakeEdge(src, dst))
		src = dst
	}
	return p
}

func oracleOrder(in route.Inputs) [][]route.NodeID {
	paths := oraclePaths(in)
	order := make([][]route.NodeID, 0, len(paths))
	used := map[route.Edge]bool{}
	selected := map[int]bool{}
	pick := func(c pathcost.Class, diverse bool) {
		best := -1
		for i, p := range paths {
			if diverse && selected[i] {
				continue
			}
			if best < 0 || compareOraclePaths(p, paths[best], c, used, diverse) < 0 {
				best = i
			}
		}
		if selected[best] {
			return
		}
		order = append(order, paths[best].hops)
		selected[best] = true
		for _, e := range paths[best].edges {
			used[e] = true
		}
	}
	for _, c := range []pathcost.Class{pathcost.Interactive, pathcost.Realtime, pathcost.Bulk} {
		pick(c, false)
	}
	for len(order) < len(paths) {
		pick(pathcost.Interactive, true)
	}
	return order
}

func compareOraclePaths(a, b oraclePath, c pathcost.Class, used map[route.Edge]bool, diverse bool) int {
	if diverse {
		shared := func(p oraclePath) int {
			n := 0
			for _, e := range p.edges {
				if used[e] {
					n++
				}
			}
			return n
		}
		if order := cmp.Compare(shared(a), shared(b)); order != 0 {
			return order
		}
	}
	if order := cmp.Compare(pathcost.Path(a.links, c), pathcost.Path(b.links, c)); order != 0 {
		return order
	}
	if order := cmp.Compare(len(a.hops), len(b.hops)); order != 0 {
		return order
	}
	return slices.Compare(a.hops, b.hops)
}

func TestTimeDomainAndTopologyEquality(t *testing.T) {
	t.Parallel()

	tp := topo(2, route.Demand{Src: 1, Dst: 2})
	tp.ProbeIntervalMS = 1 << 62
	tp.Switch.Hold = 1 << 40
	if route.HoldMSForTest(tp) != 1<<63-1 || tp.KeepaliveMS() != 1<<63-1 {
		t.Fatal("time wrapped")
	}
	in := route.Inputs{Topo: tp, Now: -1, Links: route.LinkTable{}}
	up(in.Links, 1, 2, 1000)
	pt, _ := route.Compute(in, nil, true)
	if len(pt.BySrc) != 0 {
		t.Fatal("future report used")
	}
	tp.ProbeIntervalMS = 1
	if route.HoldMSForTest(tp) != 1<<40 {
		t.Fatal("hold shortened")
	}
	quick := *tp
	quick.ProbeIntervalMS, quick.HoldIntervalMS, quick.Switch.Hold = 60_000, 5_000, 3
	if route.HoldMSForTest(&quick) != 15_000 || quick.KeepaliveMS() != 300_000 {
		t.Fatal("hold period changed more than the hold")
	}
	same := quick
	same.HoldIntervalMS = 0
	if quick.Equal(&same) {
		t.Fatal("hold period ignored")
	}
	other := *tp
	other.Cover = map[route.Edge]route.Cover{{1, 2}: {}}
	tp.Cover = map[route.Edge]route.Cover{{1, 3}: {}}
	if tp.Equal(&other) {
		t.Fatal("zero-valued covers conflated")
	}
	other.Cover = tp.Cover
	other.Nodes = maps.Clone(tp.Nodes)
	n := other.Nodes[1]
	n.Load++
	other.Nodes[1] = n
	if tp.Equal(&other) {
		t.Fatal("load change missed")
	}
}

func TestDemandKeysBelongToSnapshot(t *testing.T) {
	t.Parallel()

	d := route.Demand{Src: 1, Dst: 2, Via: []route.NodeID{2}, Allow: []route.NodeID{1, 2}}
	tp := topo(2, d)
	in := route.Inputs{Topo: tp, Now: now, Links: route.LinkTable{}}
	up(in.Links, 1, 2, 100)
	pt, _ := route.Compute(in, nil, true)
	tp.Demand[0].Via[0] = 3
	tp.Demand[0].Allow[1] = 3
	if _, ok := pt.SetOf(route.Demand{Src: 1, Dst: 2, Via: []route.NodeID{2}, Allow: []route.NodeID{1, 2}}); !ok {
		t.Fatal("snapshot key changed")
	}
	next, dirty := route.Compute(in, pt, true)
	ps, found := next.SetOf(tp.Demand[0])
	if _, ok := dirty[1]; !ok || !found || !ps.InvalidVia || len(ps.Paths) != 0 || len(next.BySrc[1]) != 1 {
		t.Fatalf("source change missed: %+v", next.BySrc[1])
	}
}

func TestDefaultIntervalQueries(t *testing.T) {
	t.Parallel()

	tp := topo(2, route.Demand{Src: 1, Dst: 2})
	tp.ProbeIntervalMS = 0
	in := route.Inputs{Topo: tp, Now: now + 1, Links: route.LinkTable{}}
	up(in.Links, 1, 2, 100)
	pt, _ := route.Compute(in, nil, true)
	ps := set(t, pt, 1, 2)
	l, u, k := in.Link(1, 2)
	c, eu, ek := route.EdgeCost(in, route.MakeEdge(1, 2))
	if !u || !k || !eu || !ek || c != ps.Paths[0].CostUs || l != ps.Paths[0].Links[0] || tp.KeepaliveMS() != 5*route.DefaultProbeIntervalMS || tp.ProbeIntervalMS != 0 {
		t.Fatal("inconsistent default interval")
	}
}
