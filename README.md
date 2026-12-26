# pathcost

**Finds the best way through a network of your own machines, directly or through others, from what you measure on the links.**

The direct connection between two machines is not always the good one: it can be slow, lossy or expensive, while a detour through a third machine is fine. pathcost turns round trip, loss, rate and price of each link into one number and picks the cheapest paths.

Use it when:

- a mesh or overlay network should relay traffic from A to C through B if that is faster than A to C;
- several servers can forward a connection, and the choice should follow measurements instead of a fixed order;
- traffic has a price or a monthly quota on some links, and the cheap ones should do the work until they get too slow.

It is not a routing protocol. It sends no packets, measures nothing by itself and distributes no tables: you hand it the topology and the measurements, it returns paths. For a single server out of a list, comparing round trips is enough.

What sets it apart from a shortest-path search over round trips:

- Paths are chosen per kind of traffic: a call wants low delay, a download wants throughput, and loss hurts both differently.
- A path is replaced only by one that stays clearly better for a while, so traffic does not jump between two equal ones.
- Fees, quotas, required relays, forbidden nodes and pinned paths are part of the search.
- `Compute` is a pure function of its inputs, the time included, so every decision can be replayed in a test.

```sh
go get github.com/djylb/pathcost
```

Requires Go 1.26.

## Find a path

Three nodes; the direct link from 1 to 3 takes 200 ms, the way through 2 takes 40 ms:

```go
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
fmt.Println(ok, len(set.Paths) >= 2) // true true
fmt.Println(set.Paths[0].Hops)       // [2 3]
fmt.Println(set.Paths[1].Hops)       // [3]
```

Pass the table to the next call, with new measurements and the new time.

## Packages

| You want | Package |
| --- | --- |
| the best paths of a whole network | [`route`](https://pkg.go.dev/github.com/djylb/pathcost/route) |
| the cost of one path you know already | [`pathcost`](https://pkg.go.dev/github.com/djylb/pathcost) |
| round trip and loss of a link from probes or a live connection | [`probe`](https://pkg.go.dev/github.com/djylb/pathcost/probe) |
| to try a topology from a JSON file on the command line | [`cmd/pathsim`](https://pkg.go.dev/github.com/djylb/pathcost/cmd/pathsim) |

## Good to know

- Compute again when measurements change and at `PathTable.Recheck`: a better path may still be waiting for its time.
- Pass `full` as true after nodes or demands changed.
- Look up a demand with relays, allowed nodes or a pin with `SetOf`; `Set` finds only the plain ones.
- An empty set says why: `Why` has a readable reason, and `InvalidVia` means that the required relays cannot be met at all.
- Costs are microseconds, times milliseconds. Tables and their slices are read-only.

See the [API reference](https://pkg.go.dev/github.com/djylb/pathcost) for the rest.

## License

[Apache-2.0](LICENSE)
