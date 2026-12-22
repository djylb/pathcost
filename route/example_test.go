package route_test

import (
	"fmt"

	"github.com/djylb/pathcost/route"
)

// Compute picks candidate paths for each demand from both ends' link
// reports. The direct link between nodes 1 and 3 is slow, so the first
// candidate relays through node 2. The caller injects the time and passes
// the previous table (nil at first) to the next call.
func ExampleCompute() {
	const now = 1_000_000 // monotonic milliseconds
	nodes := map[route.NodeID]route.Node{}
	for id := route.NodeID(1); id <= 3; id++ {
		nodes[id] = route.Node{ID: id, Active: true, Transit: true}
	}
	topo := &route.Topo{
		Nodes:  nodes,
		Demand: route.SortDemand([]route.Demand{{Src: 1, Dst: 3}}),
	}

	// Both ends report each link: [0] from the lower node, [1] from the higher.
	report := func(rttUs uint32) [2]route.LinkMeas {
		m := route.LinkMeas{At: now, Up: true, RTTus: rttUs}
		return [2]route.LinkMeas{m, m}
	}
	links := route.LinkTable{
		route.MakeEdge(1, 3): report(200_000),
		route.MakeEdge(1, 2): report(20_000),
		route.MakeEdge(2, 3): report(20_000),
	}

	table, _ := route.Compute(route.Inputs{Topo: topo, Links: links, Now: now}, nil, false)
	set, ok := table.Set(1, 3, nil)
	fmt.Println(ok, len(set.Paths) >= 2)
	fmt.Println(set.Paths[0].Hops)
	fmt.Println(set.Paths[1].Hops)
	// Output:
	// true true
	// [2 3]
	// [3]
}

// A cheaper path through just one relay cannot take the only slot.
func ExampleDemand() {
	d := route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{2, 3}, ViaMode: route.ViaAll}
	topo := &route.Topo{
		Nodes: map[route.NodeID]route.Node{}, MaxHops: 3, Candidates: 1,
		Demand: route.SortDemand([]route.Demand{d}),
	}
	for id := route.NodeID(1); id <= 4; id++ {
		topo.Nodes[id] = route.Node{ID: id, Active: true, Transit: true}
	}
	links := route.LinkTable{}
	for _, e := range []route.Edge{{1, 3}, {2, 3}, {2, 4}, {3, 4}} {
		links[e] = [2]route.LinkMeas{{At: 1, Up: true, RTTus: 1000}}
	}
	in := route.Inputs{Topo: topo, Links: links, Now: 1}
	table, _ := route.Compute(in, nil, true)
	ps, _ := table.SetOf(d)
	fmt.Println(ps.Paths[0].Hops)

	topo.MaxHops = 2
	table, _ = route.Compute(in, table, true)
	ps, _ = table.SetOf(d)
	fmt.Println(len(ps.Paths), ps.InvalidVia)
	// Output:
	// [3 2 4]
	// 0 true
}
