package pathcost_test

import (
	"math"
	"testing"

	"github.com/djylb/pathcost"
)

// The quality orderings: loss and a low rate cost throughput,
// interactive flows weigh RTT and bulk flows throughput.
func TestOrderings(t *testing.T) {
	t.Parallel()

	clean := pathcost.Link{RTTus: 10_000}
	lossy := pathcost.Link{RTTus: 10_000, LossPPM: 20_000}
	if pathcost.Edge(lossy, pathcost.Interactive) <= pathcost.Edge(clean, pathcost.Interactive) || pathcost.Edge(lossy, pathcost.Bulk) <= pathcost.Edge(clean, pathcost.Bulk) {
		t.Fatal("loss costs nothing")
	}
	if pathcost.Edge(clean, pathcost.Interactive) != 10_000 || pathcost.Edge(clean, pathcost.Bulk) != 10_000 {
		t.Fatalf("a clean unlimited edge is its RTT: %d %d", pathcost.Edge(clean, pathcost.Interactive), pathcost.Edge(clean, pathcost.Bulk))
	}
	near := pathcost.Link{RTTus: 5_000, RateBps: 20e6}
	far := []pathcost.Link{{RTTus: 4_000, RateBps: 100e6}, {RTTus: 4_000, RateBps: 100e6}}
	if (pathcost.Edge(near, pathcost.Interactive) >= pathcost.Path(far, pathcost.Interactive)) || (pathcost.Edge(near, pathcost.Bulk) <= pathcost.Path(far, pathcost.Bulk)) {
		t.Fatalf("classes: near %d/%d far %d/%d", pathcost.Edge(near, pathcost.Interactive), pathcost.Edge(near, pathcost.Bulk), pathcost.Path(far, pathcost.Interactive), pathcost.Path(far, pathcost.Bulk))
	}
	if pathcost.Path([]pathcost.Link{{RTTus: 1000, RateBps: 1e6}, {RTTus: 1000}}, pathcost.Bulk) != pathcost.Path([]pathcost.Link{{RTTus: 1000}, {RTTus: 1000, RateBps: 1e6}}, pathcost.Bulk) {
		t.Fatal("order of edges matters")
	}
}

// The terms: congestion is the measured
// queueing delay; a unit price costs λ × price × reference MiB, so an
// uplink without one costs nothing and bulk pays more than interactive;
// bias adds as written and the total never drops below 1; a spent quota
// is worse than anything that is not.
func TestTerms(t *testing.T) {
	t.Parallel()

	base := pathcost.Link{RTTus: 10_000}
	if got := pathcost.Edge(pathcost.Link{RTTus: 10_000, QueueUs: 5_000}, pathcost.Interactive); got != 15_000 {
		t.Fatalf("congestion: %d", got)
	}
	priced := pathcost.Link{RTTus: 10_000, Fee: pathcost.FeeOf(0, 2, 0, false)}
	// bulk: 8 MiB × 2 × 1000 = 16000 µs
	if got := pathcost.Edge(priced, pathcost.Bulk); got != 10_000+16_000 {
		t.Fatalf("bulk fee: %d", got)
	}
	// interactive: 1/64 MiB × 2 × 1000 = 31.25
	if got := pathcost.Edge(priced, pathcost.Interactive); got != 10_031 {
		t.Fatalf("interactive fee: %d", got)
	}
	for _, tc := range []struct{ lambda, want uint64 }{
		{pathcost.LambdaQuality, 11_600},
		{pathcost.LambdaBalanced, 26_000},
		{pathcost.LambdaSaving, 170_000},
	} {
		if got := pathcost.Edge(pathcost.Link{RTTus: 10_000, Fee: pathcost.FeeOf(tc.lambda, 2, 0, false)}, pathcost.Bulk); got != tc.want {
			t.Errorf("bulk cost with λ=%d: got %d, want %d", tc.lambda, got, tc.want)
		}
	}
	if pathcost.Edge(pathcost.Link{RTTus: 10_000, Fee: pathcost.Fee{}}, pathcost.Bulk) != pathcost.Edge(base, pathcost.Bulk) {
		t.Fatal("no unit price must cost 0")
	}
}

// A rate that is only a lower bound counts as the rate, and Least leaves it out.
func TestRateFloor(t *testing.T) {
	t.Parallel()

	limit := pathcost.Link{RTTus: 10_000, RateBps: 1 << 20}
	floor := limit
	floor.RateFloor = true
	free := pathcost.Link{RTTus: 10_000}
	ls := []pathcost.Link{floor, free}
	for _, c := range []pathcost.Class{pathcost.Interactive, pathcost.Bulk, pathcost.Realtime} {
		if pathcost.Edge(floor, c) != pathcost.Edge(limit, c) {
			t.Errorf("class %d: a lower bound costs %d, a limit %d", c, pathcost.Edge(floor, c), pathcost.Edge(limit, c))
		}
		if got, want := pathcost.Least(ls, c), pathcost.Path([]pathcost.Link{free, free}, c); got != want {
			t.Errorf("class %d: least %d, want %d", c, got, want)
		}
		if got, want := pathcost.Least([]pathcost.Link{limit}, c), pathcost.Edge(limit, c); got != want {
			t.Errorf("class %d: least with a limit %d, want %d", c, got, want)
		}
	}
	if ls[0] != floor {
		t.Error("Least changed its argument")
	}
}

