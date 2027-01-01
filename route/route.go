package route

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/djylb/pathcost"
)

// NodeID is a node id. Ids order the tie-breaks, so equal inputs give
// equal outputs.
type NodeID int64

// Edge is an unordered node pair with A <= B.
type Edge struct{ A, B NodeID }

// MakeEdge is the edge of a and b in either order.
func MakeEdge(a, b NodeID) Edge {
	if a > b {
		a, b = b, a
	}
	return Edge{a, b}
}

// Other returns the opposite endpoint. It panics if n is outside e.
func (e Edge) Other(n NodeID) NodeID {
	if e.Side(n) == 0 {
		return e.B
	}
	return e.A
}

// Side returns the index of n's report in [LinkTable]: 0 for A, 1 for B.
// It panics if n is outside e.
func (e Edge) Side(n NodeID) int {
	switch n {
	case e.A:
		return 0
	case e.B:
		return 1
	default:
		panic("route: node is not an endpoint of the edge")
	}
}

// String formats the endpoint IDs as A-B.
func (e Edge) String() string {
	return strconv.FormatInt(int64(e.A), 10) + "-" + strconv.FormatInt(int64(e.B), 10)
}

// LinkMeas is one end's report of a link.
type LinkMeas struct {
	At int64 // the receive time, monotonic ms; 0: none

	// ProbeAt and ProbeRTTus are a round-trip observation with queueing,
	// separate from the cost estimate. ProbeAt uses the same clock as
	// Inputs.Now and stays fixed on refresh. Zero RTT at a nonzero
	// ProbeAt records a failed probe.
	ProbeAt    int64
	ProbeRTTus uint32
	// QueueUs is the measured queueing delay (the congestion term).
	QueueUs uint32
	// Carrier names the transport the measurement used ("" unknown);
	// diagnostics only, never a cost input.
	Carrier string
	// RateOutBps / RateInBps are the reporter's available rate towards
	// the peer / from it (bytes/s, 0 unknown).
	RateOutBps, RateInBps uint64
	// Uplink is the uplink of the peer the reporter dialled: the peer
	// end's uplink; "" when the reporter accepted (or dialled the peer's
	// default). The dialling end's own uplink is its default ("").
	Uplink  string
	RTTus   uint32 // smoothed by the reporter, queueing taken out
	LossPPM uint32
	Up      bool
	// NoDatagram: that transport has no unreliable datagrams (realtime
	// flows weigh its loss more, pathcost.RealtimeLossFactor).
	NoDatagram bool
	// RateOutFloor / RateInFloor: RateOutBps / RateInBps is only a lower
	// bound (pathcost.Link.RateFloor).
	RateOutFloor, RateInFloor bool
}

// LinkTable holds both ends' reports per edge: [0] from A, [1] from B.
type LinkTable map[Edge][2]LinkMeas

// UplinkFee is the fee of an uplink end for the bytes it sends (Out) and
// receives (In).
type UplinkFee struct{ In, Out pathcost.Fee }

// Node is one node of the topology.
type Node struct {
	ID NodeID
	// Load orders relay probe picks (lower first), such as a session count.
	Load int
	// BiasUs is added to every edge into the node.
	BiasUs int64
	// Fees are the node's uplink ends by name, "" the default uplink; an
	// uplink not listed costs nothing.
	Fees map[string]UplinkFee
	// Active: only active nodes are vertices.
	Active bool
	// Transit: the node may be a middle hop (only active ones are).
	Transit bool
}

// fee is the node end's fee of uplink name for bytes it sends (out) or
// receives.
func (n Node) fee(name string, out bool) pathcost.Fee {
	f := n.Fees[name]
	if out {
		return f.Out
	}
	return f.In
}

// LinkMode is a node pair's constraint.
type LinkMode uint8

// Link modes. The zero value is LinkAuto.
const (
	// LinkAuto includes the edge when measurements show it is usable.
	LinkAuto LinkMode = iota
	// LinkMust marks the pair for probing even when no demand uses it.
	LinkMust
	// LinkForbid excludes the pair from routing and probing.
	LinkForbid
)

