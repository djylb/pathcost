package route

import (
	"fmt"
	"slices"
)

func sortedVia(via []NodeID) []NodeID {
	if len(via) == 0 {
		return nil
	}
	if len(via) > 1 && !slices.IsSorted(via) {
		via = slices.Clone(via)
		slices.Sort(via)
	}
	return via
}

func (d Demand) endpoint(v NodeID) bool {
	return v == d.Src || v == d.Dst
}

// viaNeeded counts required intermediate visits after crediting both endpoints.
func (d Demand) viaNeeded() int {
	needed := len(d.Via)
	for _, v := range d.Via {
		if d.endpoint(v) {
			if d.ViaMode == ViaAny {
				return 0
			}
			needed--
		}
	}
	if d.ViaMode == ViaAny {
		return min(needed, 1)
	}
	return needed
}

// visitsVia also accepts a pin span with both endpoints omitted.
func (d Demand) visitsVia(hops []NodeID) bool {
	needed := d.viaNeeded()
	for _, v := range d.Via {
		if needed == 0 {
			break
		}
		if !d.endpoint(v) && slices.Contains(hops, v) {
			needed--
		}
	}
	return needed == 0
}

// viaProblem checks structural constraints independently of link reports.
// Search and probe planning both reject an impossible demand.
func (g *graph) viaProblem(d Demand) string {
	if d.ViaMode != ViaAny && d.ViaMode != ViaAll {
		return fmt.Sprintf("unknown via mode %d", d.ViaMode)
	}
	if len(d.Via) == 0 {
		return ""
	}
	if reason := g.viaNodesProblem(d); reason != "" {
		return reason
	}
	if needed := d.viaNeeded(); needed >= g.in.Topo.MaxHops {
		return fmt.Sprintf("need %d intermediate visits but the hop limit permits %d", needed, g.in.Topo.MaxHops-1)
	}
	if len(d.Pin) > 0 && d.PinStrict {
		if span, ok := d.pinSpan(); ok && !d.visitsVia(span) {
			return "strict pin omits required via nodes"
		}
	}
	return ""
}

func (g *graph) viaNodesProblem(d Demand) string {
	via := sortedVia(d.Via)
	var eligible bool
	for i, v := range via {
		if i > 0 && via[i-1] == v {
			return fmt.Sprintf("duplicate via node %d", v)
		}
		n, ok := g.in.Topo.Nodes[v]
		if !ok {
			return fmt.Sprintf("unknown via node %d", v)
		}
		endpoint := d.endpoint(v)
		if d.ViaMode == ViaAny && !endpoint {
			eligible = eligible || g.transit(v)
			continue
		}
		if problem := g.viaNodeProblem(n, v, endpoint); problem != "" {
			return problem
		}
		eligible = true
	}
	if !eligible {
		return "no via node is an allowed active relay"
	}
	return ""
}

func (g *graph) viaNodeProblem(n Node, v NodeID, endpoint bool) string {
	switch {
	case !g.allowed(v):
		return fmt.Sprintf("via node %d is excluded", v)
	case !n.Active:
		return fmt.Sprintf("via node %d is inactive", v)
	case !endpoint && !n.Transit:
		return fmt.Sprintf("via node %d cannot transit", v)
	default:
		return ""
	}
}
