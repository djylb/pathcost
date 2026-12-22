package route_test

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/djylb/pathcost"
	"github.com/djylb/pathcost/route"
)

// Enumerate complete simple paths first, without consulting Via, K or
// the hop limit. Price each path from its directed links independently.
type enumerated struct {
	hops  []route.NodeID
	edges []route.Edge
	cost  [3]uint64
}

func enumerate(in route.Inputs, src, dst route.NodeID) []enumerated {
	var paths []enumerated
	var walk func([]route.NodeID, []pathcost.Link, []route.Edge)
	walk = func(nodes []route.NodeID, links []pathcost.Link, edges []route.Edge) {
		last := nodes[len(nodes)-1]
		if last == dst {
			p := enumerated{hops: slices.Clone(nodes[1:]), edges: slices.Clone(edges)}
			for _, c := range []pathcost.Class{pathcost.Interactive, pathcost.Realtime, pathcost.Bulk} {
				p.cost[c] = pathcost.Path(links, c)
			}
			paths = append(paths, p)
			return
		}
		for id, n := range in.Topo.Nodes {
			if slices.Contains(nodes, id) || id != dst && !n.Transit {
				continue
			}
			if link, up, _ := in.Link(last, id); up {
				walk(append(nodes, id), append(links, link), append(edges, route.MakeEdge(last, id)))
			}
		}
	}
	walk([]route.NodeID{src}, nil, nil)
	return paths
}

func (p enumerated) matches(d route.Demand, limit int) bool {
	if len(p.hops) > limit {
		return false
	}
	visited := func(v route.NodeID) bool { return v == d.Src || slices.Contains(p.hops, v) }
	if d.ViaMode == route.ViaAny {
		return len(d.Via) == 0 || slices.ContainsFunc(d.Via, visited)
	}
	for _, v := range d.Via {
		if !visited(v) {
			return false
		}
	}
	return true
}

func (p enumerated) shared(used map[route.Edge]bool) int {
	count := 0
	for _, e := range p.edges {
		if used[e] {
			count++
		}
	}
	return count
}

func rankPaths(paths []enumerated, d route.Demand, limit int) []enumerated {
	valid := slices.DeleteFunc(slices.Clone(paths), func(p enumerated) bool { return !p.matches(d, limit) })
	if len(valid) == 0 {
		return nil
	}
	var ranked []enumerated
	used := make(map[route.Edge]bool)
	compare := func(c pathcost.Class) func(a, b enumerated) int {
		return func(a, b enumerated) int {
			return cmp.Or(cmp.Compare(a.cost[c], b.cost[c]), cmp.Compare(len(a.hops), len(b.hops)), slices.Compare(a.hops, b.hops))
		}
	}
	picked := func(p enumerated) bool {
		return slices.ContainsFunc(ranked, func(r enumerated) bool { return slices.Equal(r.hops, p.hops) })
	}
	pick := func(p enumerated) {
		if !picked(p) {
			ranked = append(ranked, p)
			for _, e := range p.edges {
				used[e] = true
			}
		}
	}
	for _, c := range []pathcost.Class{pathcost.Interactive, pathcost.Realtime, pathcost.Bulk} {
		pick(slices.MinFunc(valid, compare(c)))
	}
	remaining := slices.DeleteFunc(valid, picked)
	for len(remaining) > 0 {
		pick(slices.MinFunc(remaining, func(a, b enumerated) int {
			return cmp.Or(cmp.Compare(a.shared(used), b.shared(used)), compare(pathcost.Interactive)(a, b))
		}))
		remaining = slices.DeleteFunc(remaining, picked)
	}
	return ranked
}

func TestViaExhaustive(t *testing.T) {
	t.Parallel()
	r := rand.NewChaCha8([32]byte{8, 2, 1})
	for graph := range 12 {
		in := route.Inputs{Topo: topo(5), Links: route.LinkTable{}, Now: now}
		for a := route.NodeID(1); a <= 5; a++ {
			for b := a + 1; b <= 5; b++ {
				if graph == 0 || sample(r, 4) != 0 {
					meas(in.Links, a, b, route.LinkMeas{RTTus: (sample(r, 5) + 1) * 1000, RateOutBps: uint64(sample(r, 3)) * 1e6, NoDatagram: sample(r, 3) == 0, LossPPM: sample(r, 2) * 10000})
				}
			}
		}
		paths := enumerate(in, 1, 5)
		for _, via := range [][]route.NodeID{nil, {3}, {3, 2}, {5, 2, 1, 4}, {4, 2, 3}, {5, 1}} {
			for _, mode := range []route.ViaMode{route.ViaAny, route.ViaAll} {
				d := route.Demand{Src: 1, Dst: 5, Via: via, ViaMode: mode}
				checkRanking(t, in, d, paths, graph)
			}
		}
	}
}

func checkRanking(t *testing.T, in route.Inputs, d route.Demand, paths []enumerated, graph int) {
	t.Helper()
	in.Topo.Demand = route.SortDemand([]route.Demand{d})
	for limit := 1; limit < len(in.Topo.Nodes); limit++ {
		in.Topo.MaxHops = limit
		want := rankPaths(paths, d, limit)
		for k := 1; k <= len(want)+1; k++ {
			in.Topo.Candidates = k
			pt, _ := route.Compute(in, nil, true)
			ps, _ := pt.SetOf(d)
			if !slices.EqualFunc(ps.Paths, want[:min(k, len(want))], func(p route.Path, w enumerated) bool {
				return slices.Equal(p.Hops, w.hops) && p.CostUs == w.cost[pathcost.Interactive] && p.BulkCostUs == w.cost[pathcost.Bulk] && p.RtCostUs == w.cost[pathcost.Realtime]
			}) {
				t.Fatalf("graph %d, demand %+v, hops %d, K %d: got %v, full ranking %v", graph, d, limit, k, hops(ps), want)
			}
		}
	}
}
