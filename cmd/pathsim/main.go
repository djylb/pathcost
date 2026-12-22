package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/djylb/pathcost"
	"github.com/djylb/pathcost/probe"
	"github.com/djylb/pathcost/route"
)

const (
	microsPerMillisecond  = 1000
	ppmPerPercent         = 10_000
	bytesPerSecondPerMbps = 125_000
	maxRateExclusive      = 1 << 64
	maxDurationExclusive  = 1 << 63
	traceColumns          = 2
	viaAny                = "any"
	viaAll                = "all"
	scenarioStart         = 1 // ms; 0 is "no report"
)

var (
	errUsage            = errors.New("usage: pathsim [-json] scenario.json | -replay trace.txt (\"-\": stdin)")
	errTrailingData     = errors.New("scenario: trailing data")
	errDuplicateNode    = errors.New("duplicate node")
	errInvalidPair      = errors.New("invalid or duplicate pair")
	errViaMode          = errors.New("invalid via mode")
	errPairMode         = errors.New("invalid pair mode")
	errUnknownNode      = errors.New("unknown node")
	errLinkEndpoints    = errors.New("invalid endpoints")
	errMeasurementRange = errors.New("measurement out of range")
	errStepTime         = errors.New("at_ms out of range")
	errRecheck          = errors.New("recheck did not advance")
	errTraceColumns     = errors.New("want <ms> <rtt_ms>|lost")
	errTraceTime        = errors.New("negative time")
	errTraceRTT         = errors.New("bad rtt")
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		// The command is already failing and stderr is its diagnostic stream.
		_, _ = fmt.Fprintln(os.Stderr, "pathsim:", err)
		os.Exit(1)
	}
}

// Scenario is the input file.
type Scenario struct {
	// Lambda weighs unit prices (0: pathcost.LambdaBalanced).
	Lambda          uint64       `json:"lambda,omitempty"`
	MaxHops         int          `json:"max_hops,omitempty"`
	Candidates      int          `json:"candidates,omitempty"`
	ProbeIntervalMS int64        `json:"probe_interval_ms,omitempty"`
	Switch          SwitchJSON   `json:"switch,omitzero"`
	Nodes           []NodeJSON   `json:"nodes"`
	Pairs           []PairJSON   `json:"pairs,omitempty"`
	Links           []LinkJSON   `json:"links"`
	Demand          []DemandJSON `json:"demand,omitempty"` // none: every ordered pair
	Steps           []StepJSON   `json:"steps,omitempty"`
}

// SwitchJSON configures the gain and hold for a first-path switch.
// Zero values select the defaults in pathcost.Hysteresis.
type SwitchJSON struct {
	GainPct uint64 `json:"gain_pct,omitempty"`
	Hold    uint64 `json:"hold,omitempty"`
}

// NodeJSON is one node; every node is active.
type NodeJSON struct {
	ID         route.NodeID `json:"id"`
	BiasUs     int64        `json:"bias_us,omitempty"`
	PriceIn    uint64       `json:"price_in,omitempty"`  // unit price per GiB received
	PriceOut   uint64       `json:"price_out,omitempty"` // unit price per GiB sent
	QuotaUsed  uint64       `json:"quota_used,omitempty"`
	Quota      uint64       `json:"quota,omitempty"`       // bytes per period; 0 none
	ElapsedPPM uint32       `json:"elapsed_ppm,omitempty"` // share of the period gone
	NoTransit  bool         `json:"no_transit,omitempty"`
}

// PairJSON is a node pair override.
type PairJSON struct {
	A         route.NodeID `json:"a"`
	B         route.NodeID `json:"b"`
	Mode      string       `json:"mode,omitempty"` // auto, must, forbid
	BiasUs    int64        `json:"bias_us,omitempty"`
	Exhausted bool         `json:"exhausted,omitempty"`
}

