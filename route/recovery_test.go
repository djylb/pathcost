package route_test

import (
	"slices"
	"testing"

	"github.com/djylb/pathcost"
	"github.com/djylb/pathcost/route"
)

func TestRecoveryRTT(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		rtt  uint32
		back bool
	}{
		{"inclusive 20 percent", 256_000, true},
		{"below required gain", 288_000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRecoveryFixture(t)
			f.run(true, []route.NodeID{3})
			f.fail(f.now+1, 1)
			f.run(false, []route.NodeID{2, 3})

			// The original path is up, with a restated pre-failure RTT
			// and enough remembered loss to exclude it from cost search.
			f.now += f.topo.ProbeIntervalMS
			f.put(1, 3, true, f.now-f.topo.ProbeIntervalMS, tc.rtt, pathcost.LossDown)
			f.put(1, 2, true, f.now, 160_000, 0)
			f.put(2, 3, true, f.now, 160_000, 0)
			f.run(false, []route.NodeID{2, 3})
			for i := range 3 {
				f.round(tc.rtt)
				if !tc.back {
					// A large cost advantage cannot bypass RTT hysteresis.
					edge := route.MakeEdge(1, 3)
					sides := f.links[edge]
					sides[0].RTTus, sides[0].LossPPM = 1_000, 0
					f.links[edge] = sides
				}
				want := []route.NodeID{2, 3}
				if i == 2 && tc.back {
					want = []route.NodeID{3}
				}
				ps := f.run(false, want)
				if !ps.PreferFirst {
					t.Fatal("recovery order must apply to all classes")
				}
				// Repeated computations and availability keepalives
				// over the same RTT observations cannot add a round.
				for range 3 {
					f.refresh()
					f.run(false, want)
				}
			}
		})
	}
}

func TestRecoveryRestartsAfterInvalidRound(t *testing.T) {
	t.Parallel()

	for _, interruption := range []string{"insufficient gain", "miss", "stale", "outage"} {
		t.Run(interruption, func(t *testing.T) {
			t.Parallel()

			f := newRecoveryFixture(t)
			f.run(true, []route.NodeID{3})
			f.fail(f.now+1, 1)
			f.run(false, []route.NodeID{2, 3})
			for range 2 {
				f.round(256_000)
				f.run(false, []route.NodeID{2, 3})
			}
			switch interruption {
			case "insufficient gain":
				f.round(288_000)
			case "miss":
				f.round(0)
			case "stale":
				f.now += 3 * f.topo.ProbeIntervalMS
				f.refresh()
			case "outage":
				f.fail(f.now+1, 1)
			}
			f.run(false, []route.NodeID{2, 3})
			for range 2 {
				f.round(256_000)
				f.run(false, []route.NodeID{2, 3})
			}
			f.round(256_000)
			f.run(false, []route.NodeID{3})
		})
	}
}

func TestRecoveryRequiresAllHopsAndRespectsAvailability(t *testing.T) {
	t.Parallel()

	f := newRecoveryFixture(t)
	f.run(true, []route.NodeID{3})
	f.fail(f.now+1, 1)
	f.run(false, []route.NodeID{2, 3})
	f.round(256_000)
	f.run(false, []route.NodeID{2, 3})

	// A fresh original path and one fresh relay hop cannot make a round.
	for range 3 {
		f.now += f.topo.ProbeIntervalMS / 2
		f.put(1, 3, true, f.now, 256_000, pathcost.LossDown)
		f.put(1, 2, true, f.now, 160_000, 0)
		f.run(false, []route.NodeID{2, 3})
	}

	// The fallback is lost. The available original path wins immediately.
	f.fail(f.now+1, 2)
	f.run(false, []route.NodeID{3})
}

// When the fallback breaks too, the returned path competes with the other
// relays by cost. As the only usable one it is taken at once.
func TestRecoveryAfterFallbackBreaks(t *testing.T) {
	t.Parallel()

	for _, other := range []bool{false, true} {
		f := newRecoveryFixture(t)
		f.topo = topo(4, route.Demand{Src: 1, Dst: 3})
		f.run(true, []route.NodeID{3})
		f.fail(f.now+1, 1)
		f.run(false, []route.NodeID{2, 3})
		f.now++
		f.put(1, 3, true, f.now, 300_000, 0)
		f.put(2, 3, false, f.now, 0, 0)
		want := []route.NodeID{3}
		if other {
			f.put(1, 4, true, f.now, 22_500, 0)
			f.put(3, 4, true, f.now, 22_500, 0)
			want = []route.NodeID{4, 3}
		}
		if ps := f.run(false, want); ps.PreferFirst {
			t.Fatal("a path picked by cost is preferred for every class")
		}
	}
}

func TestRecoveryDropsForbiddenPath(t *testing.T) {
	t.Parallel()

	f := newRecoveryFixture(t)
	f.run(true, []route.NodeID{3})
	f.fail(f.now+1, 1)
	f.run(false, []route.NodeID{2, 3})
	f.topo.Cover[route.MakeEdge(1, 3)] = route.Cover{Mode: route.LinkForbid}
	f.round(256_000)
	ps := f.run(true, []route.NodeID{2, 3})
	if f.table.PendingCountForTest() != 0 || len(ps.Paths) != 1 {
		t.Fatalf("forbidden path retained: %v, pending=%v", hops(ps), f.table.PendingCountForTest())
	}
}

