package case03race

import "testing"

func TestCase03FixedCacheAndBoundedFanOut(t *testing.T) {
	sum := RunDemo()
	if sum.FixedHits != 1000 {
		t.Fatalf("expected 1000 exact hits under concurrency, got %d", sum.FixedHits)
	}
	if sum.BuggyPeakInFlight <= 12 {
		t.Fatalf("expected buggy unbounded fan-out to spike far beyond limit 8, got peak %d", sum.BuggyPeakInFlight)
	}
	if sum.FixedPeakInFlight > 8 {
		t.Fatalf("expected fixed bounded fan-out peak <= 8, got %d", sum.FixedPeakInFlight)
	}
}