func TestBiasAndScarcityTerms(t *testing.T) {
	t.Parallel()

	if got := pathcost.Edge(pathcost.Link{RTTus: 10_000, BiasUs: 2_500}, pathcost.Interactive); got != 12_500 {
		t.Fatalf("bias: %d", got)
	}
	if got := pathcost.Edge(pathcost.Link{RTTus: 10_000, BiasUs: -50_000}, pathcost.Interactive); got != 1 {
		t.Fatalf("negative bias clamps to 1: %d", got)
	}
	ex := pathcost.Link{RTTus: 1, Fee: pathcost.Fee{Exhausted: true}}
	if pathcost.Edge(ex, pathcost.Interactive) < pathcost.Exhausted || pathcost.Path([]pathcost.Link{{RTTus: 1 << 31, LossPPM: 400_000}}, pathcost.Bulk) >= pathcost.Exhausted {
		t.Fatal("an exhausted edge is not last")
	}
	two := pathcost.FeeOf(1, 1, 1000, false).Add(pathcost.FeeOf(1, 2, 0, true))
	if two.UsPerMiB != 3+pathcost.ScarcityUsPerMiBForTest || !two.Exhausted {
		t.Fatalf("fee add: %+v", two)
	}
	if s := pathcost.Edge(pathcost.Link{RTTus: 10_000, Fee: pathcost.FeeOf(0, 0, 1000, false)}, pathcost.Bulk); s != 10_000+8*pathcost.ScarcityUsPerMiBForTest {
		t.Fatalf("scarcity: %d", s)
	}
}

func TestFeeBands(t *testing.T) {
	t.Parallel()

	if pathcost.FeeBand(pathcost.Fee{Exhausted: true}) != pathcost.BandExhausted || !pathcost.BandFee(pathcost.BandExhausted).Exhausted || pathcost.BandFee(pathcost.FeeBand(pathcost.Fee{UsPerMiB: 2000})).UsPerMiB == 0 {
		t.Fatal("fee bands")
	}
}

// Realtime flows weigh the loss of a carrier without
// unreliable datagrams more; with datagrams they weigh it as
// interactive flows do.
func TestRealtime(t *testing.T) {
	t.Parallel()

	dg := pathcost.Link{RTTus: 10_000, LossPPM: 10_000}
	tcp := dg
	tcp.NoDatagram = true
	if pathcost.Edge(dg, pathcost.Realtime) != pathcost.Edge(dg, pathcost.Interactive) {
		t.Fatal("datagram carrier: realtime = interactive")
	}
	if pathcost.Edge(tcp, pathcost.Realtime) <= pathcost.Edge(dg, pathcost.Realtime) {
		t.Fatal("a TCP-like carrier must cost realtime flows more under loss")
	}
	if pathcost.ClassOf(true, true) != pathcost.Realtime || pathcost.ClassOf(false, true) != pathcost.Bulk || pathcost.ClassOf(false, false) != pathcost.Interactive {
		t.Fatal("ClassOf")
	}
}

// Progress: within the period's pace a quota is free;
// running ahead it grows smoothly and without bound towards the end of
// the quota; spent is exhausted; a period just begun is floored.
func TestProgress(t *testing.T) {
	t.Parallel()

	const q = 1000
	if s, ex := pathcost.Progress(400, q, 500_000); s != 0 || ex {
		t.Fatalf("behind the pace: %d %v", s, ex)
	}
	s1, _ := pathcost.Progress(600, q, 500_000)
	s2, _ := pathcost.Progress(800, q, 500_000)
	s3, _ := pathcost.Progress(990, q, 500_000)
	if s1 == 0 || s2 <= s1 || s3 <= s2 {
		t.Fatalf("not rising: %d %d %d", s1, s2, s3)
	}
	if _, ex := pathcost.Progress(q, q, 500_000); !ex {
		t.Fatal("spent")
	}
}

func TestProgressElapsedAndNoQuota(t *testing.T) {
	t.Parallel()

	const q = 1000
	if s, ex := pathcost.Progress(5, q, 0); s != 0 || ex {
		t.Fatalf("a fresh period is floored at MinElapsedPPM: %d", s)
	}
	if s, ex := pathcost.Progress(1<<40, 0, 1); s != 0 || ex {
		t.Fatal("no quota is free")
	}
}