// Cover is a node pair's override: the mode and the bias added to the
// pair's link cost.
type Cover struct {
	Mode   LinkMode
	BiasUs int64
}

// ViaMode specifies how a path must visit a demand's Via nodes.
type ViaMode uint8

const (
	// ViaAny accepts a path through at least one listed node.
	ViaAny ViaMode = iota
	// ViaAll requires every listed node, in any order.
	ViaAll
)

// Demand describes the paths to compute between two endpoints. A demand from
// a node to itself yields no route.
type Demand struct {
	Src, Dst NodeID
	// Via lists distinct nodes in any order. Both endpoints count as
	// visited. An empty list imposes no constraint. A list with an unknown
	// or repeated node, or one that cannot be met within the hop limit,
	// gives an empty set with InvalidVia. A relay it needs must be active,
	// allowed and able to transit; with ViaAny one such relay is enough.
	Via []NodeID
	// Allow is the set of nodes the path may use, ascending: every hop,
	// the source and destination included, is one of them; nil is no
	// limit.
	Allow []NodeID
	// Pin fixes the exact sequence of relays. Endpoints in Pin trim the
	// sequence. PinStrict disables ordinary alternatives. The first
	// candidate follows it whenever possible, also before the first
	// measurement; an edge whose reports expired needs a new one first. Pin
	// and alternatives must satisfy Via and Allow.
	Pin       []NodeID
	PinStrict bool
	ViaMode   ViaMode // defaults to ViaAny
}

// pinSpan returns the required intermediate nodes. A non-nil empty
// span requires a direct edge. A destination behind the source is invalid.
func (d Demand) pinSpan() ([]NodeID, bool) {
	if len(d.Pin) == 0 {
		return nil, true
	}
	start := slices.Index(d.Pin, d.Src) + 1
	end := slices.Index(d.Pin, d.Dst)
	if end < 0 {
		end = len(d.Pin)
	}
	if start > end {
		return nil, false
	}
	return d.Pin[start:end], true
}

// key identifies a demand in the table's pending switches.
func (d Demand) key() string {
	var b strings.Builder
	b.WriteString(strconv.FormatInt(int64(d.Src), 10))
	b.WriteByte(':')
	b.WriteString(strconv.FormatInt(int64(d.Dst), 10))
	if len(d.Via) > 0 {
		appendNodeKey(&b, 'v', sortedVia(d.Via))
	}
	if d.ViaMode != ViaAny {
		b.WriteByte('m')
		b.WriteString(strconv.Itoa(int(d.ViaMode)))
	}
	if d.Allow != nil {
		appendNodeKey(&b, 'a', d.Allow)
	}
	if len(d.Pin) > 0 {
		appendNodeKey(&b, 'p', d.Pin)
		if d.PinStrict {
			b.WriteByte('s')
		}
	}
	return b.String()
}

func appendNodeKey(b *strings.Builder, prefix byte, nodes []NodeID) {
	b.WriteByte(prefix)
	for i, n := range nodes {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.FormatInt(int64(n), 10))
	}
}

// Topo is the structural input: the vertices, the pair overrides, the
// demand and the settings. A change of any of it recomputes every
// demand. Zero settings take the defaults (Norm).
type Topo struct {
	Nodes  map[NodeID]Node
	Cover  map[Edge]Cover
	Demand []Demand // sorted by (Src, Dst, Via, ViaMode, Allow, Pin, PinStrict), unique (SortDemand)
	// MaxHops bounds the edges of a path. Candidates caps the paths per
	// demand. Fresh selection reserves distinct best paths in interactive,
	// realtime, bulk order before adding edge-diverse alternatives.
	// RelayProbe is how many relays an unusable demand pair is probed over.
	// ProbeIntervalMS is the measurement period.
	MaxHops, Candidates, RelayProbe int
	ProbeIntervalMS                 int64
	// HoldIntervalMS is the period Switch.Hold counts in, for paths whose
	// links report more often than ProbeIntervalMS. Zero or
	// less takes ProbeIntervalMS.
	HoldIntervalMS int64
	// Switch is the hysteresis of a first path's change (Hold in
	// periods of HoldIntervalMS). The table publishes effective links exactly,
	// including changes below Switch.PushPct.
	Switch pathcost.Hysteresis
	// Exhausted are the edges whose pair quota is used up: each costs
	// pathcost.Exhausted more, so new flows take them only without another
	// path.
	Exhausted map[Edge]struct{}
}

