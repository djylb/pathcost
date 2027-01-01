package route

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/djylb/pathcost"
)

// A prefix trie excludes alternatives already selected for this demand.
type pathPrefix struct {
	next map[NodeID]*pathPrefix
}

// shortest is the hop-bounded lexicographic shortest path outside selected:
// weight (edges shared with used, cost), ties by fewer hops, then the
// smaller node id sequence. Middle hops must be transit nodes.
// Only paths satisfying the demand compete for a slot.
func (g *graph) shortest(d Demand, pin []NodeID, used map[Edge]struct{}, selected *pathPrefix, allClasses bool) [3]*Path {
	if d.Src == d.Dst {
		return [3]*Path{}
	}
	search := pathSearch{graph: g, src: d.Src, dst: d.Dst, via: d.Via, pin: pin, used: used, allClasses: allClasses}
	search.visit(d.Src, nil, d.viaNeeded(), 0, selected)
	if p := search.winners[pathcost.Interactive]; !allClasses && p != nil {
		p.priceOtherClasses()
	}
	return search.winners
}

type pathSearch struct {
	graph      *graph
	src, dst   NodeID
	via        []NodeID
	pin        []NodeID // len(hops) indexes the next required node
	used       map[Edge]struct{}
	winners    [3]*Path
	costs      [3]uint64
	bestShared int
	allClasses bool
}

func (s *pathSearch) visit(node NodeID, hops []NodeID, remaining, shared int, prefix *pathPrefix) {
	if node == s.dst {
		if remaining == 0 && prefix == nil {
			s.save(hops, shared)
		}
		return
	}
	if remaining > 0 {
		remaining = s.afterVisit(node, remaining)
		if remaining >= s.graph.in.Topo.MaxHops-len(hops) {
			return
		}
	}
	for _, next := range s.nextHops(node, len(hops)) {
		if !s.graph.canVisit(next, s.src, s.dst, hops) {
			continue
		}
		n := sharedHops(shared, s.used, MakeEdge(node, next))
		if s.winners[pathcost.Interactive] != nil && n > s.bestShared {
			continue
		}
		s.visit(next, append(hops, next), remaining, n, prefix.child(next))
	}
}

// Simple paths visit each relay once. Both endpoints are already
// credited by viaNeeded, and the destination still costs one hop.
func (s *pathSearch) afterVisit(node NodeID, remaining int) int {
	if node != s.src && slices.Contains(s.via, node) {
		return remaining - 1
	}
	return remaining
}

func (s *pathSearch) save(hops []NodeID, shared int) {
	if slices.Equal(hops, s.graph.excluded) {
		return
	}
	p := s.graph.interactivePath(s.src, hops)
	if s.allClasses {
		p.priceOtherClasses()
	}
	var saved *Path
	for cls, cost := range [...]uint64{pathcost.Interactive: p.CostUs, pathcost.Bulk: p.BulkCostUs, pathcost.Realtime: p.RtCostUs} {
		if cost == 0 || !betterCandidate(hops, cost, shared, s.winners[cls], s.costs[cls], s.bestShared) {
			continue
		}
		if saved == nil {
			p.Hops = slices.Clone(hops)
			saved = new(p)
		}
		s.winners[cls], s.costs[cls] = saved, cost
	}
	s.bestShared = shared
}

func (p *pathPrefix) child(n NodeID) *pathPrefix {
	if p == nil {
		return nil
	}
	return p.next[n]
}

func sharedHops(shared int, used map[Edge]struct{}, e Edge) int {
	if _, ok := used[e]; ok {
		return shared + 1
	}
	return shared
}

func (g *graph) canVisit(next, src, dst NodeID, hops []NodeID) bool {
	return next != src && !slices.Contains(hops, next) && (next == dst || g.transit(next))
}

