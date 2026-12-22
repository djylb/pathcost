package route_test

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/djylb/pathcost"
	"github.com/djylb/pathcost/route"
)

const now = 1_000_000

// topo creates n active transit nodes with IDs from 1 to n and the demands ds.
func topo(n int, ds ...route.Demand) *route.Topo {
	t := route.Topo{Nodes: map[route.NodeID]route.Node{}, Cover: map[route.Edge]route.Cover{}, Demand: route.SortDemand(ds)}
	for i := route.NodeID(1); i <= route.NodeID(n); i++ {
		t.Nodes[i] = route.Node{ID: i, Active: true, Transit: true}
	}
	return new(t.Norm())
}

func TestTopoNormReturnsCopy(t *testing.T) {
	t.Parallel()

	input := route.Topo{MaxHops: -1, Candidates: 2, Switch: pathcost.Hysteresis{GainPct: 101}}
	before := input
	got := input.Norm()
	if !input.Equal(&before) {
		t.Fatal("Norm changed its receiver")
	}
	if got.MaxHops != route.DefaultMaxHops || got.Candidates != 2 || got.RelayProbe != route.DefaultRelayProbe ||
		got.ProbeIntervalMS != route.DefaultProbeIntervalMS || got.Switch != before.Switch.Norm() {
		t.Fatalf("unexpected normalized settings: %+v", got)
	}
}

func TestEdgeEndpoints(t *testing.T) {
	t.Parallel()

	e := route.MakeEdge(2, 1)
	if e.Side(1) != 0 || e.Side(2) != 1 || e.Other(1) != 2 || e.Other(2) != 1 {
		t.Fatalf("unexpected endpoint order: %v", e)
	}
	t.Run("Side", func(t *testing.T) {
		t.Parallel()

		defer func() {
			if recover() == nil {
				t.Error("Side accepted a non-endpoint")
			}
		}()
		e.Side(3)
	})
	t.Run("Other", func(t *testing.T) {
		t.Parallel()

		defer func() {
			if recover() == nil {
				t.Error("Other accepted a non-endpoint")
			}
		}()
		e.Other(3)
	})
}

func TestPathTableEdge(t *testing.T) {
	t.Parallel()

	active, stale, absent := route.MakeEdge(1, 2), route.MakeEdge(1, 3), route.MakeEdge(2, 3)
	lt := route.LinkTable{stale: {}}
	up(lt, 1, 2, 2000)
	in := route.Inputs{Topo: topo(3), Links: lt, Now: now}
	pt, _ := route.Compute(in, nil, true)

	state, ok := pt.Edge(active)
	cost, usable, known := route.EdgeCost(in, active)
	if !ok || !known || !usable || !state.Usable || !state.Available || state.Cost != cost ||
		state.Directions[active.Side(1)].RTTus != 2000 {
		t.Fatalf("unexpected edge state: %+v, present=%t", state, ok)
	}
	original := state
	state.Directions[active.Side(1)].RTTus++
	if got, _ := pt.Edge(active); got != original {
		t.Fatalf("editing returned state changed the snapshot: %+v", got)
	}
	assertMissingEdges(t, pt, active, stale, absent)
}

func assertMissingEdges(t *testing.T, pt *route.PathTable, active, stale, absent route.Edge) {
	t.Helper()
	if got, ok := pt.Edge(stale); !ok || got != (route.EdgeState{}) {
		t.Fatalf("stale edge: %+v, present=%t", got, ok)
	}
	if got, ok := pt.Edge(absent); ok || got != (route.EdgeState{}) {
		t.Fatalf("absent edge: %+v, present=%t", got, ok)
	}
	if got, ok := (*route.PathTable)(nil).Edge(active); ok || got != (route.EdgeState{}) {
		t.Fatalf("nil table: %+v, present=%t", got, ok)
	}
}

// Up reports a and b up with rtt (µs) from a's side.
func up(lt route.LinkTable, a, b route.NodeID, rtt uint32) {
	e := route.MakeEdge(a, b)
	s := lt[e]
	s[e.Side(a)] = route.LinkMeas{Up: true, RTTus: rtt, At: now}
	lt[e] = s
}