// Defaults of Topo.
const (
	DefaultMaxHops         = 2
	DefaultCandidates      = 3
	DefaultRelayProbe      = 4
	DefaultProbeIntervalMS = 60_000
	keepalivePeriods       = 5
	freshReportPeriods     = 3 * keepalivePeriods
)

// Norm returns a shallow copy with default settings filled in and Switch
// normalized. The maps and slices are shared with t.
func (t *Topo) Norm() Topo {
	n := *t
	if n.MaxHops <= 0 {
		n.MaxHops = DefaultMaxHops
	}
	if n.Candidates <= 0 {
		n.Candidates = DefaultCandidates
	}
	if n.RelayProbe <= 0 {
		n.RelayProbe = DefaultRelayProbe
	}
	n.ProbeIntervalMS = boundedPeriods(n.ProbeIntervalMS, 1)
	n.Switch = n.Switch.Norm()
	return n
}

func (in Inputs) fresh(m LinkMeas) bool {
	return m.At > 0 && m.At <= in.Now && in.Now-m.At <= boundedPeriods(in.Topo.ProbeIntervalMS, freshReportPeriods)
}

// KeepaliveMS is the longest a report stays without a refresh (5 ×
// the probe interval); a report older than 3 × it is not fresh.
func (t *Topo) KeepaliveMS() int64 { return boundedPeriods(t.ProbeIntervalMS, keepalivePeriods) }

func boundedPeriods(period, n int64) int64 {
	if period <= 0 {
		period = DefaultProbeIntervalMS
	}
	if period > math.MaxInt64/n {
		return math.MaxInt64
	}
	return period * n
}

// Equal reports the same structure (a full recompute is not needed).
func (t *Topo) Equal(o *Topo) bool {
	if t == nil || o == nil {
		return t == o
	}
	return t.sameSettings(o) &&
		maps.Equal(t.Exhausted, o.Exhausted) &&
		maps.EqualFunc(t.Nodes, o.Nodes, sameNode) &&
		maps.Equal(t.Cover, o.Cover) &&
		slices.EqualFunc(t.Demand, o.Demand, func(d, other Demand) bool {
			return d.Src == other.Src && cmpSet(d.set(), other.set()) == 0
		})
}

func (t *Topo) sameSettings(o *Topo) bool {
	return t.MaxHops == o.MaxHops && t.Candidates == o.Candidates && t.RelayProbe == o.RelayProbe &&
		t.ProbeIntervalMS == o.ProbeIntervalMS && t.HoldIntervalMS == o.HoldIntervalMS && t.Switch == o.Switch
}

func sameNode(n, m Node) bool {
	return n.ID == m.ID && n.Load == m.Load && n.Active == m.Active && n.Transit == m.Transit &&
		n.BiasUs == m.BiasUs && maps.Equal(n.Fees, m.Fees)
}

// SortDemand sorts and deduplicates ds in place, ordering each Via
// list without modifying its backing array. Duplicate nodes are kept
// for Compute to diagnose.
func SortDemand(ds []Demand) []Demand {
	for i := range ds {
		ds[i].Via = sortedVia(ds[i].Via)
	}
	slices.SortFunc(ds, func(a, b Demand) int {
		if c := cmp.Compare(a.Src, b.Src); c != 0 {
			return c
		}
		return cmpSet(a.set(), b.set())
	})
	return slices.CompactFunc(ds, func(a, b Demand) bool {
		return a.Src == b.Src && cmpSet(a.set(), b.set()) == 0
	})
}