func (s *pathSearch) nextHops(node NodeID, hops int) []NodeID {
	g, dst := s.graph, s.dst
	limit := g.in.Topo.MaxHops
	if hops >= limit {
		return nil
	}
	if s.pin != nil {
		next := dst
		if hops < len(s.pin) {
			next = s.pin[hops]
		}
		if g.pinUsable(node, next) {
			return []NodeID{next}
		}
		return nil
	}
	if hops+1 == limit {
		if g.usable(MakeEdge(node, dst)) {
			return []NodeID{dst}
		}
		return nil
	}
	return g.adj[node]
}

func betterCandidate(hops []NodeID, cost uint64, shared int, best *Path, bestCost uint64, bestShared int) bool {
	if best == nil {
		return true
	}
	if shared != bestShared {
		return shared < bestShared
	}
	if cost != bestCost {
		return cost < bestCost
	}
	if len(hops) != len(best.Hops) {
		return len(hops) < len(best.Hops)
	}
	return slices.Compare(hops, best.Hops) < 0
}

func (g *graph) interactivePath(src NodeID, hops []NodeID) Path {
	ls := g.pathLinks(src, hops)
	return Path{Hops: hops, Links: ls, CostUs: pathcost.Path(ls, pathcost.Interactive)}
}

func (p *Path) priceOtherClasses() {
	p.BulkCostUs = pathcost.Path(p.Links, pathcost.Bulk)
	p.RtCostUs = pathcost.Path(p.Links, pathcost.Realtime)
}

// cands reserves the class winners before filling the remaining slots
// with alternatives that share as few edges as possible with those picked.
func (g *graph) cands(d Demand, pinned *Path, winners [3]*Path, explicit bool) ([]Path, []string) {
	src := d.Src
	limit := g.in.Topo.Candidates
	if explicit && d.PinStrict {
		limit = 1
	}
	out, why, fill := reserveWinners(limit, pinned, winners, explicit)
	if !fill {
		return out, why
	}

	used := map[Edge]struct{}{}
	selected := &pathPrefix{}
	for _, p := range out {
		selected.record(src, p.Hops, used)
	}
	for len(out) < limit {
		p := g.shortest(d, nil, used, selected, false)[pathcost.Interactive]
		if p == nil {
			break
		}
		shared := selected.record(src, p.Hops, used)
		out = append(out, *p)
		why = append(why, fmt.Sprintf("diverse shared=%d", shared))
	}
	return out, why
}

// winnerClasses is the order in which class winners fill the candidates.
func winnerClasses() [3]struct {
	cls pathcost.Class
	why string
} {
	return [...]struct {
		cls pathcost.Class
		why string
	}{
		{pathcost.Interactive, "shortest"},
		{pathcost.Realtime, "realtime: cheapest for datagram flows"},
		{pathcost.Bulk, "bulk: cheapest for bulk flows"},
	}
}

// pinnedEntry is the first candidate for a kept or explicitly pinned path.
func pinnedEntry(pinned *Path, explicit bool) ([]Path, []string) {
	if pinned.BulkCostUs == 0 {
		pinned.priceOtherClasses()
	}
	why := "kept: switch threshold or hold pending"
	if explicit {
		why = "pinned"
	}
	return []Path{*pinned}, []string{why}
}

func reserveWinners(limit int, pinned *Path, winners [3]*Path, explicit bool) ([]Path, []string, bool) {
	var out []Path
	var why []string
	skipInteractive := false
	if pinned != nil {
		out, why = pinnedEntry(pinned, explicit)
		if limit == 1 {
			return out, why, false
		}
		skipInteractive = !explicit
	}
	for _, x := range winnerClasses() {
		if skipInteractive && x.cls == pathcost.Interactive {
			continue
		}
		p := winners[x.cls]
		if p == nil {
			return out, why, false
		}
		if slices.ContainsFunc(out, func(o Path) bool { return slices.Equal(o.Hops, p.Hops) }) {
			continue
		}
		out, why = append(out, *p), append(why, x.why)
		if len(out) == limit {
			return out, why, false
		}
	}

	return out, why, true
}