// LinkJSON is a measurement of a→b (both ends report symmetric rates).
type LinkJSON struct {
	A          route.NodeID `json:"a"`
	B          route.NodeID `json:"b"`
	RTTms      float64      `json:"rtt_ms"`
	LossPct    float64      `json:"loss_pct,omitempty"`
	RateMbps   float64      `json:"rate_mbps,omitempty"`
	QueueMs    float64      `json:"queue_ms,omitempty"`
	Down       bool         `json:"down,omitempty"`
	NoDatagram bool         `json:"no_datagram,omitempty"`
	Remove     bool         `json:"remove,omitempty"`
}

// DemandJSON is one demand.
type DemandJSON struct {
	Src     route.NodeID   `json:"src"`
	Dst     route.NodeID   `json:"dst"`
	Via     []route.NodeID `json:"via,omitempty"`
	ViaMode string         `json:"via_mode,omitempty"`
	Allow   []route.NodeID `json:"allow,omitempty"`
}

// StepJSON changes measurements at a time (ms from the start).
type StepJSON struct {
	AtMS  int64      `json:"at_ms"`
	Links []LinkJSON `json:"links"`
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("pathsim", flag.ContinueOnError)
	fs.SetOutput(stdout)
	asJSON := fs.Bool("json", false, "print JSON lines instead of text")
	replay := fs.Bool("replay", false, "replay a probe trace instead of a scenario")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if fs.NArg() != 1 {
		return errUsage
	}
	in := stdin
	if p := fs.Arg(0); p != "-" {
		f, err := os.Open(p)
		if err != nil {
			return fmt.Errorf("open input: %w", err)
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	if *replay {
		return replayTrace(in, stdout)
	}
	sc, err := readScenario(in)
	if err != nil {
		return err
	}
	return simulate(&sc, stdout, *asJSON)
}

func readScenario(in io.Reader) (Scenario, error) {
	var sc Scenario
	reader := &scenarioReader{src: in}
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sc); err != nil {
		return sc, fmt.Errorf("scenario: %w", err)
	}
	tail := bufio.NewReader(io.MultiReader(dec.Buffered(), reader))
	for {
		b, err := tail.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return sc, fmt.Errorf("scenario: %w", err)
		}
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			return sc, errTrailingData
		}
	}
	return sc, nil
}

// A decoder may finish the object using bytes returned with a read error.
// Keep the error for the subsequent check for end of input.
type scenarioReader struct {
	src io.Reader
	err error
}

func (r *scenarioReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.src.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("read input: %w", err)
	}
	r.err = err
	return n, err
}

// Topo is the route topology of sc.
func (sc *Scenario) Topo() (*route.Topo, error) {
	t := route.Topo{Nodes: map[route.NodeID]route.Node{}, Cover: map[route.Edge]route.Cover{},
		MaxHops: sc.MaxHops, Candidates: sc.Candidates, ProbeIntervalMS: sc.ProbeIntervalMS,
		Switch: pathcost.Hysteresis{GainPct: sc.Switch.GainPct, Hold: sc.Switch.Hold}}
	if err := sc.addNodes(&t); err != nil {
		return nil, err
	}
	if err := sc.addPairs(&t); err != nil {
		return nil, err
	}
	ds, err := sc.demands(&t)
	if err != nil {
		return nil, err
	}
	if err := sc.validateMeasurements(&t); err != nil {
		return nil, err
	}
	t.Demand = route.SortDemand(ds)
	return new(t.Norm()), nil
}

func (sc *Scenario) addNodes(t *route.Topo) error {
	for _, n := range sc.Nodes {
		if _, dup := t.Nodes[n.ID]; dup {
			return fmt.Errorf("%w: %d", errDuplicateNode, n.ID)
		}
		x := route.Node{ID: n.ID, Active: true, Transit: !n.NoTransit, BiasUs: n.BiasUs}
		scar, ex := pathcost.Progress(n.QuotaUsed, n.Quota, n.ElapsedPPM)
		if n.PriceIn != 0 || n.PriceOut != 0 || scar != 0 || ex {
			x.Fees = map[string]route.UplinkFee{"": {In: pathcost.FeeOf(sc.Lambda, n.PriceIn, scar, ex), Out: pathcost.FeeOf(sc.Lambda, n.PriceOut, scar, ex)}}
		}
		t.Nodes[n.ID] = x
	}
	return nil
}

