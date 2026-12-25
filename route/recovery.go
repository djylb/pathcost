package route

import (
	"fmt"
	"slices"

	"github.com/djylb/pathcost"
)

// Allow for staggered peer probes while bounding the age of a round.
const recoveryProbeAgePeriods = 2

// recovery is the evidence for returning to the path that failed.
// Each hop on both paths must have a new observation to complete a round.
type recovery struct {
	alternative pendingSwitch
	rounds      uint64
	samples     []int64
}

// recover handles a first path lost to an outage, preserving its identity
// even when it drops out of the candidate set or no fallback is available.
// Once the path in use is gone too, or while there is none, a usable lost
// path competes by cost, and one that is only available (heavy loss) is a
// last resort. While a path is in use, the rounds judge the lost one by its
// probed round trips and the configured terms (fee, exhaustion, bias): the
// measured loss still holds the outage.
func (g *graph) recover(d Demand, old PathSet, p pendingSwitch, rebuild bool) (PathSet, pendingSwitch, bool) {
	current, p, usable, recovering := g.startRecovery(d, old, p)
	if !recovering {
		return PathSet{}, p, false
	}
	available := g.pathUp(d.Src, p.hops, true)
	if !available {
		p.since, p.recovery = g.in.Now, &recovery{alternative: p.recovery.alternative}
	}

	if !usable {
		if g.pathUp(d.Src, p.hops, false) {
			// No path in use is left, so the lost one competes by cost.
			return PathSet{}, pendingSwitch{}, false
		}
		winners := g.winners(d)
		if available && winners[pathcost.Interactive] == nil {
			ps := g.recoveredSet(d, p.hops, "recovered: previous path available while no path is usable")
			return ps, pendingSwitch{}, true
		}
		ps := g.candidates(d, nil, winners)
		ps.PreferFirst = len(ps.Paths) > 0
		p.recovery = &recovery{}
		return ps, p, true
	}

	if available {
		var ready bool
		p, ready = g.recoveryRound(d.Src, current, p)
		if ready {
			ps := g.recoveredSet(d, p.hops, fmt.Sprintf("recovered: at least %d%% cheaper by probed RTT, fee and bias for %d new probe rounds", g.in.Topo.Switch.GainPct, g.in.Topo.Switch.Hold))
			return ps, pendingSwitch{}, true
		}
	}
	if !rebuild {
		// Probe evidence can change without changing any effective link.
		return old, p, true
	}
	ps, p := g.rebuildRecovery(d, current, old, p)
	return ps, p, true
}

func (g *graph) startRecovery(d Demand, old PathSet, p pendingSwitch) ([]NodeID, pendingSwitch, bool, bool) {
	var current []NodeID
	if len(old.Paths) > 0 {
		current = old.Paths[0].Hops
	}
	allowed := g.pathAllowed(d, current)
	usable := allowed && g.pathUp(d.Src, current, true)
	if p.recovery == nil {
		if usable || !allowed {
			return current, p, usable, false
		}
		p = pendingSwitch{hops: current, since: g.in.Now, recovery: &recovery{}}
	} else if !g.pathAllowed(d, p.hops) {
		return current, pendingSwitch{}, usable, false
	}
	return current, p, usable, true
}

func (g *graph) rebuildRecovery(d Demand, current []NodeID, old PathSet, p pendingSwitch) (PathSet, pendingSwitch) {
	g.excluded = p.hops
	ps, alt := g.pathSet(d, old, p.recovery.alternative)
	g.excluded = nil
	ps = g.withLost(d, ps, p.hops)
	r := *p.recovery
	if len(ps.Paths) == 0 || !slices.Equal(current, ps.Paths[0].Hops) {
		r.samples = nil
		r.rounds = 0
	}
	r.alternative = alt
	p.recovery = &r
	return ps, p
}

// withLost adds the usable lost path as the last alternative, so a fallback
// that breaks leaves a way before the next computation. A set ordered by
// class cost could put it first without its rounds, so it stays out there.
func (g *graph) withLost(d Demand, ps PathSet, lost []NodeID) PathSet {
	if !ps.PreferFirst || len(ps.Paths) >= g.in.Topo.Candidates || !g.pathUp(d.Src, lost, false) {
		return ps
	}
	p := g.interactivePath(d.Src, lost)
	p.priceOtherClasses()
	ps.Paths = append(ps.Paths, p)
	ps.Why = append(ps.Why, "recovering: previous path, last until its probe rounds")
	return ps
}

func (g *graph) recoveredSet(d Demand, hops []NodeID, why string) PathSet {
	winners := g.winners(d)
	ps := g.candidates(d, g.retained(d.Src, hops, winners), winners)
	ps.Why[0], ps.PreferFirst = why, true
	return ps
}

func (g *graph) recoveryRound(src NodeID, current []NodeID, p pendingSwitch) (pendingSwitch, bool) {
	r := *p.recovery
	stamps := make([]int64, 0, len(p.hops)+len(current))
	cand, stamps := g.probedPath(src, p.hops, p.since, stamps)
	cur, stamps := g.probedPath(src, current, p.since, stamps)
	if cand == 0 || cur == 0 {
		r.rounds = 0
		p.recovery = &r
		return p, false
	}
	for i, at := range r.samples {
		if stamps[i] <= at {
			return p, false
		}
		if stamps[i]-at > boundedPeriods(g.in.Topo.ProbeIntervalMS, recoveryProbeAgePeriods) {
			r.rounds = 0
		}
	}
	r.samples = stamps
	if g.in.Topo.Switch.Better(cand, cur) {
		r.rounds++
	} else {
		r.rounds = 0
	}
	p.recovery = &r
	return p, r.rounds >= g.in.Topo.Switch.Hold
}

// probedPath prices hops by per-hop round trips made with the same
// measurement method and by the configured terms of each link, which no
// outage distorts. A failed, stale or pre-outage observation invalidates
// the path.
func (g *graph) probedPath(src NodeID, hops []NodeID, since int64, stamps []int64) (uint64, []int64) {
	links := g.pathLinks(src, hops)
	for i, n := range hops {
		var latest LinkMeas
		for _, m := range g.in.Links[MakeEdge(src, n)] {
			if !g.in.fresh(m) || m.ProbeAt <= since || m.ProbeAt > g.in.Now || g.in.Now-m.ProbeAt > boundedPeriods(g.in.Topo.ProbeIntervalMS, recoveryProbeAgePeriods) {
				continue
			}
			if m.ProbeAt > latest.ProbeAt {
				latest = m
			}
		}
		if !latest.Up || latest.ProbeRTTus == 0 {
			return 0, stamps
		}
		links[i] = pathcost.Link{RTTus: latest.ProbeRTTus, Fee: links[i].Fee, BiasUs: links[i].BiasUs}
		stamps = append(stamps, latest.ProbeAt)
		src = n
	}
	return pathcost.Path(links, pathcost.Interactive), stamps
}