func (p *pathPrefix) record(src NodeID, hops []NodeID, used map[Edge]struct{}) int {
	shared := 0
	from, prefix := src, p
	for _, hop := range hops {
		e := MakeEdge(from, hop)
		if _, ok := used[e]; ok {
			shared++
		}
		used[e] = struct{}{}
		if prefix.next == nil {
			prefix.next = map[NodeID]*pathPrefix{}
		}
		if prefix.next[hop] == nil {
			prefix.next[hop] = &pathPrefix{}
		}
		from, prefix = hop, prefix.next[hop]
	}
	return shared
}

// Compute calculates a read-only snapshot. Pass full after structural changes.
// The second result identifies sources with changed probe lists or unequal
// path sets under [PathSet.Equal]. A diagnostic-only change to Why is ignored.
// A changed effective link may introduce a new path for any demand.
func Compute(in Inputs, prev *PathTable, full bool) (*PathTable, map[NodeID]struct{}) {
	topo := in.Topo.Norm()
	in.Topo = &topo
	in.Now = max(in.Now, 0)
	g := buildGraph(in)
	changed := g.changedEdges(prev, full)
	out := &PathTable{offline: maps.Clone(in.Offline), BySrc: map[NodeID][]PathSet{}, used: g.edges, pending: map[string]pendingSwitch{}, provisional: map[string]struct{}{}}
	presenceChanged := prev != nil && !maps.Equal(prev.offline, in.Offline)
	for _, d := range in.Topo.Demand {
		if d.Src == d.Dst {
			continue
		}
		g.computeDemand(d, prev, out, full || prev == nil || presenceChanged && len(d.Pin) > 0, changed)
	}
	var bad map[Edge]int64
	if prev != nil {
		bad = prev.badSince
	}
	out.Probe, out.badSince = g.probe(bad, out)
	return out, out.publish(prev)
}

func (g *graph) changedEdges(prev *PathTable, full bool) map[Edge]struct{} {
	// An interior edge can open a path for any demand. Compare effective
	// directed links so expiration and carrier changes need no caller hint.
	if prev == nil || full {
		return nil
	}
	changed := maps.Clone(g.in.Changed)
	for _, states := range []map[Edge]EdgeState{prev.used, g.edges} {
		for e := range states {
			if prev.used[e] == g.edges[e] {
				continue
			}
			if changed == nil {
				changed = map[Edge]struct{}{}
			}
			changed[e] = struct{}{}
		}
	}
	return changed
}

func (g *graph) constrain(d Demand) {
	g.allow = d.Allow
	g.offline = nil
	if len(d.Pin) > 0 {
		g.offline = g.in.Offline
	}
}

func (g *graph) computeDemand(d Demand, prev, out *PathTable, full bool, changed map[Edge]struct{}) {
	p, waiting := prev.pendingFor(d)
	g.constrain(d)
	provisional := prev.isProvisional(d)
	settling := provisional && !g.in.Interim
	rebuild := full || settling || g.demandChanged(d, p, waiting, changed)
	if !rebuild && p.recovery == nil {
		out.carry(d, prev, g.in.Topo.holdMS())
		return
	}
	old := g.current(d, prev)
	picked := provisional || !g.firstUp(d, old)
	first := g.selectPaths(d, old, p, out, rebuild)
	if picked && g.standsIn(d, first) {
		out.provisional[d.key()] = struct{}{}
	}
}

// carry takes over what prev holds for d, as nothing changed for it.
func (t *PathTable) carry(d Demand, prev *PathTable, hold int64) {
	old, _ := prev.SetOf(d)
	t.addPathSet(d.Src, old)
	if p, waiting := prev.pendingFor(d); waiting {
		t.wait(d.key(), p, hold)
	}
	if prev.isProvisional(d) {
		t.provisional[d.key()] = struct{}{}
	}
}

// current is the set of d that a new selection starts from. While a pick
// stands in and there is a usable path, the pick is made anew from none.
func (g *graph) current(d Demand, prev *PathTable) PathSet {
	if prev.isProvisional(d) && g.winners(d)[pathcost.Interactive] != nil {
		return PathSet{}
	}
	old, _ := prev.SetOf(d)
	return old
}

