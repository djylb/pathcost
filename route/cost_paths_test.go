package route_test

import (
	"cmp"
	"maps"
	"slices"
	"testing"

	"github.com/djylb/pathcost"
	"github.com/djylb/pathcost/route"
)

func meas(lt route.LinkTable, a, b route.NodeID, m route.LinkMeas) {
	e := route.MakeEdge(a, b)
	s := lt[e]
	m.Up, m.At = true, now
	s[e.Side(a)] = m
	lt[e] = s
}

// A relay beats a direct edge on loss for both
// classes; the direct edge has no head start.
func TestRelayBeatsLossyDirect(t *testing.T) {
	t.Parallel()

	tp := topo(3, route.Demand{Src: 1, Dst: 3})
	lt := route.LinkTable{}
	meas(lt, 1, 3, route.LinkMeas{RTTus: 10_000, LossPPM: 20_000})
	meas(lt, 1, 2, route.LinkMeas{RTTus: 6_000})
	meas(lt, 2, 3, route.LinkMeas{RTTus: 6_000})
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	ps := set(t, pt, 1, 3)
	if !slices.Equal(ps.Paths[0].Hops, []route.NodeID{2, 3}) {
		t.Fatalf("lossy direct first: %v %v", hops(ps), ps.Why)
	}
	for _, p := range ps.Paths {
		if slices.Equal(p.Hops, []route.NodeID{3}) && (p.CostUs <= ps.Paths[0].CostUs || p.BulkCostUs <= ps.Paths[0].BulkCostUs) {
			t.Fatalf("costs %+v", ps.Paths)
		}
	}
}

// The class decides between a near narrow direct edge and a
// wider relay: interactive flows keep the direct edge first, the set
// also holds the bulk-best relay with the lower bulk cost (nodes order
// by their flow's class), the per-direction rate taken from the sender's
// outbound or the receiver's inbound report.
func TestClassOrders(t *testing.T) {
	t.Parallel()

	tp := topo(3, route.Demand{Src: 1, Dst: 3})
	lt := route.LinkTable{}
	meas(lt, 1, 3, route.LinkMeas{RTTus: 5_000, RateOutBps: 20e6})
	meas(lt, 1, 2, route.LinkMeas{RTTus: 4_000, RateOutBps: 100e6})
	meas(lt, 3, 2, route.LinkMeas{RTTus: 4_000, RateInBps: 100e6}) // 2→3 as 3 receives it
	tp.Candidates = 2
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	ps := set(t, pt, 1, 3)
	if len(ps.Paths) != 2 || !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3}) {
		t.Fatalf("interactive first: %v %v", hops(ps), ps.Why)
	}
	var direct, relay route.Path
	for _, p := range ps.Paths {
		if len(p.Hops) == 1 {
			direct = p
		} else {
			relay = p
		}
	}
	if relay.Hops == nil || relay.BulkCostUs >= direct.BulkCostUs || relay.CostUs <= direct.CostUs {
		t.Fatalf("bulk: direct %+v relay %+v", direct, relay)
	}
	// the reverse direction 3→1 does not count for 1→3: a slow 3→1 rate
	// changes nothing
	meas(lt, 3, 1, route.LinkMeas{RTTus: 5_000, RateOutBps: 1})
	pt2, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if p := set(t, pt2, 1, 3).Paths; !slices.Equal(p[0].Hops, []route.NodeID{3}) {
		t.Fatalf("reverse direction counted: %+v", p)
	}
}

func TestCandidateClassWinners(t *testing.T) {
	t.Parallel()

	tp, lt := classWinnerFixture()

	for _, tc := range []struct {
		name  string
		limit int
		want  [][]route.NodeID
	}{
		{"default", 0, [][]route.NodeID{{6}, {5, 6}, {4, 6}}},
		{"one", 1, [][]route.NodeID{{6}}},
		{"two prefer realtime over bulk", 2, [][]route.NodeID{{6}, {5, 6}}},
		{"spare capacity", 4, [][]route.NodeID{{6}, {5, 6}, {4, 6}, {2, 6}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			topo := *tp
			topo.Candidates = tc.limit
			pt, _ := route.Compute(route.Inputs{Topo: &topo, Links: lt, Now: now}, nil, true)
			ps := set(t, pt, 1, 6)
			if got := hops(ps); !slices.EqualFunc(got, tc.want, slices.Equal) {
				t.Fatalf("paths %v (%v), want %v", got, ps.Why, tc.want)
			}
		})
	}
}

