// Command pathsim is a path cost simulator over pathcost: it reads a
// scenario (topology, link measurements, fees, demands, and timed
// measurement changes) as JSON and prints, per step, the K candidate
// paths of every demand with their costs per flow class and the switches
// of first paths, so hysteresis and re-routing can be watched. A second
// mode replays a probe trace through the probe estimator.
//
//	pathsim [-json] scenario.json      # "-" reads stdin
//	pathsim -replay trace.txt          # lines: <ms> <rtt_ms>|lost
//
// It serves as a test rig and as a calibration aid against measurements
// taken on real networks.
//
// A demand such as {"src":1,"dst":4,"via":[2,3],"via_mode":"all"} has to
// pass both relays, which takes a max_hops of at least 3; "any", the
// default, is satisfied by one. A demand without a path shows the reason.
// With -json every line of the output is a JSON object.
//
// In a trace the first number is the time in whole milliseconds, not
// negative, and the second the round trip in milliseconds, at least
// 0.000001. "lost" stands for a probe without an answer.
package main