// Inputs are one computation's inputs.
type Inputs struct {
	// Offline marks nodes known to be offline even before a pinned
	// segment has a measurement. Nil means no additional information.
	Offline map[NodeID]bool
	Topo    *Topo
	Links   LinkTable
	Now     int64 // nonnegative monotonic milliseconds; negative values use zero
	// Changed optionally marks edges for reconsideration. Compute detects effective link changes itself.
	Changed map[Edge]struct{}
	// Interim marks a computation made while links are still returning. A
	// first path it picks for a demand that had no usable one is
	// provisional: until a computation without Interim, every later pick
	// for that demand is made as if there were no current path, with no
	// hysteresis in its favor. A path lost to an outage before that stays
	// the recovery candidate until it is usable again.
	Interim bool
}

// Path is one candidate: the hops after the source, the last the
// destination (direct = [dst]), and its directed links for exact repricing.
type Path struct {
	Hops       []NodeID
	CostUs     uint64
	BulkCostUs uint64
	RtCostUs   uint64
	Links      []pathcost.Link // exact ordered segments for concatenation
}

// PathSet is the candidates of one demand in pick order.
type PathSet struct {
	Dst   NodeID
	Via   []NodeID
	Allow []NodeID
	Pin   []NodeID
	Paths []Path
	// Why gives one human-readable diagnostic per path in the same order.
	// For an empty set, Why holds a reason such as "pin_down" for an
	// unavailable strict pin or "unreachable" for a valid Via demand.
	// The text is unstable and must not be parsed.
	Why     []string
	ViaMode ViaMode
	// InvalidVia reports an impossible Via constraint. Why[0] explains it.
	InvalidVia bool
	PinStrict  bool
	// Pinned reports that the first candidate follows Pin.
	Pinned bool
	// PreferFirst applies the first path to all flow classes for a pin or after a
	// failure, until an ordinary cost-based switch replaces it.
	PreferFirst bool
}

// PathTable is a read-only snapshot of path sets by source, the peers
// each source probes, and the state carried into the next computation.
type PathTable struct {
	offline map[NodeID]bool
	BySrc   map[NodeID][]PathSet
	Probe   map[NodeID][]NodeID
	// Gen grows when Compute marks at least one source as changed.
	Gen uint64
	// Recheck is the earliest time (ms) a pending switch is due; 0: none.
	// The caller recomputes then.
	Recheck int64

	// badSince is when an edge of the demand closure was last seen
	// usable→not (or first wanted); the relay probes start one probe
	// interval later.
	badSince map[Edge]int64
	// used records the effective edge states in this snapshot.
	used map[Edge]EdgeState
	// pending holds switches keyed by demand: a cheaper path or a failed path.
	pending map[string]pendingSwitch
	// provisional holds the keys of demands whose first path was picked
	// from none by an Inputs.Interim computation, or is a lossy last resort.
	provisional map[string]struct{}
}

// pendingSwitch is a first path waiting to replace the current one. since is
// when it became cheaper, or when the failed path was last seen down.
type pendingSwitch struct {
	hops     []NodeID
	since    int64
	recovery *recovery
}

// EdgeState is an edge as one computation saw it.
type EdgeState struct {
	Directions [2]pathcost.Link // from A, from B
	Cost       uint64
	Usable     bool
	down       bool // unavailable or recorded but stale; cannot bootstrap a pin
	Available  bool // the latest fresh report says Up
}

// Edge returns a copy of e's state. The bool reports whether the edge
// was included in the snapshot, even if stale or unusable. A nil table
// returns the zero state and false.
func (t *PathTable) Edge(e Edge) (EdgeState, bool) {
	if t == nil {
		return EdgeState{}, false
	}
	state, ok := t.used[e]
	return state, ok
}

