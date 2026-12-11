package lab05avalanche

import (
	"testing"
	"time"
)

func TestCacheAvalancheAndStampedeReproAndFix(t *testing.T) {
	buggyS, fixedS := RunHotKeyStampedeComparison(200)

	if buggyS.DBHits < 150 {
		t.Fatalf("expected buggy cache stampede to hit DB >=150 times, got %d", buggyS.DBHits)
	}
	if fixedS.DBHits != 1 {
		t.Fatalf("expected SafeSingleflight to coalesce 200 concurrent misses into 1 DB hit, got %d", fixedS.DBHits)
	}
	if fixedS.Succeeded < 198 {
		t.Fatalf("expected non-cancelled peers to succeed even when caller 0 cancels, got ok=%d cancelled=%d",
			fixedS.Succeeded, fixedS.CallerCancelled)
	}

	buggyA, fixedA := RunTTLAvalancheComparison(500, 60*time.Second, 30*time.Second)
	if buggyA.ExpiredAtBaseT != 500 || buggyA.DistinctBuckets != 1 {
		t.Fatalf("expected fixed TTL to expire all 500 keys in 1 second bucket, got %+v", buggyA)
	}
	if fixedA.DistinctBuckets < 15 {
		t.Fatalf("expected jittered TTL to spread expirations across >=15 second buckets, got %+v", fixedA)
	}

	t.Logf("HotKey Stampede | Buggy DB hits: %d/200 | Fixed DB hits: %d/200 (ok=%d, caller0Cancelled=%d)",
		buggyS.DBHits, fixedS.DBHits, fixedS.Succeeded, fixedS.CallerCancelled)
	t.Logf("TTL Avalanche   | Buggy: %d keys die in %d bucket | Fixed: spread across %d second buckets",
		buggyA.ExpiredAtBaseT, buggyA.DistinctBuckets, fixedA.DistinctBuckets)
}
