package lab04deadlock

import "testing"

func TestDeadlockReproAndFixedOrdering(t *testing.T) {
	buggy, fixed := RunComparison(20)

	if buggy.Deadlocks == 0 {
		t.Fatalf("expected buggy unordered locking to trigger SQLSTATE 40P01 deadlocks, got 0")
	}
	if buggy.InitialSum != buggy.FinalSum {
		t.Fatalf("money conservation violated in buggy run: init=%d final=%d", buggy.InitialSum, buggy.FinalSum)
	}

	if fixed.Deadlocks != 0 {
		t.Fatalf("expected 0 deadlocks with fixed global lock order, got %d", fixed.Deadlocks)
	}
	if fixed.Succeeded != fixed.TotalTransfers {
		t.Fatalf("expected all %d transfers to succeed, got %d", fixed.TotalTransfers, fixed.Succeeded)
	}
	if fixed.InitialSum != fixed.FinalSum {
		t.Fatalf("money conservation violated in fixed run: init=%d final=%d", fixed.InitialSum, fixed.FinalSum)
	}

	t.Logf("Buggy (unordered): ok=%d/%d deadlocks=%d (40P01) | Fixed (id ASC): ok=%d/%d deadlocks=%d",
		buggy.Succeeded, buggy.TotalTransfers, buggy.Deadlocks,
		fixed.Succeeded, fixed.TotalTransfers, fixed.Deadlocks)
}