// standsIn reports a newly picked first path that a later computation
// settles: an interim pick, or a lossy last resort.
func (g *graph) standsIn(d Demand, first []NodeID) bool {
	return first != nil && (g.in.Interim || !g.pathUp(d.Src, first, false))
}

func (t *PathTable) isProvisional(d Demand) bool {
	if t == nil || len(t.provisional) == 0 {
		return false
	}
	_, ok := t.provisional[d.key()]
	return ok
}

// firstUp reports a current first path that d may use and that is available.
func (g *graph) firstUp(d Demand, old PathSet) bool {
	return len(old.Paths) > 0 && g.pathAllowed(d, old.Paths[0].Hops) && g.pathUp(d.Src, old.Paths[0].Hops, true)
}

// selectPaths publishes the set of d. It returns the hops of the first path,
// or nil when there is none or a pin set it.
func (g *graph) selectPaths(d Demand, old PathSet, p pendingSwitch, out *PathTable, rebuild bool) []NodeID {
	if reason := g.viaProblem(d); reason != "" {
		ps := d.set().Clone()
		ps.InvalidVia, ps.Why = true, []string{reason}
		out.addPathSet(d.Src, ps)
		return nil
	}
	if len(d.Pin) > 0 {
		if g.computePinned(d, out) {
			return nil
		}
		if old.Pinned {
			old = PathSet{}
		}
	}
	if !g.allowed(d.Src) || !g.allowed(d.Dst) {
		return nil
	}
	ps := g.updateDemand(d, old, p, out, rebuild)
	out.addPathSet(d.Src, ps)
	if len(ps.Paths) == 0 {
		return nil
	}
	return ps.Paths[0].Hops
}

// pinFirst is the path following d's pin, or nil when the pin is unavailable.
func (g *graph) pinFirst(d Demand) *Path {
	span, ok := d.pinSpan()
	if !ok || !g.activeAllowed(d.Src) || !g.activeAllowed(d.Dst) {
		return nil
	}
	return g.shortest(d, span, nil, nil, false)[pathcost.Interactive]
}

// computePinned publishes the set of an explicit pin and reports whether it
// did. An explicit choice takes precedence over hysteresis and recovery.
// When it fails and is not strict, recovery applies only among ordinary
// alternatives, so false sends the caller to the ordinary search.
func (g *graph) computePinned(d Demand, out *PathTable) bool {
	first := g.pinFirst(d)
	if first == nil && !d.PinStrict {
		return false
	}
	var winners [3]*Path
	if !d.PinStrict && g.in.Topo.Candidates > 1 {
		winners = g.winners(d)
	}
	ps := d.set().Clone()
	ps.Paths, ps.Why = g.cands(d, first, winners, true)
	ps.Pinned, ps.PreferFirst = first != nil, first != nil
	if first == nil {
		ps.Why = []string{"pin_down"}
	}
	out.addPathSet(d.Src, ps)
	return true
}

func (g *graph) demandChanged(d Demand, p pendingSwitch, waiting bool, changed map[Edge]struct{}) bool {
	recovering := p.recovery != nil
	due := waiting && !recovering && g.in.Now-p.since >= g.in.Topo.holdMS()
	return due || g.affected(d, changed) || recovering && len(p.recovery.alternative.hops) > 0
}

func (t *PathTable) addPathSet(src NodeID, ps PathSet) {
	if len(ps.Paths) == 0 && len(ps.Via) > 0 && len(ps.Why) == 0 {
		ps.Why = []string{"unreachable"}
	}
	if len(ps.Paths) > 0 || len(ps.Pin) > 0 || len(ps.Why) > 0 {
		t.BySrc[src] = append(t.BySrc[src], ps)
	}
}

func (g *graph) updateDemand(d Demand, old PathSet, p pendingSwitch, out *PathTable, rebuild bool) PathSet {
	ps, p, recovering := g.recover(d, old, p, rebuild)
	hold := g.in.Topo.holdMS()
	if !recovering {
		ps, p = g.pathSet(d, old, p)
		if len(p.hops) > 0 {
			out.wait(d.key(), p, hold)
		}
		return ps
	}
	if p.recovery != nil {
		out.pending[d.key()] = p
		if q := p.recovery.alternative; len(q.hops) > 0 {
			out.recheck(q, hold)
		}
	}
	return ps
}

