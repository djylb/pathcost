package route_test

import (
	"maps"
	"testing"

	"github.com/djylb/pathcost/route"
)

// The zero LinkMode must be LinkAuto: a pair without an override, or with a
// Cover that sets only a bias, is routed from its measurements.
func TestLinkAutoIsZeroValue(t *testing.T) {
	t.Parallel()

	var zero route.LinkMode
	if zero != route.LinkAuto || (route.Cover{}).Mode != route.LinkAuto || (route.Cover{BiasUs: 5}).Mode != route.LinkAuto {
		t.Fatalf("zero LinkMode is %d, want LinkAuto (%d)", zero, route.LinkAuto)
	}
}

// An edge in LinkAuto mode joins routing when its measurements show it is
// usable, and drops out when they do not.
func TestLinkAutoIncludesUsableEdges(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		cover map[route.Edge]route.Cover
	}{
		{"no override", nil},
		{"explicit LinkAuto", map[route.Edge]route.Cover{route.MakeEdge(1, 3): {Mode: route.LinkAuto}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRecoveryFixture(t)
			maps.Copy(f.topo.Cover, tc.cover)
			// The measured direct link is usable, so it is the first candidate.
			f.run(true, []route.NodeID{3})
			// Once it is measured down the relay replaces it.
			f.fail(f.now+1, 1)
			f.run(false, []route.NodeID{2, 3})
		})
	}

	t.Run("forbid differs from auto", func(t *testing.T) {
		t.Parallel()

		f := newRecoveryFixture(t)
		f.topo.Cover[route.MakeEdge(1, 3)] = route.Cover{Mode: route.LinkForbid}
		f.run(true, []route.NodeID{2, 3})
	})
}