func down(lt route.LinkTable, a, b route.NodeID) {
	e := route.MakeEdge(a, b)
	s := lt[e]
	s[e.Side(a)] = route.LinkMeas{Up: false, At: now}
	lt[e] = s
}

func hops(ps route.PathSet) [][]route.NodeID {
	if len(ps.Paths) == 0 {
		return nil
	}
	out := make([][]route.NodeID, 0, len(ps.Paths))
	for _, p := range ps.Paths {
		out = append(out, p.Hops)
	}
	return out
}

func set(t *testing.T, pt *route.PathTable, src, dst route.NodeID, via ...route.NodeID) route.PathSet {
	t.Helper()
	ps, _ := pt.Set(src, dst, via)
	return ps
}

// Triangle, a–c down: the candidate is over b; a–c back up takes
// the first place again.
func TestTriangle(t *testing.T) {
	t.Parallel()

	tp := topo(3, route.Demand{Src: 1, Dst: 3})
	lt := route.LinkTable{}
	up(lt, 1, 2, 1000)
	up(lt, 2, 3, 1000)
	down(lt, 1, 3)
	pt, dirty := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if got := hops(set(t, pt, 1, 3)); !slices.EqualFunc(got, [][]route.NodeID{{2, 3}}, slices.Equal) {
		t.Fatalf("paths %v", got)
	}
	if _, ok := dirty[1]; !ok {
		t.Fatalf("dirty %v", dirty)
	}
	up(lt, 1, 3, 5000)
	pt2, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: map[route.Edge]struct{}{route.MakeEdge(1, 3): {}}}, pt, false)
	got := hops(set(t, pt2, 1, 3))
	if !slices.EqualFunc(got, [][]route.NodeID{{2, 3}, {3}}, slices.Equal) {
		t.Fatalf("direct 5 ms vs relay 2 ms: %v", got)
	}
	up(lt, 1, 3, 500)
	pt3, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: map[route.Edge]struct{}{route.MakeEdge(1, 3): {}}}, pt2, false)
	if got := hops(set(t, pt3, 1, 3)); !slices.EqualFunc(got, [][]route.NodeID{{2, 3}, {3}}, slices.Equal) || pt3.Recheck == 0 {
		t.Fatalf("direct 0.5 ms before the hold: %v (recheck %d)", got, pt3.Recheck)
	}
	pt3, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: pt3.Recheck}, pt3, false)
	if got := hops(set(t, pt3, 1, 3)); !slices.EqualFunc(got, [][]route.NodeID{{3}, {2, 3}}, slices.Equal) {
		t.Fatalf("direct 0.5 ms after the hold: %v", got)
	}
	if pt3.Gen <= pt2.Gen || pt2.Gen <= pt.Gen {
		t.Fatalf("gens %d %d %d", pt.Gen, pt2.Gen, pt3.Gen)
	}
}

// Two equal shortest paths sharing a bottleneck vs a disjoint longer
// one: the second candidate is the disjoint one.
func TestDiversity(t *testing.T) {
	t.Parallel()

	tp := topo(5, route.Demand{Src: 1, Dst: 5})
	tp.MaxHops = 3
	lt := route.LinkTable{}
	up(lt, 1, 2, 100) // bottleneck 1–2
	up(lt, 2, 3, 100)
	up(lt, 2, 4, 100)
	up(lt, 3, 5, 100)
	up(lt, 4, 5, 100)
	up(lt, 1, 5, 1000) // disjoint, longer
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	got := set(t, pt, 1, 5)
	if len(got.Paths) < 2 || !slices.Equal(got.Paths[0].Hops, []route.NodeID{2, 3, 5}) || !slices.Equal(got.Paths[1].Hops, []route.NodeID{5}) {
		t.Fatalf("paths %v why %v", hops(got), got.Why)
	}
}