func TestPinnedRelayReservesClassSlots(t *testing.T) {
	t.Parallel()
	tp, lt := classWinnerFixture()

	before := maps.Clone(lt)
	up(before, 1, 2, 1)
	up(before, 2, 6, 1)
	prev, _ := route.Compute(route.Inputs{Topo: tp, Links: before, Now: now}, nil, true)
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, prev, true)
	want := [][]route.NodeID{{2, 6}, {5, 6}, {4, 6}}
	if got := hops(set(t, pt, 1, 6)); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("got %v want %v", got, want)
	}
	// Fail the relay, then restore it as the direct fallback goes down: it
	// has to win its slot by cost.
	failed := maps.Clone(before)
	down(failed, 1, 2)
	fallback, _ := route.Compute(route.Inputs{Topo: tp, Links: failed, Now: now + 1}, prev, false)
	if got := set(t, fallback, 1, 6).Paths[0].Hops; !slices.Equal(got, []route.NodeID{6}) {
		t.Fatalf("fallback %v", got)
	}
	restored := maps.Clone(lt)
	up(restored, 1, 2, 100_000)
	down(restored, 1, 6)
	recovered, _ := route.Compute(route.Inputs{Topo: tp, Links: restored, Now: now + 2}, fallback, false)
	ps := set(t, recovered, 1, 6)
	want = [][]route.NodeID{{3, 6}, {5, 6}, {4, 6}}
	if ps.PreferFirst || !slices.EqualFunc(hops(ps), want, slices.Equal) {
		t.Fatalf("recovered paths %v, prefer first %t, want %v", hops(ps), ps.PreferFirst, want)
	}
}

func TestReducedLimitWhileHoldingFirst(t *testing.T) {
	t.Parallel()
	tp, lt := classWinnerFixture()

	prev, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	tp.Candidates = 1
	updated := maps.Clone(lt)
	up(updated, 1, 5, 500)
	up(updated, 5, 6, 500)
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: updated, Now: now}, prev, true)
	if got := hops(set(t, pt, 1, 6)); !slices.EqualFunc(got, [][]route.NodeID{{6}}, slices.Equal) || pt.Recheck == 0 {
		t.Fatalf("paths %v, recheck %d, want the held first path within the new limit", got, pt.Recheck)
	}
}

func classWinnerFixture() (*route.Topo, route.LinkTable) {
	tp := topo(6, route.Demand{Src: 1, Dst: 6})
	lt := route.LinkTable{}
	// The direct path wins for interactive flows, relay 5 for realtime,
	// and relay 4 for bulk. Relays 2 and 3 rank ahead of both class
	// winners by interactive cost.
	lossy := route.LinkMeas{RTTus: 10_000, LossPPM: 20_000, NoDatagram: true}
	meas(lt, 1, 6, lossy)
	meas(lt, 1, 2, lossy)
	up(lt, 2, 6, 1_000)
	meas(lt, 1, 3, lossy)
	up(lt, 3, 6, 2_000)
	up(lt, 1, 4, 24_000)
	up(lt, 4, 6, 24_000)
	wide := route.LinkMeas{RTTus: 16_000, RateOutBps: 100e6}
	meas(lt, 1, 5, wide)
	meas(lt, 5, 6, wide)

	return tp, lt
}

