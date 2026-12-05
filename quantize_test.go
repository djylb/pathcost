package pathcost_test

import (
	"testing"

	"github.com/djylb/pathcost"
)

func TestQuantizeRTTBoundaries(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ in, want uint32 }{
		{1, 1}, {999, 1}, {1_000, 1_000}, {1_999, 1_000}, {15_999, 15_000},
		{16_000, 16_000}, {17_999, 16_000}, {18_000, 18_000}, {31_999, 30_000},
		{32_000, 32_000}, {35_999, 32_000}, {36_000, 36_000},
		{1_048_576, 1_024_000}, {57_343_999, 53_248_000}, {57_344_000, 57_344_000},
		{pathcost.RTTMaxUs, 57_344_000}, {^uint32(0), 57_344_000},
	} {
		if got := pathcost.QuantizeRTT(tc.in); got != tc.want {
			t.Errorf("QuantizeRTT(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
	// Monotone, idempotent, and every octave from RTTFineUs has
	// RTTOctaveSteps buckets.
	prev, buckets := uint32(0), map[uint32]bool{}
	for us := uint32(1); us <= pathcost.RTTMaxUs; us += 97 {
		q := pathcost.QuantizeRTT(us)
		if q < prev || q > us || pathcost.QuantizeRTT(q) != q {
			t.Fatalf("QuantizeRTT(%d) = %d after %d", us, q, prev)
		}
		prev = q
		if us >= pathcost.RTTFineUs && us < 2*pathcost.RTTFineUs {
			buckets[q] = true
		}
	}
	if len(buckets) != pathcost.RTTOctaveSteps {
		t.Fatalf("%d buckets in the first octave", len(buckets))
	}
}

// Jitter inside a bucket leaves the cost, and so the order of paths,
// unchanged; the raw round trip stays on the link.
func TestQuantizeRTTJitter(t *testing.T) {
	t.Parallel()

	a := []pathcost.Link{{RTTus: 40_100, LossPPM: 1000}}
	b := []pathcost.Link{{RTTus: 43_900, LossPPM: 1000}}
	for _, c := range []pathcost.Class{pathcost.Interactive, pathcost.Bulk, pathcost.Realtime} {
		if pathcost.Path(a, c) != pathcost.Path(b, c) {
			t.Fatal(c)
		}
	}
	if a[0].RTTus != 40_100 {
		t.Fatal("raw RTT changed")
	}
	if pathcost.Path([]pathcost.Link{{RTTus: 44_000, LossPPM: 1000}}, pathcost.Interactive) <= pathcost.Path(b, pathcost.Interactive) {
		t.Fatal("next bucket not costlier")
	}
}