// Max_hops bounds the paths; non-transit nodes are never middle
// hops but are endpoints.
func TestHopsAndTransit(t *testing.T) {
	t.Parallel()

	tp := topo(4, route.Demand{Src: 1, Dst: 4}, route.Demand{Src: 1, Dst: 2})
	lt := route.LinkTable{}
	up(lt, 1, 2, 10)
	up(lt, 2, 3, 10)
	up(lt, 3, 4, 10)
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if ps := set(t, pt, 1, 4); len(ps.Paths) != 0 {
		t.Fatalf("3 hops with H=2: %v", hops(ps))
	}
	up(lt, 2, 4, 10)
	n := tp.Nodes[2]
	n.Transit = false
	tp.Nodes[2] = n
	pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if ps := set(t, pt, 1, 4); len(ps.Paths) != 0 {
		t.Fatalf("non-transit middle hop: %v", hops(ps))
	}
	if ps := set(t, pt, 1, 2); !slices.EqualFunc(hops(ps), [][]route.NodeID{{2}}, slices.Equal) {
		t.Fatalf("non-transit endpoint: %v", hops(ps))
	}
}

// Via: the shortest over any via node; the source in via is
// enough; via without transit nodes has no path (never direct).
func TestVia(t *testing.T) {
	t.Parallel()

	tp := topo(4, route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{2, 3}}, route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{1}})
	lt := route.LinkTable{}
	up(lt, 1, 4, 1_000)
	up(lt, 1, 2, 10_000)
	up(lt, 2, 4, 10_000)
	up(lt, 1, 3, 5_000)
	up(lt, 3, 4, 5_000)
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if ps := set(t, pt, 1, 4, 2, 3); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3, 4}) || slices.ContainsFunc(ps.Paths, func(p route.Path) bool { return len(p.Hops) == 1 }) {
		t.Fatalf("via {2,3}: %v", hops(ps))
	}
	if ps := set(t, pt, 1, 4, 1); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{4}) {
		t.Fatalf("via {src}: %v", hops(ps))
	}
	for _, id := range []route.NodeID{2, 3} {
		n := tp.Nodes[id]
		n.Transit = false
		tp.Nodes[id] = n
	}
	pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if ps, ok := pt.Set(1, 4, []route.NodeID{2, 3}); !ok || !ps.InvalidVia || len(ps.Paths) != 0 {
		t.Fatalf("via without transit nodes: %+v", ps)
	}
}

// Cost rules.
func TestEdgeCost(t *testing.T) {
	t.Parallel()

	tp := topo(2)
	e := route.MakeEdge(1, 2)
	in := route.Inputs{Topo: tp, Links: route.LinkTable{}, Now: now}
	if _, _, known := route.EdgeCost(in, e); known {
		t.Fatal("no report is known")
	}
	in.Links[e] = [2]route.LinkMeas{{Up: true, RTTus: 1_000, At: now}, {Up: true, RTTus: 3_000, At: now - 1}}
	if c, ok, _ := route.EdgeCost(in, e); !ok || c != 3_000 {
		t.Fatalf("larger side: %d %v", c, ok)
	}
	tp.Cover[e] = route.Cover{BiasUs: 7}
	if c, ok, _ := route.EdgeCost(in, e); !ok || c != 3_007 {
		t.Fatalf("cover bias adds to the measurement: %d %v", c, ok)
	}
	in.Links[e] = [2]route.LinkMeas{{Up: false, At: now}, {Up: true, RTTus: 3_000, At: now - 1}}
	if _, ok, _ := route.EdgeCost(in, e); ok {
		t.Fatal("the fresher side is down; a bias does not lift it")
	}
	tp.Cover[e] = route.Cover{}
	in.Links[e] = [2]route.LinkMeas{{Up: true, RTTus: 100, LossPPM: 500_000, At: now}}
	if _, ok, _ := route.EdgeCost(in, e); ok {
		t.Fatal("50 % loss is down")
	}
	in.Links[e] = [2]route.LinkMeas{{Up: true, RTTus: 100, At: now - 3*tp.KeepaliveMS() - 1}}
	if _, _, known := route.EdgeCost(in, e); known {
		t.Fatal("stale report is known")
	}
}

// sample gives the fixtures a repeatable sequence of bounded values.
func sample(r *rand.ChaCha8, n int) uint32 {
	if n <= 0 {
		panic("sample requires a positive bound")
	}
	return uint32((r.Uint64() % uint64(n)) & math.MaxUint32)
}