func (t *PathTable) publish(prev *PathTable) map[NodeID]struct{} {
	dirty := map[NodeID]struct{}{}
	if prev == nil {
		for s := range t.BySrc {
			dirty[s] = struct{}{}
		}
		for s := range t.Probe {
			dirty[s] = struct{}{}
		}
		t.Gen = 1
		return dirty
	}
	markChangedSources(dirty, t.BySrc, prev.BySrc, func(a, b []PathSet) bool { return slices.EqualFunc(a, b, PathSet.Equal) })
	markChangedSources(dirty, t.Probe, prev.Probe, slices.Equal[[]NodeID])
	t.Gen = prev.Gen
	if len(dirty) > 0 {
		t.Gen++
	}
	return dirty
}

func markChangedSources[S any](dirty map[NodeID]struct{}, current, previous map[NodeID]S, equal func(S, S) bool) {
	for _, m := range []map[NodeID]S{current, previous} {
		for src := range m {
			if !equal(current[src], previous[src]) {
				dirty[src] = struct{}{}
			}
		}
	}
}

// A simple path containing e needs a hop for e and at least one more
// for each endpoint of the demand outside e. Interior vertices must
// be permitted transit nodes even if the edge has just disappeared.
func (g *graph) affected(d Demand, changed map[Edge]struct{}) bool {
edges:
	for e := range changed {
		if !g.allowed(e.A) || !g.allowed(e.B) {
			continue
		}
		hops := 1
		for _, n := range [2]NodeID{e.A, e.B} {
			if n != d.Src && n != d.Dst {
				if !g.transit(n) {
					continue edges
				}
				hops++
			}
		}
		if hops <= g.in.Topo.MaxHops {
			return true
		}
	}
	return false
}

// pendingFor avoids building keys when there are no pending switches.
func (t *PathTable) pendingFor(d Demand) (pendingSwitch, bool) {
	if t == nil || len(t.pending) == 0 {
		return pendingSwitch{}, false
	}
	p, ok := t.pending[d.key()]
	return p, ok
}

func (t *PathTable) wait(key string, p pendingSwitch, hold int64) {
	t.pending[key] = p
	t.recheck(p, hold)
}
func (t *PathTable) recheck(p pendingSwitch, hold int64) {
	if hold > math.MaxInt64-p.since {
		return
	}
	if at := p.since + hold; t.Recheck == 0 || at < t.Recheck {
		t.Recheck = at
	}
}

// Equal compares published paths, constraints and selection policy. Why is diagnostic.
func (s PathSet) Equal(other PathSet) bool {
	s.Via, other.Via = sortedVia(s.Via), sortedVia(other.Via)
	if cmpSet(s, other) != 0 || s.InvalidVia != other.InvalidVia || s.Pinned != other.Pinned || s.PreferFirst != other.PreferFirst {
		return false
	}
	return slices.EqualFunc(s.Paths, other.Paths, func(x, y Path) bool {
		return slices.Equal(x.Links, y.Links) && x.CostUs == y.CostUs && x.BulkCostUs == y.BulkCostUs && x.RtCostUs == y.RtCostUs && slices.Equal(x.Hops, y.Hops)
	})
}

func (g *graph) winners(d Demand) [3]*Path {
	return g.shortest(d, nil, nil, nil, g.in.Topo.Candidates > 1)
}
func (g *graph) candidates(d Demand, pinned *Path, winners [3]*Path) PathSet {
	paths, why := g.cands(d, pinned, winners, false)
	ps := d.set().Clone()
	ps.Paths, ps.Why = paths, why
	return ps
}

// Reuse the search result when the retained path also won a class.
func (g *graph) retained(src NodeID, hops []NodeID, winners [3]*Path) *Path {
	for _, p := range winners {
		if p != nil && slices.Equal(p.Hops, hops) {
			return p
		}
	}
	return new(g.interactivePath(src, hops))
}

