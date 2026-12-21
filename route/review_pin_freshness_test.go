package route_test

import (
	"slices"
	"testing"

	"github.com/djylb/pathcost/route"
)

// Report expiry is not evidence that a previously failed pinned link recovered.
// All times are explicit; no wall clock or scheduler timing is involved.
func TestReviewPinNeedsFreshReportAfterObservation(t *testing.T) {
	t.Parallel()
	for _, strict := range []bool{false, true} {
		name := "fallback"
		if strict {
			name = "strict"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := route.Demand{Src: 1, Dst: 3, Pin: []route.NodeID{2}, PinStrict: strict}
			tp := topo(3, d)
			tp.ProbeIntervalMS = 1
			links := route.LinkTable{}
			setReport := func(a, b route.NodeID, at int64, available bool) {
				m := route.LinkMeas{At: at, Up: available, RTTus: 1000}
				links[route.MakeEdge(a, b)] = [2]route.LinkMeas{m, m}
			}
			// A new explicit pin can bootstrap before any observation.
			pt, _ := route.Compute(route.Inputs{Topo: tp, Links: links, Now: 1}, nil, true)
			ps, ok := pt.SetOf(d)
			if !ok || !ps.Pinned {
				t.Fatal("unmeasured explicit pin did not bootstrap")
			}
			setReport(1, 2, 1, false)
			setReport(2, 3, 1, true)
			setReport(1, 3, 1, true)
			pt, _ = route.Compute(route.Inputs{Topo: tp, Links: links, Now: 1}, pt, false)
			if failed, _ := pt.SetOf(d); failed.Pinned {
				t.Fatal("failed pin remained selected")
			}
			// The fallback stays fresh while the failed segment stops reporting.
			setReport(2, 3, 17, true)
			setReport(1, 3, 17, true)
			pt, _ = route.Compute(route.Inputs{Topo: tp, Links: links, Now: 17}, pt, false)
			checkReviewStalePin(t, pt, d)
			// A real fresh success, unlike expiry, permits the explicit pin again.
			setReport(1, 2, 18, true)
			pt, _ = route.Compute(route.Inputs{Topo: tp, Links: links, Now: 18}, pt, false)
			if restored, _ := pt.SetOf(d); !restored.Pinned {
				t.Fatal("fresh successful report did not restore pin")
			}
		})
	}
}

func checkReviewStalePin(t *testing.T, pt *route.PathTable, d route.Demand) {
	t.Helper()
	ps, ok := pt.SetOf(d)
	if !ok || ps.Pinned {
		t.Fatalf("expired failure report restored pin: %+v", ps)
	}
	if d.PinStrict {
		if len(ps.Paths) != 0 || !isPinDown(ps.Why) {
			t.Fatalf("strict stale pin should remain unavailable: %+v", ps)
		}
	} else if len(ps.Paths) != 1 || !slices.Equal(ps.Paths[0].Hops, []route.NodeID{3}) {
		t.Fatalf("fresh fallback should remain selected: %+v", ps)
	}
}

func FuzzReviewPinReportFreshness(f *testing.F) {
	for _, age := range []uint16{0, 14, 15, 16, 100} {
		f.Add(age, true)
		f.Add(age, false)
	}
	f.Fuzz(func(t *testing.T, age uint16, available bool) {
		d := route.Demand{Src: 1, Dst: 2, Pin: []route.NodeID{1, 2}, PinStrict: true}
		tp := topo(2, d)
		tp.ProbeIntervalMS = 1
		links := route.LinkTable{}
		in := route.Inputs{Topo: tp, Links: links, Now: 1 + int64(age)}
		previous, _ := route.Compute(in, nil, true)
		m := route.LinkMeas{At: 1, Up: available, RTTus: 1000}
		links[route.MakeEdge(1, 2)] = [2]route.LinkMeas{m, m}
		pt, _ := route.Compute(in, previous, false)
		full, _ := route.Compute(in, nil, true)
		ps, ok := pt.SetOf(d)
		fs, found := full.SetOf(d)
		want := available && age <= 15
		if !ok || !found || !ps.Equal(fs) || ps.Pinned != want || (len(ps.Paths) > 0) != want {
			t.Fatalf("age=%d available=%t: pinned=%t paths=%d, want usable=%t", age, available, ps.Pinned, len(ps.Paths), want)
		}
	})
}

func TestReviewPinTracksBootstrapEligibility(t *testing.T) {
	t.Parallel()
	d := route.Demand{Src: 1, Dst: 2, Pin: []route.NodeID{1, 2}, PinStrict: true}
	tp := topo(2, d)
	tp.ProbeIntervalMS = 1
	links := route.LinkTable{}
	in := route.Inputs{Topo: tp, Links: links, Now: 17}
	previous, _ := route.Compute(in, nil, true)
	if ps, _ := previous.SetOf(d); !ps.Pinned {
		t.Fatal("unmeasured explicit pin did not bootstrap")
	}
	// The first report received by this computation is already stale.
	// Its presence changes bootstrap eligibility even though it is not fresh.
	m := route.LinkMeas{At: 1, Up: false}
	links[route.MakeEdge(1, 2)] = [2]route.LinkMeas{m, m}
	incremental, _ := route.Compute(in, previous, false)
	full, _ := route.Compute(in, nil, true)
	i, _ := incremental.SetOf(d)
	f, _ := full.SetOf(d)
	if i.Pinned || f.Pinned || !i.Equal(f) {
		t.Fatalf("stale first report: incremental pinned=%t, full pinned=%t", i.Pinned, f.Pinned)
	}
	// Removing the record explicitly restores the unobserved input state.
	delete(links, route.MakeEdge(1, 2))
	incremental, _ = route.Compute(in, incremental, false)
	full, _ = route.Compute(in, nil, true)
	i, _ = incremental.SetOf(d)
	f, _ = full.SetOf(d)
	if !i.Pinned || !f.Pinned || !i.Equal(f) {
		t.Fatalf("removed report: incremental pinned=%t, full pinned=%t", i.Pinned, f.Pinned)
	}
}