// Determinism over map orders.
func TestDeterministic(t *testing.T) {
	t.Parallel()

	var ds []route.Demand
	for s := route.NodeID(1); s <= 8; s++ {
		for d := route.NodeID(1); d <= 8; d++ {
			if s != d {
				ds = append(ds, route.Demand{Src: s, Dst: d})
			}
		}
	}
	tp := topo(8, ds...)
	lt := route.LinkTable{}
	r := rand.NewChaCha8([32]byte{1, 2})
	for a := route.NodeID(1); a <= 8; a++ {
		for b := a + 1; b <= 8; b++ {
			up(lt, a, b, 100+sample(r, 5)*100) // many ties
		}
	}
	for range 20 {
		lt2 := route.LinkTable{}
		maps.Copy(lt2, lt)
		pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt2, Now: now}, nil, true)

		p0, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)

		if fmt.Sprint(pt.BySrc, pt.Probe) != fmt.Sprint(p0.BySrc, p0.Probe) {
			t.Fatal("non-deterministic")
		}
	}
}

// Small cost changes refresh published links. A new first path must
// sustain the configured gain for the full hold.
func TestHysteresis(t *testing.T) {
	t.Parallel()

	tp := topo(3, route.Demand{Src: 1, Dst: 3})
	lt := route.LinkTable{}
	up(lt, 1, 3, 10_000)
	up(lt, 1, 2, 5_000)
	up(lt, 2, 3, 6_000)
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if !slices.Equal(set(t, pt, 1, 3).Paths[0].Hops, []route.NodeID{3}) {
		t.Fatalf("%v", hops(set(t, pt, 1, 3)))
	}
	ch := map[route.Edge]struct{}{route.MakeEdge(1, 3): {}}
	up(lt, 1, 3, 10_900) // jitter within the 10 ms bucket
	// The raw round trip is republished; the costs and order stay.
	if same, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: ch}, pt, false); !slices.EqualFunc(set(t, same, 1, 3).Paths, set(t, pt, 1, 3).Paths, func(a, b route.Path) bool {
		return slices.Equal(a.Hops, b.Hops) && a.CostUs == b.CostUs && a.BulkCostUs == b.BulkCostUs && a.RtCostUs == b.RtCostUs
	}) {
		t.Fatalf("in-bucket jitter moved: %v", hops(set(t, same, 1, 3)))
	}
	up(lt, 1, 3, 11_000) // 10 %
	pt2, dirty := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: ch}, pt, false)
	if pt2.Gen == pt.Gen || len(dirty) == 0 {
		t.Fatalf("10 %% change: gen %d→%d dirty %v", pt.Gen, pt2.Gen, dirty)
	}
	up(lt, 1, 3, 12_000) // relay 11 ms is 8 % cheaper: kept, nothing pending
	pt3, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: ch}, pt2, false)
	if ps := set(t, pt3, 1, 3); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3}) || pt3.PendingCountForTest() != 0 {
		t.Fatalf("within 20 %%: %v %v", hops(ps), ps.Why)
	}
	checkHysteresisHold(t, tp, lt, ch, pt3)
}

func checkHysteresisHold(t *testing.T, tp *route.Topo, lt route.LinkTable, ch map[route.Edge]struct{}, pt3 *route.PathTable) {
	t.Helper()
	up(lt, 1, 3, 15_000) // relay 11 ms is 27 % cheaper: pending for 3 periods
	hold := route.HoldMSForTest(tp)
	pt4, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: ch}, pt3, false)
	if ps := set(t, pt4, 1, 3); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3}) || pt4.Recheck != now+hold {
		t.Fatalf("27 %% cheaper at once: %v %v recheck %d", hops(ps), ps.Why, pt4.Recheck)
	}
	pt5, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + hold - 1}, pt4, false)
	if ps := set(t, pt5, 1, 3); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3}) {
		t.Fatalf("before the hold: %v", hops(ps))
	}
	// the relay stops being cheaper inside the hold: the wait restarts
	up(lt, 1, 3, 11_000)
	pt6, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + hold - 1, Changed: ch}, pt5, false)
	if pt6.PendingCountForTest() != 0 {
		t.Fatalf("pending kept: %v", pt6.PendingCountForTest())
	}
	up(lt, 1, 3, 15_000)
	pt7, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + hold, Changed: ch}, pt6, false)
	if ps := set(t, pt7, 1, 3); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3}) {
		t.Fatalf("restarted wait switched early: %v", hops(ps))
	}
	pt8, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + 2*hold}, pt7, false)
	if ps := set(t, pt8, 1, 3); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{2, 3}) || pt8.PendingCountForTest() != 0 {
		t.Fatalf("after the hold: %v %v", hops(ps), ps.Why)
	}
}

