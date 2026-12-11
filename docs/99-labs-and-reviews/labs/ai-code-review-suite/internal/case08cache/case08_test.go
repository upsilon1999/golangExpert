package case08cache

import (
	"context"
	"errors"
	"testing"
)

func TestCase08CacheLockAndSingleflight(t *testing.T) {
	sum := RunDemo()

	if sum.BuggyWorkerBLockStillHeld {
		t.Fatalf("expected buggy bare DEL to wipe out Worker B's lock")
	}
	if !sum.FixedWorkerBLockStillHeld {
		t.Fatalf("expected fixed Lua unlock to protect Worker B's lock")
	}
	if !errors.Is(sum.BuggyHealthyCallerErr, context.DeadlineExceeded) {
		t.Fatalf("expected buggy singleflight to cascade cancel healthy caller, got err=%v", sum.BuggyHealthyCallerErr)
	}
	if sum.FixedHealthyCallerVal != "product-detail-v2" || sum.FixedDBHits != 1 {
		t.Fatalf("expected SafeSingleflight to return product-detail-v2 with 1 DB hit, got val=%q hits=%d",
			sum.FixedHealthyCallerVal, sum.FixedDBHits)
	}
}