// Set looks up a ViaAny demand without Allow or Pin. Use SetOf for ViaAll.
func (t *PathTable) Set(src, dst NodeID, via []NodeID) (PathSet, bool) {
	return t.SetOf(Demand{Src: src, Dst: dst, Via: via})
}

// SetOf returns a borrowed read-only set. Its slices can span table generations.
// The bool reports a published set, which can be empty. Check len(set.Paths)
// before using a path and set.InvalidVia for a rejected Via constraint.
// Compute copies demand keys into the snapshot. Clone the returned set to edit its slices.
func (t *PathTable) SetOf(d Demand) (PathSet, bool) {
	if t == nil {
		return PathSet{}, false
	}
	ss := t.BySrc[d.Src]
	i, ok := slices.BinarySearchFunc(ss, d.set(), cmpSet)
	if !ok {
		return PathSet{}, false
	}
	return ss[i], true
}

func (d Demand) set() PathSet {
	return PathSet{Dst: d.Dst, Via: sortedVia(d.Via), ViaMode: d.ViaMode, Allow: d.Allow, Pin: d.Pin, PinStrict: len(d.Pin) > 0 && d.PinStrict}
}
func cmpSet(a, b PathSet) int {
	return cmp.Or(
		cmp.Compare(a.Dst, b.Dst),
		slices.Compare(a.Via, b.Via),
		cmp.Compare(a.ViaMode, b.ViaMode),
		cmpAllow(a.Allow, b.Allow),
		slices.Compare(a.Pin, b.Pin),
		cmpFalseFirst(a.PinStrict, b.PinStrict),
	)
}

// cmpAllow orders an unrestricted (nil) Allow before any restriction.
func cmpAllow(a, b []NodeID) int {
	switch {
	case a == nil && b != nil:
		return -1
	case b == nil && a != nil:
		return 1
	}
	return slices.Compare(a, b)
}

func cmpFalseFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// EdgeCost is the interactive cost and usability of e:
// the cheaper of its two directions (Link). known is false when no side
// is fresh (the edge is not in the graph).
func EdgeCost(in Inputs, e Edge) (uint64, bool, bool) {
	state, known := in.edgeState(e)
	return state.Cost, state.Usable, known
}

func (in Inputs) edgeState(e Edge) (EdgeState, bool) {
	ab, up, lossDown, known := in.link(e.A, e.B)
	if !up {
		return EdgeState{down: known || in.hasRecordedMeasurement(e)}, known
	}
	ba, _, _ := in.Link(e.B, e.A)
	cost := min(pathcost.Edge(ab, pathcost.Interactive), pathcost.Edge(ba, pathcost.Interactive))
	return EdgeState{Directions: [2]pathcost.Link{ab, ba}, Cost: cost, Usable: !lossDown, Available: true}, true
}

func (in Inputs) hasRecordedMeasurement(e Edge) bool {
	for _, m := range in.Links[e] {
		if m.At != 0 {
			return true
		}
	}
	return false
}

// Link is the edge from→to as the cost model takes it, with its
// usability: the fresher of the two fresh sides decides Up and whether
// loss reaches LossDown. RTT, loss and queueing delay are the larger fresh
// ones; the rate from→to is the smaller known of from's outbound and to's
// inbound report; the fee is paid at both ends — from's uplink for the
// bytes it sends plus to's for the bytes it receives, each end's uplink
// being the dialled one on the accepting end and the default on the
// dialling end; an exhausted pair quota exhausts it; the bias is the
// pair's plus to's. known is false when no side is fresh.
func (in Inputs) Link(from, to NodeID) (pathcost.Link, bool, bool) {
	l, up, lossDown, known := in.link(from, to)
	return l, up && !lossDown, known
}