type recoveryFixture struct {
	t     *testing.T
	topo  *route.Topo
	links route.LinkTable
	table *route.PathTable
	now   int64
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	f := &recoveryFixture{t: t, topo: topo(3, route.Demand{Src: 1, Dst: 3}), links: route.LinkTable{}, now: now}
	f.put(1, 3, true, now, 256_000, 0)
	f.put(1, 2, true, now, 160_000, 0)
	f.put(2, 3, true, now, 160_000, 0)
	return f
}

func (f *recoveryFixture) put(a, b route.NodeID, up bool, stamp int64, rtt, loss uint32) {
	e := route.MakeEdge(a, b)
	m := f.links[e]
	m[e.Side(a)] = route.LinkMeas{Up: up, At: f.now, RTTus: rtt, ProbeAt: stamp, ProbeRTTus: rtt, LossPPM: loss}
	f.links[e] = m
}

func (f *recoveryFixture) fail(at int64, a route.NodeID) {
	f.now = at
	f.put(a, 3, false, f.now, 0, 0)
}

func (f *recoveryFixture) round(rtt uint32) {
	f.now += f.topo.ProbeIntervalMS
	f.put(1, 3, true, f.now, rtt, pathcost.LossDown)
	f.put(1, 2, true, f.now, 160_000, 0)
	f.put(2, 3, true, f.now, 160_000, 0)
}

func (f *recoveryFixture) refresh() {
	f.now++
	for edge, sides := range f.links {
		sides[0].At = f.now
		f.links[edge] = sides
	}
}

func (f *recoveryFixture) run(full bool, want []route.NodeID) route.PathSet {
	f.t.Helper()
	return f.compute(route.Inputs{}, full, want)
}

func (f *recoveryFixture) compute(in route.Inputs, full bool, want []route.NodeID) route.PathSet {
	f.t.Helper()
	in.Topo, in.Links, in.Now = f.topo, f.links, f.now
	f.table, _ = route.Compute(in, f.table, full)
	ps, ok := f.table.Set(1, 3, nil)
	if want == nil && !ok {
		return ps
	}
	if !ok || !slices.Equal(ps.Paths[0].Hops, want) {
		f.t.Fatalf("at %d: candidates %v, want first %v", f.now, hops(ps), want)
	}
	return ps
}

func TestRecoveryWaitsForReport(t *testing.T) {
	t.Parallel()

	f := newRecoveryFixture(t)
	f.topo.Switch.Hold = 1
	f.run(true, []route.NodeID{3})
	f.fail(f.now+1, 1)
	f.run(false, []route.NodeID{2, 3})
	f.round(1000)
	f.put(1, 3, true, now, 1000, 0)
	f.put(3, 1, true, f.now, 1000, 0)
	e := route.MakeEdge(1, 3)
	sides := f.links[e]
	sides[1].At++
	f.links[e] = sides
	f.run(false, []route.NodeID{2, 3})
	f.now++
	f.run(false, []route.NodeID{3})
}

// The rounds weigh what is configured, not the round trip alone: a slower
// lost path takes over from a fallback whose quota is spent, or that costs
// more, and a faster one does not return while its own quota is spent.
func TestRecoveryWeighsConfiguredTerms(t *testing.T) {
	t.Parallel()

	direct, relay := []route.NodeID{3}, []route.NodeID{2, 3}
	for _, tc := range []struct {
		name string
		rtt  uint32
		set  func(*route.Topo)
		want []route.NodeID
	}{
		{"fallback exhausted", 400_000, func(tp *route.Topo) {
			tp.Exhausted = map[route.Edge]struct{}{route.MakeEdge(2, 3): {}}
		}, direct},
		{"fallback biased", 400_000, func(tp *route.Topo) {
			tp.Cover[route.MakeEdge(2, 3)] = route.Cover{BiasUs: 400_000}
		}, direct},
		{"lost path exhausted", 100_000, func(tp *route.Topo) {
			tp.Exhausted = map[route.Edge]struct{}{route.MakeEdge(1, 3): {}}
		}, relay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRecoveryFixture(t)
			f.run(true, direct)
			f.fail(f.now+1, 1)
			f.run(false, relay)
			tc.set(f.topo)
			f.run(true, relay)
			for range 2 {
				f.round(tc.rtt)
				f.run(false, relay)
			}
			f.round(tc.rtt)
			f.run(false, tc.want)
		})
	}
}

// A usable lost path is the last alternative while its rounds run, so a
// fallback that breaks leaves a way without another computation.
func TestRecoveringPathIsLastAlternative(t *testing.T) {
	t.Parallel()

	direct, relay := []route.NodeID{3}, []route.NodeID{2, 3}
	f := newRecoveryFixture(t)
	f.run(true, direct)
	f.fail(f.now+1, 1)
	if ps := f.run(false, relay); len(ps.Paths) != 1 {
		t.Fatalf("a path that is down is a candidate: %v", hops(ps))
	}
	f.now++
	f.put(1, 3, true, f.now, 100_000, 0)
	ps := f.run(false, relay)
	if len(ps.Paths) != 2 || !slices.Equal(ps.Paths[1].Hops, direct) || !ps.PreferFirst ||
		ps.Paths[1].CostUs == 0 || ps.Paths[1].BulkCostUs == 0 || ps.Paths[1].RtCostUs == 0 {
		t.Fatalf("candidates %+v, want the lost path last", ps)
	}
	f.topo.Candidates = 1
	if ps = f.run(true, relay); len(ps.Paths) != 1 {
		t.Fatalf("over the candidate limit: %v", hops(ps))
	}
}
