package route

func (t *PathTable) PendingCountForTest() int { return len(t.pending) }
func (t *PathTable) BadCountForTest() int     { return len(t.badSince) }
func (t *PathTable) WaitingForTest(d Demand) bool {
	_, waiting := t.pending[d.key()]
	return waiting
}

func DemandKeyForTest(d Demand) string { return d.key() }
func HoldMSForTest(t *Topo) int64      { return t.holdMS() }

func CurrentPathForTest(in Inputs, d Demand, hops []NodeID) (uint64, bool) {
	g := buildGraph(in)
	return g.interactivePath(d.Src, hops).CostUs, g.pathAllowed(d.Src, hops, nil) && g.pathUp(d.Src, hops, false)
}