func (in Inputs) link(from, to NodeID) (pathcost.Link, bool, bool, bool) {
	t := in.Topo
	e := MakeEdge(from, to)
	a, b := t.Nodes[from], t.Nodes[to]
	if from == to || t.Cover[e].Mode == LinkForbid || !a.Active || !b.Active {
		return pathcost.Link{}, false, false, true
	}
	l, side, fromUp, toUp := in.measurements(in.Links[e], e.Side(from))
	if side != nil && !side.Up {
		l.RateBps = 0
		return l, false, false, true
	}
	l.Fee = a.fee(fromUp, true).Add(b.fee(toUp, false))
	if _, ok := t.Exhausted[e]; ok {
		l.Fee.Exhausted = true // the pair's quota is spent
	}
	l.BiasUs = pathcost.AddBias(t.Cover[e].BiasUs, b.BiasUs)
	if side == nil {
		return l, false, false, false
	}
	return l, true, side.LossPPM >= pathcost.LossDown, true
}

func (in Inputs) measurements(sides [2]LinkMeas, fromSide int) (pathcost.Link, *LinkMeas, string, string) {
	var l pathcost.Link
	var side *LinkMeas
	fromUp, toUp := "", "" // the ends' uplinks (default)
	for i := range sides {
		m := &sides[i]
		if !in.fresh(*m) {
			continue
		}
		if side == nil || m.At > side.At {
			side = m
		}
		l.RTTus = max(l.RTTus, m.RTTus)
		l.LossPPM = max(l.LossPPM, m.LossPPM)
		l.QueueUs = max(l.QueueUs, m.QueueUs)
		l.NoDatagram = l.NoDatagram || m.NoDatagram
		// The reporter dialled, so its named uplink is on the other end.
		r, floor := m.RateInBps, m.RateInFloor
		if i == fromSide {
			r, floor = m.RateOutBps, m.RateOutFloor
			toUp = m.Uplink
		} else {
			fromUp = m.Uplink
		}
		if r > 0 {
			l.RateBps, l.RateFloor = joinRates(l.RateBps, l.RateFloor, r, floor)
		}
	}
	return l, side, fromUp, toUp
}

// joinRates is one rate of what both ends know of a direction, b known: the
// smaller of two limits, the larger of two lower bounds, and a limit unless
// more than it was carried.
func joinRates(a uint64, aFloor bool, b uint64, bFloor bool) (uint64, bool) {
	switch {
	case a == 0:
		return b, bFloor
	case aFloor && bFloor:
		return max(a, b), true
	case !aFloor && !bFloor:
		return min(a, b), false
	case aFloor:
		a, b = b, a // the limit first
	}
	return max(a, b), b > a
}

// graph is the usable edges of one computation by endpoint, and the
// directed link costs per class.
type graph struct {
	in    Inputs
	adj   map[NodeID][]NodeID // ascending neighbours over usable edges
	edges map[Edge]EdgeState

	// allow is the route.nodes of the demand being computed (nil: none).
	offline  map[NodeID]bool // applies to pinned demands, including alternatives
	allow    []NodeID
	excluded []NodeID // original first path awaiting recovery evidence
}

func buildGraph(in Inputs) *graph {
	g := &graph{in: in, adj: map[NodeID][]NodeID{}, edges: map[Edge]EdgeState{}}
	for e := range in.Links {
		g.addEdge(e)
	}
	for e := range in.Topo.Cover {
		g.addEdge(e)
	}
	for n := range g.adj {
		slices.Sort(g.adj[n])
		g.adj[n] = slices.Compact(g.adj[n])
	}
	return g
}

func (g *graph) addEdge(e Edge) {
	if _, ok := g.edges[e]; ok {
		return
	}
	state, _ := g.in.edgeState(e)
	g.edges[e] = state
	if state.Usable {
		g.adj[e.A] = append(g.adj[e.A], e.B)
		g.adj[e.B] = append(g.adj[e.B], e.A)
	}
}

func (g *graph) usable(e Edge) bool { return g.edges[e].Usable }

