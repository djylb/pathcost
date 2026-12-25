# pathcost

Measurement-driven path cost and multi-hop path selection for overlay
networks, in pure Go (standard library only).

- `pathcost`: one cost function for a path of measured links and a flow
  class (interactive, bulk, realtime), in microseconds:
  `quality + congestion + λ × marginal fee + exhaustion + bias`.
  Quality is the time to deliver a reference transfer (RTTs plus the
  Mathis-bounded throughput of the narrowest link, each RTT read through
  `QuantizeRTT` buckets: 1 ms below 16 ms, then eight per doubling, capped
  at 60 s), congestion the
  measured queueing delay, the fee a per-GiB unit price weighed by λ, and
  quota scarcity rises smoothly as a quota runs ahead of its period.
  `Hysteresis` decides when a cheaper alternative replaces a choice;
  `Band` quantises costs into 6 bits.
- `route`: up to K candidate paths per demand with hop limits, transit
  nodes, any or all via nodes, an allowed set, edge-diverse alternatives, the
  cheapest path per flow class, hysteresis and incremental recomputation;
  also the probe lists (who measures whom, relays included).
- `probe`: link estimates from probe round trips and losses or from a
  live session's transport statistics, and report thresholds.

## Use

```go
ls := []pathcost.Link{{RTTus: 4000, RateBps: 12e6}, {RTTus: 6000, LossPPM: 1000}}
cost := pathcost.Path(ls, pathcost.Bulk)

t := &route.Topo{Nodes: nodes, Demand: route.SortDemand(demand)}
pt, changed := route.Compute(route.Inputs{Topo: t, Links: links, Now: nowMS}, prev, false)
```

Every input is injected: the topology, both ends' link reports and the
time. `Compute` is pure; the caller passes the previous table and recomputes at
`PathTable.Recheck` while a cost-based switch waits out its hysteresis.
Effective changes in either direction rebuild candidates. Pass full after a
structural change. Snapshots and all borrowed slices are read-only. To extend a
path, concatenate its Links with the next segment and call pathcost.Path.
Self demands and self loops yield no route.

## Visiting named nodes

Use `ViaMode: route.ViaAll` to visit every node in `Via` in any order.
For example, a path from 1 to 4 that must pass through 2 and 3 needs at
least three hops. Even with a single candidate slot, the search considers
both orders before choosing the best valid path.

```go
d := route.Demand{Src: 1, Dst: 4, Via: []route.NodeID{2, 3}, ViaMode: route.ViaAll}
t := &route.Topo{
    Nodes: nodes, MaxHops: 3, Candidates: 1,
    Demand: route.SortDemand([]route.Demand{d}),
}
pt, _ := route.Compute(route.Inputs{Topo: t, Links: links, Now: nowMS}, nil, true)
if ps, ok := pt.SetOf(d); ok {
    if len(ps.Paths) == 0 {
        fmt.Println(ps.InvalidVia, ps.Why[0])
    } else {
        fmt.Println(ps.Paths[0].Hops)
    }
}
```

Use `route.ViaAny` (the default) for interchangeable gateways, where
visiting one is enough. `PathTable.Set` looks up this mode with no
`Allow` or `Pin`. Use `SetOf` with the full demand for either mode.
The order of `Via` does not affect lookup or selection. Endpoints count
as visited and take no intermediate slots. An empty list is unrestricted.

Both modes reject duplicate or unknown IDs. Required relays must be
active, allowed and able to transit. With `ViaAny`, one eligible choice
suffices. An impossible constraint, including too few hops, yields an
empty set with `InvalidVia` true and a displayable reason in `Why[0]`.
For a valid via demand with no measured route, `InvalidVia` is false and
the reason is `unreachable`. Before measurements arrive, `ViaAll` plans
probes from the source to each required relay, between every pair of
required relays, and from each relay to the destination.

## Pins and recovery

Use `Demand.Pin` to require an ordered sequence of adjacent nodes. An
endpoint in that sequence trims the part outside the trip. The first
candidate follows the pin whenever possible, including before the first
measurement. `PathSet.Pinned` identifies that candidate and `PreferFirst`
keeps it first for all classes. Set `PinStrict` to forbid alternatives.
An unavailable strict pin returns an empty set with diagnostic `pin_down`.
The pin and every alternative must satisfy both `Via` and `Allow`.
A strict pin that omits required visits gives an `InvalidVia` diagnostic.
Only an edge with no recorded measurement may bootstrap a pin. Expired
reports require a fresh successful measurement before that edge is usable.

For recovery from an outage, pass comparable per-link round trips with
`LinkMeas.ProbeRTTus` and `LinkMeas.ProbeAt` and recompute when they
change. For example, a successful probe can be reported with
`route.LinkMeas{Up: true, At: nowMS, ProbeAt: probeMS, ProbeRTTus: 4000}`.
Each round needs a new observation for every hop on both paths. It compares
the probed round trips together with fees, exhausted quotas and bias, so a
fallback whose quota is spent gives way even to a slower path.
`PathSet.PreferFirst` carries the recovery decision to consumers that
order candidates by flow class.

Links that went down together return one after another. To use the first
complete path before all of them are in, compute with `Inputs.Interim`:
its pick only stands in, and the next computation without `Interim`
compares all usable paths with no hysteresis in its favor. A path lost to
an outage has no advantage in that comparison either; if it is still down
or loses half its packets by then, it stays a recovery candidate.

## Simulator

Install the simulator with Go:

```sh
go install github.com/djylb/pathcost/cmd/pathsim@latest
```

To install from a checkout, run `go install .` in [`cmd/pathsim`](cmd/pathsim).
Run it with a scenario or a probe trace:

```sh
pathsim scenario.json
pathsim -json scenario.json           # JSON lines
pathsim -replay trace.txt              # lines: <ms> <rtt_ms>|lost
```

A scenario lists nodes (transit, bias, unit prices, quota), pair
overrides (`auto`/`must`/`forbid`, bias, exhausted), link measurements,
demands (none: every pair) and timed measurement changes; the output is
the candidate paths with their costs per class and every switch of a
first path.

A demand such as `{"src":1,"dst":4,"via":[2,3],"via_mode":"all"}`
requires both relays. Set `max_hops` to at least 3 for this example.
Use `"via_mode":"any"` or omit the mode for interchangeable relays.
The simulator includes the mode in path and switch events and reports
a no-path diagnostic in `reason` when available.

The scenario's `switch` object accepts `gain_pct` and `hold`. Zero selects
the default for either field.

Replay timestamps are nonnegative integer milliseconds. Each RTT is in
milliseconds and must be at least one nanosecond (`0.000001` ms). Use `lost` for
a missing probe response.

## License

[Apache-2.0](LICENSE)
