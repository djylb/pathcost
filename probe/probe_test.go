package probe_test

import (
	"slices"
	"testing"
	"time"

	"github.com/djylb/pathcost/probe"
)

func TestProbeSmoothingAndLoss(t *testing.T) {
	t.Parallel()

	var e probe.Estimator
	e.Lost()
	if e.Up() || !e.Known() {
		t.Fatal("never answered: down at once")
	}
	e.Probe(8 * time.Millisecond)
	if !e.Up() || e.RTTus() != 8000 {
		t.Fatalf("first sample %d", e.RTTus())
	}
	e.Probe(16 * time.Millisecond)
	if e.RTTus() != 9000 {
		t.Fatalf("α=1/8: %d", e.RTTus())
	}
	e.Lost()
	e.Lost()
	if !e.Up() || e.Miss() != 2 {
		t.Fatal("two misses keep it up")
	}
	e.Lost()
	if e.Up() {
		t.Fatal("MissDown misses: down")
	}
	if got := e.LossPPM(); got != 4*1_000_000/6 {
		t.Fatalf("loss %d", got)
	}
}

func TestProbeTimeout(t *testing.T) {
	t.Parallel()

	const ms = time.Millisecond
	var e probe.Estimator
	if got := e.ProbeTimeout(time.Second); got != time.Second {
		t.Fatalf("unknown link: %v", got)
	}
	e.Probe(8 * ms)
	e.Probe(16 * ms) // 9 ms, varying by 5 ms
	if got := e.RTTVarUs(); got != 5000 {
		t.Fatalf("variation %d", got)
	}
	if got := e.ProbeTimeout(time.Second); got != time.Second {
		t.Fatalf("a fast link is cut short: %v", got)
	}
	if got := e.ProbeTimeout(10 * ms); got != 58*ms {
		t.Fatalf("timeout %v", got)
	}
	// A steady slow link keeps room above its round trip.
	e = probe.Estimator{}
	for range 64 {
		e.Probe(1800 * ms)
	}
	if got := e.ProbeTimeout(2 * time.Second); got < 3600*ms {
		t.Fatalf("slow link: %v", got)
	}
	// Queueing and variation of a live session delay the answer too.
	e.Session(probe.Sample{RTT: 900 * ms, MinRTT: 100 * ms, QueueDelay: 800 * ms, RTTVar: 50 * ms}, false)
	if got := e.ProbeTimeout(0); got != 2200*ms {
		t.Fatalf("queued session: %v", got)
	}
}

func TestSession(t *testing.T) {
	t.Parallel()

	e := sessionEstimate()
	if !e.Up() || !e.Live() || e.RTTus() != 10_000 || e.QueueUs() != 20_000 || e.LossPPM() != 7 {
		t.Fatalf("%+v", e)
	}
	e.Session(probe.Sample{RTT: time.Second}, true)
	if e.RTTus() != 10_000 {
		t.Fatal("suspended session moved the estimate")
	}
	e.Down()
	if e.Up() || e.Live() || e.LossPPM() != 0 {
		t.Fatalf("%+v", e)
	}
}

// The queue of a transfer does not make the link longer.
func TestSessionQueued(t *testing.T) {
	t.Parallel()

	e := sessionEstimate()
	e.Session(probe.Sample{RTT: 500 * time.Millisecond, Queued: true, LossPPM: 9}, false)
	if e.RTTus() != 10_000 || e.QueueUs() != 490_000 || e.LossPPM() != 9 {
		t.Fatalf("queued sample: %+v", e)
	}
	e.Session(probe.Sample{RTT: 8 * time.Millisecond, Queued: true}, false)
	if e.RTTus() != 8000 || e.QueueUs() != 0 {
		t.Fatalf("a lower queued sample: %+v", e)
	}
}

// sessionEstimate is that of a session of 10 ms with a queue of 20 ms, after a
// lost probe.
func sessionEstimate() probe.Estimator {
	var e probe.Estimator
	e.Lost()
	e.Session(probe.Sample{RTT: 30 * time.Millisecond, MinRTT: 10 * time.Millisecond, QueueDelay: 25 * time.Millisecond, LossPPM: 7}, false)
	return e
}

func TestReportable(t *testing.T) {
	t.Parallel()

	old := probe.Reading{Up: true, RTTus: 20_000}
	if probe.Reportable(old, probe.Reading{Up: true, RTTus: 23_000}) {
		t.Fatal("15 % moved")
	}
	if !probe.Reportable(old, probe.Reading{Up: true, RTTus: 24_000}) || !probe.Reportable(old, probe.Reading{RTTus: 20_000}) {
		t.Fatal("20 % or Up not moved")
	}
	if probe.Reportable(probe.Reading{RTTus: 1000}, probe.Reading{RTTus: 2900}) {
		t.Fatal("below the floor")
	}
	if !probe.Reportable(old, probe.Reading{Up: true, RTTus: 20_000, LossPPM: 600_000}) || !probe.Reportable(old, probe.Reading{Up: true, RTTus: 20_000, RateInBps: 1}) {
		t.Fatal("loss crossing / rate known")
	}
	newer := probe.Reading{Up: true, RTTus: 24_000}
	if probe.Reportable(newer, old) {
		t.Fatal("RTT change must use the old baseline")
	}
}

func TestRateReportUsesOldBaseline(t *testing.T) {
	t.Parallel()

	slow := probe.Reading{RateOutBps: 120, RateInBps: 120}
	fast := probe.Reading{RateOutBps: 200, RateInBps: 200}
	if probe.RateMoved(200, 120) || !probe.RateMoved(120, 200) || probe.Reportable(fast, slow) ||
		!probe.Reportable(slow, probe.Reading{RateOutBps: 200, RateInBps: 120}) ||
		!probe.Reportable(slow, probe.Reading{RateOutBps: 120, RateInBps: 200}) {
		t.Fatal("rate change must use the old baseline")
	}
}

func TestMedianPreservesInput(t *testing.T) {
	t.Parallel()

	rtts := []time.Duration{4, 1, 3, 2}
	if probe.Median(rtts) != 3 || !slices.Equal(rtts, []time.Duration{4, 1, 3, 2}) {
		t.Fatalf("median changed its input: %v", rtts)
	}
	if probe.Median(nil) != 0 || probe.Rate(1000, time.Second/2) != 2000 {
		t.Fatal("median/rate")
	}
}
func TestSessionProbeBoundaries(t *testing.T) {
	t.Parallel()

	var e probe.Estimator
	e.Probe(-1)
	e.Probe(0)
	if e.Known() {
		t.Fatal("invalid sample")
	}
	e.Session(probe.Sample{RTT: 30 * time.Millisecond, QueueDelay: 20 * time.Millisecond}, false)
	for range probe.MissDown {
		e.Lost()
	}
	if !e.Up() {
		t.Fatal("live session marked down")
	}
	e.Down()
	e.Probe(1)
	if e.QueueUs() != 0 || e.RTTus() != 1 {
		t.Fatal(e.Link())
	}
	if probe.Rate(1<<62, time.Nanosecond) != ^uint64(0) || probe.Rate(1<<62+1, time.Second) != 1<<62+1 {
		t.Fatal("rate")
	}
}