// Incremental against full on random graphs and measurements: the
// same candidate sets, the first path within the switch gain unless a
// switch to a cheaper one waits out the hold.
func TestIncrementalDiff(t *testing.T) {
	t.Parallel()

	r := rand.NewChaCha8([32]byte{7, 9})
	for round := range 30 {
		n := 6 + int(sample(r, 4)&3)
		tp, lt, edges := incrementalFixture(r, n)
		prev, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
		for range 10 {
			e := edges[sample(r, len(edges))]
			if sample(r, 3) == 0 {
				down(lt, e.A, e.B)
			} else {
				up(lt, e.A, e.B, 100+sample(r, 1000))
			}
			inc, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: map[route.Edge]struct{}{e: {}}}, prev, false)
			full, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
			compareIncremental(t, round, tp, lt, inc, full)
			prev = inc
		}
	}
}

func incrementalFixture(r *rand.ChaCha8, n int) (*route.Topo, route.LinkTable, []route.Edge) {
	var ds []route.Demand
	for range 10 {
		s, d := route.NodeID(1+sample(r, n)), route.NodeID(1+sample(r, n))
		if s != d {
			ds = append(ds, route.Demand{Src: s, Dst: d})
		}
	}
	tp := topo(n, ds...)
	lt := route.LinkTable{}
	var edges []route.Edge
	for a := route.NodeID(1); a <= route.NodeID(n); a++ {
		for b := a + 1; b <= route.NodeID(n); b++ {
			if sample(r, 2) == 0 {
				up(lt, a, b, 100+sample(r, 1000))
				edges = append(edges, route.MakeEdge(a, b))
			}
		}
	}
	return tp, lt, edges
}

func compareIncremental(t *testing.T, round int, tp *route.Topo, lt route.LinkTable, inc, full *route.PathTable) {
	t.Helper()
	for _, d := range tp.Demand {
		a, _ := inc.Set(d.Src, d.Dst, nil)
		b, _ := full.Set(d.Src, d.Dst, nil)
		if (len(a.Paths) == 0) != (len(b.Paths) == 0) {
			t.Fatalf("round %d %v: inc %v full %v", round, d, hops(a), hops(b))
		}
		if len(a.Paths) == 0 {
			continue
		}
		fresh := route.Inputs{Topo: tp, Links: lt, Now: now}
		ac, ok := route.CurrentPathForTest(fresh, d, a.Paths[0].Hops)
		waiting := inc.WaitingForTest(d)
		if !ok || !waiting && ac*100 > b.Paths[0].CostUs*100*100/(100-tp.Switch.GainPct)+100 {
			t.Fatalf("round %d %v: inc first %v (%d, %v) vs full %v (%d)", round, d, a.Paths[0].Hops, ac, ok, b.Paths[0].Hops, b.Paths[0].CostUs)
		}
	}
}

// Relay probes start one probe interval after a demand pair went
// unusable, at most relay_probe of them, lowest load first; a pair wanted
// both ways is measured by the lower id.
func TestProbeClosure(t *testing.T) {
	t.Parallel()

	tp := topo(7, route.Demand{Src: 1, Dst: 2}, route.Demand{Src: 2, Dst: 1})
	tp.RelayProbe = 2
	for id, l := range map[route.NodeID]int{3: 5, 4: 1, 5: 2, 6: 9, 7: 0} {
		n := tp.Nodes[id]
		n.Load = l
		tp.Nodes[id] = n
	}
	lt := route.LinkTable{}
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if !slices.Equal(pt.Probe[1], []route.NodeID{2}) || len(pt.Probe[2]) != 0 {
		t.Fatalf("probe %v", pt.Probe)
	}
	pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + tp.ProbeIntervalMS}, pt, true)
	if !slices.Equal(pt.Probe[1], []route.NodeID{2, 4, 7}) || !slices.Equal(pt.Probe[2], []route.NodeID{4, 7}) || len(pt.Probe[4])+len(pt.Probe[7]) != 0 {
		t.Fatalf("relay probes %v", pt.Probe)
	}
	up(lt, 1, 2, 100)
	pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + tp.ProbeIntervalMS}, pt, true)
	// usable: one relay per pair stays measured, taking turns by window
	// Here the second by load order
	if !slices.Equal(pt.Probe[1], []route.NodeID{2, 4}) || !slices.Equal(pt.Probe[2], []route.NodeID{4}) || pt.BadCountForTest() != 0 {
		t.Fatalf("usable again: %v %v", pt.Probe, pt.BadCountForTest())
	}
}