func (sc *Scenario) addPairs(t *route.Topo) error {
	seen := map[route.Edge]bool{}
	for _, p := range sc.Pairs {
		e := route.MakeEdge(p.A, p.B)
		if seen[e] || !validEndpoints(t, p.A, p.B) {
			return fmt.Errorf("%w %v", errInvalidPair, e)
		}
		seen[e] = true
		m, err := pairMode(p.Mode)
		if err != nil {
			return fmt.Errorf("pair %v: %w", e, err)
		}
		if m != route.LinkAuto || p.BiasUs != 0 {
			t.Cover[e] = route.Cover{Mode: m, BiasUs: p.BiasUs}
		}
		if p.Exhausted {
			if t.Exhausted == nil {
				t.Exhausted = map[route.Edge]struct{}{}
			}
			t.Exhausted[e] = struct{}{}
		}
	}
	return nil
}

func pairMode(mode string) (route.LinkMode, error) {
	switch mode {
	case "", "auto":
		return route.LinkAuto, nil
	case "must":
		return route.LinkMust, nil
	case "forbid":
		return route.LinkForbid, nil
	default:
		return route.LinkAuto, fmt.Errorf("%w %q", errPairMode, mode)
	}
}

func (d DemandJSON) mode() (route.ViaMode, error) {
	switch d.ViaMode {
	case "", viaAny:
		return route.ViaAny, nil
	case viaAll:
		return route.ViaAll, nil
	default:
		return route.ViaAny, fmt.Errorf("%w %q", errViaMode, d.ViaMode)
	}
}

func (sc *Scenario) demands(t *route.Topo) ([]route.Demand, error) {
	var ds []route.Demand

	for _, d := range sc.Demand {
		for _, group := range [][]route.NodeID{{d.Src, d.Dst}, d.Allow} {
			for _, id := range group {
				if !t.Nodes[id].Active {
					return nil, fmt.Errorf("demand %d->%d: %w %d", d.Src, d.Dst, errUnknownNode, id)
				}
			}
		}
		mode, err := d.mode()
		if err != nil {
			return nil, err
		}
		ds = append(ds, route.Demand{Src: d.Src, Dst: d.Dst, Via: d.Via, ViaMode: mode, Allow: sorted(d.Allow)})
	}
	if len(sc.Demand) == 0 {
		for _, a := range sc.Nodes {
			for _, b := range sc.Nodes {
				if a.ID != b.ID {
					ds = append(ds, route.Demand{Src: a.ID, Dst: b.ID})
				}
			}
		}
	}
	return ds, nil
}

func validEndpoints(t *route.Topo, a, b route.NodeID) bool {
	return a != b && t.Nodes[a].Active && t.Nodes[b].Active
}

func validateLinks(t *route.Topo, ls []LinkJSON) error {
	for i, l := range ls {
		if !validEndpoints(t, l.A, l.B) {
			return fmt.Errorf("links[%d]: %w %d-%d", i, errLinkEndpoints, l.A, l.B)
		}
		if !l.measurementInRange() {
			return fmt.Errorf("links[%d]: %w", i, errMeasurementRange)
		}
	}
	return nil
}

func (l LinkJSON) measurementInRange() bool {
	return l.RTTms >= 0 && l.RTTms*microsPerMillisecond <= math.MaxUint32 && l.QueueMs >= 0 && l.QueueMs*microsPerMillisecond <= math.MaxUint32 && l.RateMbps >= 0 && l.RateMbps*bytesPerSecondPerMbps < maxRateExclusive && l.LossPct >= 0 && l.LossPct <= 100
}