// Bands are one quantiser: monotone, BandUs inverts Band on the band
// centres, and exhaustion has its own band.
func TestBands(t *testing.T) {
	t.Parallel()

	prev := uint8(0)
	for us := uint64(0); us < 1<<34; us = us*2 + 1 {
		b := pathcost.Band(us)
		if b < prev {
			t.Fatalf("band not monotone at %d", us)
		}
		prev = b
	}
	for b := uint8(0); b <= pathcost.BandMax; b++ {
		if pathcost.Band(pathcost.BandUs(b)) != b {
			t.Fatalf("band %d -> %d us -> %d", b, pathcost.BandUs(b), pathcost.Band(pathcost.BandUs(b)))
		}
	}
	if pathcost.Band(pathcost.Exhausted) != pathcost.BandExhausted || pathcost.BandUs(pathcost.BandExhausted) != pathcost.Exhausted {
		t.Fatal("exhausted band")
	}
}

// The switch rule: 20 % cheaper.
func TestCheaper(t *testing.T) {
	t.Parallel()

	if pathcost.CheaperBy(81, 100, 20) || !pathcost.CheaperBy(80, 100, 20) || !pathcost.CheaperBy(75, 100, 25) || pathcost.CheaperBy(76, 100, 25) {
		t.Fatal("gain")
	}
}

func TestMovedUsesOldBaseline(t *testing.T) {
	t.Parallel()

	if pathcost.Moved(200, 120, 50) || !pathcost.Moved(120, 200, 50) || !pathcost.Moved(200, 100, 50) {
		t.Fatal("movement must be measured relative to the old cost")
	}
}

func TestArithmeticBoundaries(t *testing.T) {
	t.Parallel()

	h := pathcost.Hysteresis{}
	const high = uint64(1) << 63
	if h.Better(100, 100) || h.Pushed(100, 100) || pathcost.CheaperBy(101, 100, 101) || pathcost.Moved(high, high-1, 50) || !pathcost.Moved(high, 0, 50) || !pathcost.Moved(0, high, 50) {
		t.Fatal("percentage boundary")
	}
}

func TestCostArithmeticBoundaries(t *testing.T) {
	t.Parallel()

	links := make([]pathcost.Link, 16384)
	for i := range links {
		links[i].Fee.Exhausted = true
	}
	if pathcost.Path(links, pathcost.Bulk) < pathcost.Exhausted {
		t.Fatal("exhaustion wrapped")
	}
	if (pathcost.Fee{UsPerMiB: ^uint64(0)}).Add(pathcost.Fee{UsPerMiB: 1}).UsPerMiB != pathcost.Exhausted-1 {
		t.Fatal("fee wrapped")
	}
	a := pathcost.Link{LossPPM: 1 << 30, NoDatagram: true}
	b := a
	b.RTTus = 1000
	b.LossPPM = 1000000
	if pathcost.Edge(a, pathcost.Realtime) != pathcost.Edge(b, pathcost.Realtime) || (pathcost.Link{QueueUs: 1}).Unknown() {
		t.Fatal("effective measurement")
	}
}

func TestBiasCancellation(t *testing.T) {
	t.Parallel()

	const high = 1<<63 - 1
	if got := pathcost.Path([]pathcost.Link{{RTTus: 1000, BiasUs: high}, {RTTus: 1000, BiasUs: -high + 5}}, pathcost.Interactive); got != 2005 {
		t.Fatal(got)
	}
	if pathcost.AddBias(high, high) != high || pathcost.AddBias(-high-1, -high-1) != -high-1 {
		t.Fatal("bias saturation")
	}
}

func TestFeeCancellation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		class pathcost.Class
		links []pathcost.Link
		want  uint64
	}{
		{"single microsecond", pathcost.Bulk, []pathcost.Link{
			{RTTus: 1000, Fee: pathcost.Fee{UsPerMiB: 1 << 49}, BiasUs: -(1 << 53) - 1},
			{RTTus: 1000, Fee: pathcost.Fee{UsPerMiB: 1 << 49}},
		}, 1999},
		{"whole word carry", pathcost.Bulk, []pathcost.Link{
			{RTTus: 1000, Fee: pathcost.Fee{UsPerMiB: 1 << 61}, BiasUs: math.MinInt64},
			{RTTus: 1000, BiasUs: math.MinInt64},
		}, 2000},
		{"fraction below whole microsecond", pathcost.Interactive, []pathcost.Link{
			{RTTus: 1000, Fee: pathcost.Fee{UsPerMiB: math.MaxUint64}, BiasUs: -(1 << 58)},
		}, 999},
		{"fraction carried across links", pathcost.Realtime, []pathcost.Link{
			{RTTus: 1000, Fee: pathcost.Fee{UsPerMiB: math.MaxUint64}, BiasUs: -(1 << 58)},
			{RTTus: 1000, Fee: pathcost.Fee{UsPerMiB: 1}},
		}, 2000},
		{"fraction carried into transfer time", pathcost.Interactive, []pathcost.Link{
			{RTTus: 1000, Fee: pathcost.Fee{UsPerMiB: 32}, RateBps: 2 * pathcost.RefInteractiveForTest * 1_000_000},
		}, 1001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := pathcost.Path(tc.links, tc.class); got != tc.want {
				t.Fatalf("cost %d, want %d", got, tc.want)
			}
		})
	}
}