// pathSet applies the cost hysteresis to ordinary path changes.
func (g *graph) pathSet(d Demand, old PathSet, p pendingSwitch) (PathSet, pendingSwitch) {
	winners := g.winners(d)
	build := func(pinned *Path) PathSet { return g.candidates(d, pinned, winners) }
	best := winners[pathcost.Interactive]
	if len(old.Paths) == 0 {
		return build(nil), pendingSwitch{}
	}
	current := old.Paths[0].Hops
	if !g.pathAllowed(d, current) || !g.pathUp(d.Src, current, old.PreferFirst) {
		return build(nil), pendingSwitch{}
	}
	if best == nil {
		ps := build(g.retained(d.Src, current, winners))
		ps.Why[0], ps.PreferFirst = "kept: previous path still available", true
		return ps, pendingSwitch{}
	}
	if slices.Equal(current, best.Hops) {
		ps := build(nil)
		ps.PreferFirst = old.PreferFirst
		return ps, pendingSwitch{}
	}
	pinned := g.retained(d.Src, current, winners)
	oc := pathcost.Least(pinned.Links, pathcost.Interactive)
	var pending pendingSwitch
	if g.in.Topo.Switch.Better(best.CostUs, oc) {
		if !slices.Equal(p.hops, best.Hops) {
			p = pendingSwitch{hops: best.Hops, since: g.in.Now}
		}
		if g.in.Now-p.since >= g.in.Topo.holdMS() {
			ps := build(nil)
			ps.Why[0] = fmt.Sprintf("shortest: %d%% cheaper than the previous first for %d ms", percentScale-best.CostUs*percentScale/max(oc, 1), g.in.Now-p.since)
			return ps, pendingSwitch{}
		}
		pending = p
	}
	ps := build(pinned)
	ps.PreferFirst = old.PreferFirst
	return ps, pending
}

// relayWindow is how many probe intervals one relay of a usable pair is
// measured before the next takes its turn (a probe budget).
const relayWindow = 10

const percentScale = 100

// probe plans the pairs needed by demands and must links. An unusable
// pair adds relay probes after one interval, lowest load first. A pair
// wanted both ways is probed by the lower ID only.
func (g *graph) probe(prevBad map[Edge]int64, paths *PathTable) (map[NodeID][]NodeID, map[Edge]int64) {
	t := g.in.Topo
	want := map[[2]NodeID]bool{}
	add := func(a, b NodeID) {
		if a != b {
			want[[2]NodeID{a, b}] = true
		}
	}
	relays := sortedRelays(t)
	bad := map[Edge]int64{}
	plan := func(s, d NodeID) {
		g.planPair(s, d, relays, prevBad, bad, add)
	}
	for _, d := range t.Demand {
		g.planDemand(d, plan)
	}
	g.constrain(Demand{})
	for e, c := range t.Cover {
		if c.Mode == LinkMust {
			plan(e.A, e.B)
		}
	}
	if len(paths.pending) > 0 {
		addRecoveryProbes(t.Demand, paths, add)
	}
	return probeLists(t.Cover, want), bad
}

func (g *graph) planDemand(d Demand, plan func(NodeID, NodeID)) {
	g.constrain(d)
	if !g.activeAllowed(d.Src) || !g.activeAllowed(d.Dst) || d.Src == d.Dst {
		return
	}
	if g.viaProblem(d) != "" {
		return
	}
	if len(d.Pin) > 0 {
		planPin(d, plan)
		if d.PinStrict {
			return
		}
	}
	if d.ViaMode == ViaAny || d.viaNeeded() == 0 {
		plan(d.Src, d.Dst)
	}
	g.planVia(d, plan)
}

// planPin plans every link of the pinned span, ending at the destination.
func planPin(d Demand, plan func(NodeID, NodeID)) {
	span, valid := d.pinSpan()
	if !valid || !d.visitsVia(span) {
		return
	}
	prev := d.Src
	for _, n := range span {
		plan(prev, n)
		prev = n
	}
	plan(prev, d.Dst)
}