func (sc *Scenario) validateMeasurements(t *route.Topo) error {
	if err := validateLinks(t, sc.Links); err != nil {
		return err
	}
	for i, s := range sc.Steps {
		if s.AtMS < 0 || s.AtMS == math.MaxInt64 {
			return fmt.Errorf("steps[%d].%w", i, errStepTime)
		}
		if err := validateLinks(t, s.Links); err != nil {
			return fmt.Errorf("steps[%d]: %w", i, err)
		}
	}
	return nil
}

func sorted(s []route.NodeID) []route.NodeID {
	if s == nil {
		return nil
	}
	s = slices.Clone(s)
	slices.Sort(s)
	return slices.Compact(s)
}

// apply puts the measurements ls into lt at now (ms), both ends
// reporting, and returns the edges touched.
func apply(lt route.LinkTable, ls []LinkJSON, now int64) []route.Edge {
	var out []route.Edge
	for _, l := range ls {
		e := route.MakeEdge(l.A, l.B)
		out = append(out, e)
		if l.Remove {
			delete(lt, e)
			continue
		}
		m := route.LinkMeas{Up: !l.Down, RTTus: uint32(l.RTTms * microsPerMillisecond), LossPPM: uint32(l.LossPct * ppmPerPercent),
			QueueUs: uint32(l.QueueMs * microsPerMillisecond), NoDatagram: l.NoDatagram, At: now}
		m.ProbeAt = now
		if m.Up && m.RTTus != 0 {
			m.ProbeRTTus = uint32(min(uint64(m.RTTus)+uint64(m.QueueUs), 1<<32-1))
		}
		rate := uint64(l.RateMbps * bytesPerSecondPerMbps)
		var s [2]route.LinkMeas
		for i := range s {
			x := m

			x.RateOutBps, x.RateInBps = rate, rate
			s[i] = x
		}
		lt[e] = s
	}
	return out
}

// event is one line of the output.
type event struct {
	Allow       []route.NodeID `json:"allow"`
	PreferFirst bool           `json:"prefer_first"`
	AtMS        int64          `json:"at_ms"`
	Kind        string         `json:"kind"` // paths, switch
	Src         route.NodeID   `json:"src"`
	Dst         route.NodeID   `json:"dst"`
	Via         []route.NodeID `json:"via,omitempty"`
	ViaMode     string         `json:"via_mode,omitempty"`
	Reason      string         `json:"reason,omitempty"`
	Paths       []pathJSON     `json:"paths,omitempty"`
	From        []route.NodeID `json:"from,omitempty"`
	To          []route.NodeID `json:"to,omitempty"`
}

type pathJSON struct {
	Hops   []route.NodeID `json:"hops"`
	CostUs uint64         `json:"cost_us"`
	BulkUs uint64         `json:"bulk_us"`
	RtUs   uint64         `json:"realtime_us"`
	Why    string         `json:"why"`
}

func noPathReason(ps route.PathSet) string {
	if len(ps.Paths) == 0 && len(ps.Why) > 0 {
		return ps.Why[0]
	}
	return ""
}

func visiblePaths(ps route.PathSet) []pathJSON {
	if len(ps.Paths) == 0 {
		return nil
	}
	paths := make([]pathJSON, 0, len(ps.Paths))
	for i, p := range ps.Paths {
		why := ""
		if i < len(ps.Why) {
			why = ps.Why[i]
		}
		paths = append(paths, pathJSON{Hops: p.Hops, CostUs: p.CostUs, BulkUs: p.BulkCostUs, RtUs: p.RtCostUs, Why: why})
	}
	return paths
}

// simulate runs the scenario: the initial computation, then each step and
// every pending hysteresis deadline. Measurements at a deadline apply first.
func simulate(sc *Scenario, w io.Writer, asJSON bool) error {
	tp, err := sc.Topo()
	if err != nil {
		return err
	}
	slices.SortStableFunc(sc.Steps, func(a, b StepJSON) int { return cmp.Compare(a.AtMS, b.AtMS) })
	return withBufferedOutput(w, func(out *bufio.Writer) error {
		return simulateSteps(sc, tp, func(e event) error { return writeEvent(out, e, asJSON) })
	})
}

