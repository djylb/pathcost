// Package route computes candidate paths over a measured topology: per
// demand it selects up to Topo.Candidates simple paths over transit nodes
// within a hop limit. Demand.ViaMode requires any or all listed nodes,
// in any order, including visits at either endpoint. Demand.Allow limits
// the entire path. These constraints apply before ranking, including
// for pins, fallback paths and recovery. Fresh selection
// reserves distinct class winners as described by Topo.Candidates. It
// fills any remaining slots with the cheapest interactive paths among
// those sharing the fewest edges with all paths already picked.
//
// The inputs are injected: the nodes (active, transit, bias, uplink
// fees), the node pair overrides (forbid, must, bias), the demands, both
// ends' link reports (LinkTable) and the time. Compute is pure: the
// caller owns the state and the schedule, passes the previous table, and recomputes at the table's
// Recheck time while a switch waits out its hysteresis. A first path
// changes only once a candidate is cheaper by Topo.Switch.GainPct for
// Topo.Switch.Hold measurement periods (at once when the old one is
// unusable), not counting against the first path a rate that is only a lower
// bound (LinkMeas.RateInFloor); published segments track effective link
// changes. A path lost to
// an outage stays a recovery candidate. While a fallback is up,
// returning to the failed path requires the configured gain over the same
// number of consecutive fresh probe rounds. They compare probed RTT, fee,
// exhaustion and bias, not loss, queueing or rate. Until then a usable
// lost path is the last alternative. Links that went
// down together return one after another: with Inputs.Interim the path
// that is complete first only stands in, and the next computation without
// it compares all usable paths freely, a lost one included. The same holds
// when the fallback breaks while the lost path is usable. A lost path that
// is available but too lossy to be usable is a last resort then, and
// yields to the first usable path at once.
//
// Compute also yields the probe lists: which node measures which peer,
// relays included when a demand pair is down, one relay per pair in turn
// while it is up.
package route