func TestCandidateDiversityAfterClassWinners(t *testing.T) {
	t.Parallel()

	tp := topo(5, route.Demand{Src: 1, Dst: 5})
	tp.MaxHops, tp.Candidates = 3, 4
	lt := route.LinkTable{}
	meas(lt, 1, 5, route.LinkMeas{RTTus: 1_000, RateOutBps: 20e6})
	wide := route.LinkMeas{RTTus: 4_000, RateOutBps: 100e6}
	meas(lt, 1, 2, wide)
	meas(lt, 2, 5, wide)
	meas(lt, 2, 3, wide)
	meas(lt, 3, 5, wide)
	meas(lt, 1, 4, route.LinkMeas{RTTus: 20_000, RateOutBps: 20e6})
	meas(lt, 4, 5, route.LinkMeas{RTTus: 20_000, RateOutBps: 20e6})
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	ps := set(t, pt, 1, 5)
	// Interactive and realtime share the direct path. The disjoint
	// alternative precedes the cheaper one that shares the bulk path's first edge.
	want := [][]route.NodeID{{5}, {2, 5}, {4, 5}, {2, 3, 5}}
	if got := hops(ps); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("paths %v (%v), want %v", got, ps.Why, want)
	}
	if want := []string{"shortest", "bulk: cheapest for bulk flows", "diverse shared=0", "diverse shared=1"}; !slices.Equal(ps.Why, want) {
		t.Fatalf("reasons %v, want %v", ps.Why, want)
	}
}

// A relay whose uplink has a unit price is avoided by bulk
// flows while an unpriced path exists, even a slower one (the fee is per
// byte: interactive flows, with their small reference transfer, barely
// pay it), and used when it is the only path; a spent quota is used only
// without any other path, whatever the class.
func TestFeeAvoided(t *testing.T) {
	t.Parallel()

	tp := topo(4, route.Demand{Src: 1, Dst: 3})
	n2 := tp.Nodes[2]
	n2.Fees = map[string]route.UplinkFee{"": {In: pathcost.FeeOf(0, 10, 0, false), Out: pathcost.FeeOf(0, 10, 0, false)}}
	tp.Nodes[2] = n2
	lt := route.LinkTable{}
	meas(lt, 1, 2, route.LinkMeas{RTTus: 1_000})
	meas(lt, 2, 3, route.LinkMeas{RTTus: 1_000})
	meas(lt, 1, 4, route.LinkMeas{RTTus: 2_000})
	meas(lt, 4, 3, route.LinkMeas{RTTus: 2_000})
	pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	ps := set(t, pt, 1, 3)
	best := slices.MinFunc(ps.Paths, func(a, b route.Path) int { return cmp.Compare(a.BulkCostUs, b.BulkCostUs) })
	if !slices.Equal(best.Hops, []route.NodeID{4, 3}) || !slices.Equal(ps.Paths[0].Hops, []route.NodeID{2, 3}) {
		t.Fatalf("bulk avoids the priced relay, interactive takes the faster one: %+v", ps.Paths)
	}
	down(lt, 1, 4)
	pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if ps := set(t, pt, 1, 3); len(ps.Paths) == 0 || !slices.Equal(ps.Paths[0].Hops, []route.NodeID{2, 3}) {
		t.Fatalf("priced not used when needed: %v", hops(ps))
	}
	// spent quota: a 10× slower path wins; alone it is still used
	n2.Fees = map[string]route.UplinkFee{"": {In: pathcost.Fee{Exhausted: true}, Out: pathcost.Fee{Exhausted: true}}}
	tp.Nodes[2] = n2
	meas(lt, 1, 4, route.LinkMeas{RTTus: 20_000})
	pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if ps := set(t, pt, 1, 3); !slices.Equal(ps.Paths[0].Hops, []route.NodeID{4, 3}) {
		t.Fatalf("exhausted first: %v", hops(ps))
	}
	down(lt, 1, 4)
	pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
	if ps := set(t, pt, 1, 3); len(ps.Paths) == 0 || !slices.Equal(ps.Paths[0].Hops, []route.NodeID{2, 3}) {
		t.Fatalf("exhausted alone not used: %v", hops(ps))
	}
}