// Every pair of required relays could be consecutive in either order.
// One measurement covers both directions.
func (g *graph) planVia(d Demand, plan func(NodeID, NodeID)) {
	for _, v := range d.Via {
		if d.endpoint(v) || !g.transit(v) {
			continue
		}
		plan(d.Src, v)
		plan(v, d.Dst)
		if d.ViaMode == ViaAll {
			for _, w := range d.Via {
				if v < w && !d.endpoint(w) {
					plan(v, w)
				}
			}
		}
	}
}

func probeLists(cover map[Edge]Cover, want map[[2]NodeID]bool) map[NodeID][]NodeID {
	out := map[NodeID][]NodeID{}
	for p := range want {
		a, b := p[0], p[1]
		if want[[2]NodeID{b, a}] && b < a {
			continue // both ways: the lower id measures
		}
		if cover[MakeEdge(a, b)].Mode == LinkForbid {
			continue
		}
		out[a] = append(out[a], b)
	}
	for a := range out {
		slices.Sort(out[a])
	}
	return out
}

func sortedRelays(t *Topo) []Node {
	var relays []Node
	for _, n := range t.Nodes {
		if n.Active && n.Transit {
			relays = append(relays, n)
		}
	}
	slices.SortFunc(relays, func(a, b Node) int {
		if c := cmp.Compare(a.Load, b.Load); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return relays
}

func (g *graph) usableRelays(relays []Node, s, d NodeID) []Node {
	t := g.in.Topo
	var out []Node
	for _, r := range relays {
		if g.allowed(r.ID) && r.ID != s && r.ID != d && t.Cover[MakeEdge(s, r.ID)].Mode != LinkForbid && t.Cover[MakeEdge(r.ID, d)].Mode != LinkForbid {
			out = append(out, r)
		}
	}
	return out
}

func (g *graph) planPair(s, d NodeID, relays []Node, prevBad, bad map[Edge]int64, add func(NodeID, NodeID)) {
	t := g.in.Topo
	if s == d || !g.activeAllowed(s) || !g.activeAllowed(d) {
		return
	}
	add(s, d)
	e := MakeEdge(s, d)
	if g.usable(e) {
		// A usable pair still has its relay alternatives measured
		// one relay per pair per relayWindow, taking turns
		// by load order, so a better relay can be found without
		// probing every pair over every node.
		if rs := g.usableRelays(relays, s, d); len(rs) > 0 {
			r := rs[int((g.in.Now/t.ProbeIntervalMS/relayWindow)%int64(len(rs)))]
			add(s, r.ID)
			add(r.ID, d)
		}
		return
	}
	since, ok := prevBad[e]
	if !ok {
		since = g.in.Now
	}
	bad[e] = since
	if g.in.Now-since < t.ProbeIntervalMS {
		return
	}
	for i, r := range g.usableRelays(relays, s, d) {
		if i >= t.RelayProbe {
			break
		}
		add(s, r.ID)
		add(r.ID, d)
	}
}

func addRecoveryProbes(demands []Demand, paths *PathTable, add func(NodeID, NodeID)) {
	// Every hop of both paths needs comparable RTT while recovering.
	// Keep these pairs in the list even when ordinary relay probes rotate.
	for _, d := range demands {
		p := paths.pending[d.key()]
		if p.recovery == nil {
			continue
		}
		addPath := func(hops []NodeID) {
			src := d.Src
			for _, n := range hops {
				add(src, n)
				src = n
			}
		}
		addPath(p.hops)
		if ps, ok := paths.SetOf(d); ok && len(ps.Paths) > 0 {
			addPath(ps.Paths[0].Hops)
		}
	}
}

// holdMS is the hysteresis hold in ms.
func (t *Topo) holdMS() int64 {
	if t.Switch.Hold > math.MaxInt64 {
		return math.MaxInt64
	}
	period := t.HoldIntervalMS
	if period <= 0 {
		period = t.ProbeIntervalMS
	}
	return boundedPeriods(period, int64(t.Switch.Hold))
}
