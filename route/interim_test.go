package route_test

import (
	"testing"

	"github.com/djylb/pathcost"
	"github.com/djylb/pathcost/route"
)

func (f *recoveryFixture) interim(want []route.NodeID) route.PathSet {
	f.t.Helper()
	return f.compute(route.Inputs{Interim: true}, false, want)
}

// outage takes every link down for one computation, then brings back only
// the two of the relay path.
func (f *recoveryFixture) outage() {
	f.t.Helper()
	f.now++
	for _, e := range [][2]route.NodeID{{1, 2}, {2, 3}, {1, 3}} {
		f.put(e[0], e[1], false, f.now, 0, 0)
	}
	f.run(false, nil)
	f.now++
	f.put(1, 2, true, f.now, 160_000, 0)
	f.put(2, 3, true, f.now, 160_000, 0)
}

// The relay path is complete first and stands in; the direct link, back a
// moment later, wins the next round without waiting out a hold.
func TestInterimPickIsProvisional(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		first bool // the direct path was known and lost before
	}{{"nothing known before", false}, {"after an outage", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRecoveryFixture(t)
			lost := func(a, b route.NodeID) { f.put(a, b, false, f.now, 0, 0) }
			if tc.first {
				f.put(1, 3, true, f.now, 100_000, 0)
				f.run(true, []route.NodeID{3})
			}
			f.now++
			lost(1, 2)
			lost(2, 3)
			lost(1, 3)
			f.run(false, nil)

			f.now++
			f.put(1, 2, true, f.now, 160_000, 0)
			f.put(2, 3, true, f.now, 160_000, 0)
			f.interim([]route.NodeID{2, 3})
			f.now++
			f.interim([]route.NodeID{2, 3}) // nothing moved: it still stands in
			f.now++
			f.put(1, 3, true, f.now, 280_000, 0) // less than the gain a switch needs
			f.run(false, []route.NodeID{3})

			// The pick of the round is the current path from now on.
			f.now++
			f.put(1, 3, true, f.now, 400_000, 0)
			f.run(false, []route.NodeID{3})
		})
	}
}

// Without the lost path the round settles on what is there, and the lost
// one still has to earn its return.
func TestInterimKeepsRecovery(t *testing.T) {
	t.Parallel()

	f := newRecoveryFixture(t)
	f.run(true, []route.NodeID{3})
	f.outage()
	f.interim([]route.NodeID{2, 3})
	f.now++
	if ps := f.run(false, []route.NodeID{2, 3}); !ps.PreferFirst {
		t.Fatal("the lost path is forgotten")
	}
	for range 2 {
		f.round(256_000)
		f.run(false, []route.NodeID{2, 3})
	}
	f.round(256_000)
	f.run(false, []route.NodeID{3})
}

// A path in use is not provisional: an interim computation keeps its
// hysteresis.
func TestInterimKeepsCurrent(t *testing.T) {
	t.Parallel()

	f := newRecoveryFixture(t)
	f.put(1, 3, false, f.now, 0, 0)
	f.run(true, []route.NodeID{2, 3})
	f.now++
	f.put(1, 3, true, f.now, 100_000, 0)
	f.interim([]route.NodeID{2, 3})
	f.now++
	f.run(false, []route.NodeID{2, 3})
}

// Once back, the lost path has to win the settling round by cost: a slower
// one or one that still loses packets does not take the relay's place.
func TestInterimSettlesByCost(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		rtt, loss uint32
		returns   bool // later, by probed round trips
	}{
		{"dearer", 400_000, 0, false},
		{"heavy loss", 256_000, pathcost.LossDown, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRecoveryFixture(t)
			f.run(true, []route.NodeID{3})
			f.outage()
			f.interim([]route.NodeID{2, 3})
			f.now++
			f.put(1, 3, true, f.now, tc.rtt, tc.loss)
			f.run(false, []route.NodeID{2, 3})
			for range 2 {
				f.round(tc.rtt)
				f.run(false, []route.NodeID{2, 3})
			}
			f.round(tc.rtt)
			want := []route.NodeID{2, 3}
			if tc.returns {
				want = []route.NodeID{3}
			}
			f.run(false, want)
		})
	}
}

// A lossy path stands in, and stays, only while nothing usable is there.
func TestInterimLastResort(t *testing.T) {
	t.Parallel()

	for _, relay := range []bool{false, true} {
		f := newRecoveryFixture(t)
		f.run(true, []route.NodeID{3})
		f.outage()
		f.put(1, 2, false, f.now, 0, 0)
		f.put(1, 3, true, f.now, 256_000, pathcost.LossDown)
		f.interim([]route.NodeID{3})
		f.now++
		f.interim([]route.NodeID{3})
		f.now++
		want := []route.NodeID{3}
		if relay {
			f.put(1, 2, true, f.now, 160_000, 0)
			want = []route.NodeID{2, 3}
		}
		f.run(false, want)

		// It still yields at once when it was settled as the only path.
		f.now++
		f.put(1, 2, true, f.now, 160_000, 0)
		f.run(false, []route.NodeID{2, 3})
	}
}