// Only pinned segments may precede the first measurement. Keep them
// out of adj so ordinary candidates never borrow that permission.
func (g *graph) pinUsable(from, to NodeID) bool {
	l, up, known := g.in.Link(from, to)
	if l.Fee.Exhausted {
		return false
	}
	if known {
		return up
	}
	// Bootstrap only links with no recorded measurement. Expiry of a
	// report is not a new success and must not restore a failed pin.
	return !g.in.hasRecordedMeasurement(MakeEdge(from, to))
}

// pathLinks are the directed links of the path p from src.
func (g *graph) pathLinks(src NodeID, p []NodeID) []pathcost.Link {
	ls := make([]pathcost.Link, 0, len(p))
	prev := src
	for _, n := range p {
		e := MakeEdge(prev, n)
		edge := g.edges[e]
		link := edge.Directions[e.Side(prev)]
		if !edge.Available {
			link, _, _ = g.in.Link(prev, n)
		}
		ls = append(ls, link)
		prev = n
	}
	return ls
}

// pathAllowed checks the constraints shared by selection and recovery.
func (g *graph) pathAllowed(d Demand, p []NodeID) bool {
	strict := len(d.Pin) > 0 && d.PinStrict
	if strict && !d.followsPin(p) {
		return false
	}
	if len(p) == 0 || p[len(p)-1] != d.Dst || len(p) > g.in.Topo.MaxHops || !g.activeAllowed(d.Src) {
		return false
	}
	return g.stepsAllowed(d, p, strict)
}

// stepsAllowed checks each node and link of p and that p visits via.
func (g *graph) stepsAllowed(d Demand, p []NodeID, strictPin bool) bool {
	prev := d.Src
	for i, n := range p {
		if !g.pathNodeAllowed(n, i == len(p)-1) || !g.stepAllowed(prev, n, strictPin) {
			return false
		}
		prev = n
	}
	return d.visitsVia(p)
}

// followsPin reports that p is the pinned span followed by the destination.
func (d Demand) followsPin(p []NodeID) bool {
	span, ok := d.pinSpan()
	return ok && len(p) == len(span)+1 && p[len(span)] == d.Dst && slices.Equal(p[:len(span)], span)
}

// stepAllowed checks the link prev→n against coverage and, for a strict pin,
// its usability.
func (g *graph) stepAllowed(prev, n NodeID, strictPin bool) bool {
	if g.in.Topo.Cover[MakeEdge(prev, n)].Mode == LinkForbid {
		return false
	}
	return !strictPin || g.pinUsable(prev, n)
}

func (g *graph) pathNodeAllowed(n NodeID, last bool) bool {
	return g.activeAllowed(n) && (last || g.transit(n))
}

// pathUp can use explicit availability when comparing recovered paths.
func (g *graph) pathUp(src NodeID, p []NodeID, availabilityOnly bool) bool {
	for _, n := range p {
		edge := g.edges[MakeEdge(src, n)]
		up := edge.Usable || availabilityOnly && edge.Available
		if !up {
			return false
		}
		src = n
	}
	return true
}

func (g *graph) transit(n NodeID) bool {
	x, ok := g.in.Topo.Nodes[n]
	return ok && x.Active && x.Transit && g.allowed(n)
}

// allowed reports n within the current demand's Allow.
func (g *graph) activeAllowed(n NodeID) bool {
	return g.allowed(n) && g.in.Topo.Nodes[n].Active
}

func (g *graph) allowed(n NodeID) bool {
	if g.offline[n] {
		return false
	}
	if g.allow == nil {
		return true
	}
	_, ok := slices.BinarySearch(g.allow, n)
	return ok
}

// Clone returns an independently editable copy of a published set.
func (s PathSet) Clone() PathSet {
	s.Via = slices.Clone(s.Via)
	s.Allow = slices.Clone(s.Allow)
	s.Pin = slices.Clone(s.Pin)
	s.Why = slices.Clone(s.Why)
	s.Paths = slices.Clone(s.Paths)
	for i, p := range s.Paths {
		s.Paths[i].Hops = slices.Clone(p.Hops)
		s.Paths[i].Links = slices.Clone(p.Links)
	}
	return s
}
