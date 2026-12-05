package route_test

import (
	"slices"
	"testing"

	"github.com/djylb/pathcost/route"
)

func TestComputeWithEmptyPreviousPaths(t *testing.T) {
	t.Parallel()

	d := route.Demand{Src: 1, Dst: 2}
	links := route.LinkTable{}
	up(links, 1, 2, 1000)
	prev := &route.PathTable{BySrc: map[route.NodeID][]route.PathSet{1: {{Dst: 2}}}}

	got, _ := route.Compute(route.Inputs{Topo: topo(2, d), Links: links, Now: now}, prev, true)
	ps, ok := got.SetOf(d)
	if !ok || len(ps.Paths) != 1 || !slices.Equal(ps.Paths[0].Hops, []route.NodeID{2}) {
		t.Fatalf("paths %v, want [[2]]", hops(ps))
	}
}