// Full computation budget check: V=64, E=256 full compute.
func BenchmarkCompute64(b *testing.B) {
	r := rand.NewChaCha8([32]byte{3, 4})
	var ds []route.Demand
	for s := route.NodeID(1); s <= 64; s++ {
		for range 8 {
			if d := route.NodeID(1 + sample(r, 64)); d != s {
				ds = append(ds, route.Demand{Src: s, Dst: d})
			}
		}
	}
	tp := topo(64, ds...)
	lt := route.LinkTable{}
	for len(lt) < 256 {
		a, c := route.NodeID(1+sample(r, 64)), route.NodeID(1+sample(r, 64))
		if a != c {
			up(lt, a, c, 100+sample(r, 5000))
		}
	}
	for b.Loop() {
		route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	}
}

// The relay path coming back after its link quota cleared competes
// against the switch hysteresis. The rates measured on the traffic follow
// the scheduling, here 400 kB/s on 3→2, so 3-2-4 costs about 42 ms
// against about 47 ms of 3-1-4 (1-3 biased 30 ms): not 20 % cheaper, no switch
// ever starts. With 1-3 biased 100 ms the switch waits out the hold and
// takes place.
func TestRelayBackAgainstHysteresis(t *testing.T) {
	t.Parallel()

	meas := func(rtt uint32, out, in uint64) route.LinkMeas {
		return route.LinkMeas{Up: true, RTTus: rtt, At: now, RateOutBps: out, RateInBps: in}
	}
	lt := route.LinkTable{
		route.MakeEdge(1, 2): {meas(1, 4637943, 0), meas(1, 1000000, 7050249)},
		route.MakeEdge(1, 3): {meas(1, 81980000, 0), meas(1, 1000000, 131071500)},
		route.MakeEdge(1, 4): {meas(1, 24967257, 0), meas(9, 1000000, 7566537)},
		route.MakeEdge(2, 3): {meas(887, 1000000, 400000), meas(887, 400000, 29846720)},
		route.MakeEdge(2, 4): {meas(1, 90090000, 131071500), meas(164, 65622000, 131071500)},
	}
	down(lt, 3, 4)
	back := func(cover map[route.Edge]route.Cover) route.PathSet {
		tp := topo(4, route.Demand{Src: 3, Dst: 4})
		tp.Cover = cover
		tp.Exhausted = map[route.Edge]struct{}{route.MakeEdge(2, 3): {}}
		pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
		if ps := set(t, pt, 3, 4); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{1, 4}) {
			t.Fatalf("2-3 exhausted: %v", hops(ps))
		}
		tp.Exhausted = nil
		hold := route.HoldMSForTest(tp)
		pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, pt, true)
		pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + hold}, pt, false)
		return set(t, pt, 3, 4)
	}
	measured := back(map[route.Edge]route.Cover{route.MakeEdge(1, 3): {BiasUs: 30000}})
	if !slices.Equal(measured.Paths[0].Hops, []route.NodeID{1, 4}) || measured.Paths[1].CostUs*100 <= measured.Paths[0].CostUs*(100-20) {
		t.Fatalf("measured costs: switched to %v (%v)", hops(measured), measured.Why)
	}
	fixed := back(map[route.Edge]route.Cover{route.MakeEdge(1, 3): {BiasUs: 100000}})
	if !slices.Equal(fixed.Paths[0].Hops, []route.NodeID{2, 4}) {
		t.Fatalf("biased: %v (%v)", hops(fixed), fixed.Why)
	}
}