// The fee is paid at both ends — the sender's uplink
// for what it sends, the receiver's for what it receives — on the
// uplink of the carrier the dialling end dialled (the accepting end) and
// the default uplink on the dialling end. Node and pair biases add.
func TestFeeBothEnds(t *testing.T) {
	t.Parallel()

	tp := topo(2, route.Demand{Src: 1, Dst: 2})
	f := func(in, out uint64) route.UplinkFee {
		return route.UplinkFee{In: pathcost.FeeOf(1, in, 0, false), Out: pathcost.FeeOf(1, out, 0, false)}
	}
	n1, n2 := tp.Nodes[1], tp.Nodes[2]
	n1.Fees = map[string]route.UplinkFee{"": f(1, 2), "b": f(100, 200)}
	n2.Fees = map[string]route.UplinkFee{"": f(3, 4), "b": f(300, 400)}
	n2.BiasUs = 70
	tp.Nodes[1], tp.Nodes[2] = n1, n2
	tp.Cover[route.MakeEdge(1, 2)] = route.Cover{BiasUs: 5}
	lt := route.LinkTable{}
	meas(lt, 1, 2, route.LinkMeas{RTTus: 1_000})
	in := route.Inputs{Topo: tp, Links: lt, Now: now}
	l, ok, _ := in.Link(1, 2)
	if !ok || l.Fee.UsPerMiB != 2+3 || l.BiasUs != 75 {
		t.Fatalf("defaults: 1 sends (2) + 2 receives (3), bias 5+70: %+v", l)
	}
	// 1 dialled 2's carrier on uplink b: 2's end is b
	meas(lt, 1, 2, route.LinkMeas{RTTus: 1_000, Uplink: "b"})
	if l, _, _ = in.Link(1, 2); l.Fee.UsPerMiB != 2+300 {
		t.Fatalf("1→2 over 2's uplink b: %+v", l)
	}
	if l, _, _ = in.Link(2, 1); l.Fee.UsPerMiB != 400+1 {
		t.Fatalf("2→1 from 2's uplink b: %+v", l)
	}
}

// A probe that ended before it reached a limit tells that the edge carries at
// least its rate: no reason to leave the edge, and none to prefer it to one
// that has shown more. A limit measured there later counts.
func TestRateFloorKeepsPath(t *testing.T) {
	t.Parallel()

	const slow, fast = 300_000, 100e6
	first := func(pt *route.PathTable) []route.NodeID { return set(t, pt, 1, 3).Paths[0].Hops }
	direct, relay := []route.NodeID{3}, []route.NodeID{2, 3}
	for _, floor := range []bool{true, false} {
		tp := topo(3, route.Demand{Src: 1, Dst: 3})
		lt := route.LinkTable{}
		meas(lt, 1, 3, route.LinkMeas{RTTus: 12_000})
		meas(lt, 1, 2, route.LinkMeas{RTTus: 8_000, RateOutBps: fast})
		meas(lt, 2, 3, route.LinkMeas{RTTus: 8_000, RateOutBps: fast})
		pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true)
		if !slices.Equal(first(pt), direct) {
			t.Fatalf("at first %v", first(pt))
		}
		meas(lt, 1, 3, route.LinkMeas{RTTus: 12_000, RateOutBps: slow, RateOutFloor: floor})
		if fresh, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, nil, true); !slices.Equal(first(fresh), relay) {
			t.Fatalf("floor %t: %v won by what it has not shown", floor, first(fresh))
		}
		pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now}, pt, true)
		pt, _ = route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now + route.HoldMSForTest(tp)}, pt, true)
		if want := map[bool][]route.NodeID{true: direct, false: relay}[floor]; !slices.Equal(first(pt), want) {
			t.Fatalf("floor %t: changed to %v, want %v", floor, first(pt), want)
		}
	}
}

// What both ends know of a direction is one rate.
func TestRateFloorJoined(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		out, in, want              uint64
		outFloor, inFloor, isFloor bool
	}{
		{out: 5, in: 3, want: 3},
		{out: 5, in: 3, outFloor: true, inFloor: true, want: 5, isFloor: true},
		{out: 5, in: 3, inFloor: true, want: 5},
		{out: 5, in: 3, outFloor: true, want: 5, isFloor: true},
		{in: 3, inFloor: true, want: 3, isFloor: true},
		{out: 5, want: 5},
	} {
		lt := route.LinkTable{}
		meas(lt, 1, 2, route.LinkMeas{RTTus: 1000, RateOutBps: tc.out, RateOutFloor: tc.outFloor})
		meas(lt, 2, 1, route.LinkMeas{RTTus: 1000, RateInBps: tc.in, RateInFloor: tc.inFloor})
		l, _, _ := route.Inputs{Topo: topo(2), Links: lt, Now: now}.Link(1, 2)
		if l.RateBps != tc.want || l.RateFloor != tc.isFloor {
			t.Errorf("%+v: %d, floor %t", tc, l.RateBps, l.RateFloor)
		}
	}
}