func writeEvent(out *bufio.Writer, e event, asJSON bool) error {
	if !asJSON {
		return printText(out, e)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	_, err = fmt.Fprintf(out, "%s\n", b)
	return outputError(err)
}

func refreshReports(lt route.LinkTable, now, keep int64) {
	// The scenario's measurements hold until changed.
	for e, sides := range lt {
		for i := range sides {
			if sides[i].At != 0 && now-sides[i].At > keep/2 {
				sides[i].At = now
			}
		}
		lt[e] = sides
	}
}

func demandEvent(d route.Demand, now int64, preferFirst bool) event {
	e := event{AtMS: now - scenarioStart, Src: d.Src, Dst: d.Dst, Via: d.Via, Allow: d.Allow, PreferFirst: preferFirst}
	if d.ViaMode == route.ViaAll {
		e.ViaMode = viaAll
	} else if len(d.Via) != 0 {
		e.ViaMode = viaAny
	}
	return e
}

func publishStep(tp *route.Topo, prev, pt *route.PathTable, now int64, all bool, emit func(event) error) error {
	for _, d := range tp.Demand {
		ps, _ := pt.SetOf(d)
		old, _ := prev.SetOf(d)
		e := demandEvent(d, now, ps.PreferFirst)
		if firstChanged(old, ps) {
			change := e
			change.Kind, change.From, change.To = "switch", first(old), first(ps)
			if err := emit(change); err != nil {
				return err
			}
		}
		paths := visiblePaths(ps)
		if all || prev == nil || old.PreferFirst != ps.PreferFirst || !reflect.DeepEqual(visiblePaths(old), paths) {
			e.Kind, e.Paths, e.Reason = "paths", paths, noPathReason(ps)
			if err := emit(e); err != nil {
				return err
			}
		}
	}
	return nil
}

func firstChanged(old, current route.PathSet) bool {
	from, to := first(old), first(current)
	return from != nil && to != nil && !slices.Equal(from, to)
}

func simulateSteps(sc *Scenario, tp *route.Topo, emit func(event) error) error {
	lt := route.LinkTable{}
	apply(lt, sc.Links, scenarioStart)
	keep := tp.KeepaliveMS()
	var prev *route.PathTable
	step := func(now int64, changed map[route.Edge]struct{}, all bool) error {
		refreshReports(lt, now, keep)
		pt, _ := route.Compute(route.Inputs{Topo: tp, Links: lt, Now: now, Changed: changed}, prev, prev == nil)
		if err := publishStep(tp, prev, pt, now, all, emit); err != nil {
			return err
		}
		prev = pt
		return nil
	}
	i, _ := applyAt(lt, sc.Steps, scenarioStart)
	if err := step(scenarioStart, nil, true); err != nil {
		return err
	}
	recheck := func(until int64) error {
		return recheckUntil(until, func() int64 { return prev.Recheck }, func(due int64) error {
			return step(due, map[route.Edge]struct{}{}, false)
		})
	}

	for i < len(sc.Steps) {
		s := sc.Steps[i]
		at := scenarioStart + s.AtMS
		if err := recheck(at - 1); err != nil {
			return err
		}
		count, changed := applyAt(lt, sc.Steps[i:], at)
		i += count
		if err := step(at, changed, false); err != nil {
			return err
		}
	}
	return recheck(math.MaxInt64)
}

func recheckUntil(until int64, deadline func() int64, step func(int64) error) error {
	for due := deadline(); due != 0 && due <= until; due = deadline() {
		if err := step(due); err != nil {
			return err
		}
		if next := deadline(); next != 0 && next <= due {
			return errRecheck
		}
	}
	return nil
}

func applyAt(lt route.LinkTable, steps []StepJSON, at int64) (int, map[route.Edge]struct{}) {
	changed := map[route.Edge]struct{}{}
	for i, s := range steps {
		if s.AtMS != at-scenarioStart {
			return i, changed
		}
		for _, e := range apply(lt, s.Links, at) {
			changed[e] = struct{}{}
		}
	}
	return len(steps), changed
}

func first(ps route.PathSet) []route.NodeID {
	if len(ps.Paths) == 0 {
		return nil
	}
	return ps.Paths[0].Hops
}

func printText(w io.Writer, e event) error {
	via := ""
	if e.ViaMode != "" {
		via = fmt.Sprintf(" via %s %v", e.ViaMode, e.Via)
	}
	if e.Allow != nil {
		via += fmt.Sprintf(" allow %v", e.Allow)
	}
	if e.PreferFirst {
		via += " prefer first"
	}
	if e.Kind == "switch" {
		_, err := fmt.Fprintf(w, "%8d ms  switch %d→%d%s: %v → %v\n", e.AtMS, e.Src, e.Dst, via, e.From, e.To)
		return outputError(err)
	}
	if _, err := fmt.Fprintf(w, "%8d ms  %d→%d%s:\n", e.AtMS, e.Src, e.Dst, via); err != nil {
		return outputError(err)
	}
	if len(e.Paths) == 0 {
		if e.Reason != "" {
			_, err := fmt.Fprintf(w, "             no path (%s)\n", e.Reason)
			return outputError(err)
		}
		_, err := fmt.Fprintln(w, "             no path")
		return outputError(err)
	}
	for _, p := range e.Paths {
		if _, err := fmt.Fprintf(w, "             %v  interactive %d us  bulk %d us  realtime %d us  (%s)\n", p.Hops, p.CostUs, p.BulkUs, p.RtUs, p.Why); err != nil {
			return outputError(err)
		}
	}
	return nil
}

// replayTrace feeds probe outcomes (lines "<ms> <rtt_ms>" or "<ms> lost";
// "#" comments) through a probe.Estimator and prints the estimate after
// each, with the interactive cost of the link alone.
func replayTrace(in io.Reader, w io.Writer) error {
	return withBufferedOutput(w, func(out *bufio.Writer) error {
		var e probe.Estimator
		sc := bufio.NewScanner(in)
		for n := 1; sc.Scan(); n++ {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if err := replayLine(out, &e, line); err != nil {
				return fmt.Errorf("trace line %d: %w", n, err)
			}
		}
		if err := sc.Err(); err != nil {
			return fmt.Errorf("read trace: %w", err)
		}
		return nil
	})
}

func replayLine(out io.Writer, e *probe.Estimator, line string) error {
	f := strings.Fields(line)
	if len(f) != traceColumns {
		return errTraceColumns
	}
	at, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return fmt.Errorf("parse time: %w", err)
	}
	if at < 0 {
		return errTraceTime
	}
	if err = applyOutcome(e, f[1]); err != nil {
		return err
	}
	cost := uint64(0)
	if e.Up() {
		cost = pathcost.Edge(e.Link(), pathcost.Interactive)
	}
	_, err = fmt.Fprintf(out, "%8d ms  up=%t rtt=%d us loss=%d ppm miss=%d cost=%d us\n", at, e.Up(), e.RTTus(), e.LossPPM(), e.Miss(), cost)
	return outputError(err)
}

func applyOutcome(e *probe.Estimator, outcome string) error {
	if outcome == "lost" {
		e.Lost()
		return nil
	}
	ms, err := strconv.ParseFloat(outcome, 64)
	ns := ms * float64(time.Millisecond)
	if err != nil || !(ns >= 1 && ns < maxDurationExclusive) {
		return fmt.Errorf("%w %q", errTraceRTT, outcome)
	}
	e.Probe(time.Duration(ns))
	return nil
}

func withBufferedOutput(w io.Writer, write func(*bufio.Writer) error) error {
	out := bufio.NewWriter(w)
	writing := true
	defer func() {
		if writing {
			_ = out.Flush()
		}
	}()
	err := write(out)
	writing = false
	flushErr := out.Flush()
	if err != nil {
		return err
	}
	return outputError(flushErr)
}

func outputError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("write output: %w", err)
}
