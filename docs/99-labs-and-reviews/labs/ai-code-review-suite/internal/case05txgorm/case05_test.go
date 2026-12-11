package case05txgorm

import "testing"

func TestCase05TxAndGORMTraps(t *testing.T) {
	sum := RunDemo()

	if sum.BuggyOversellSuccessCount <= 1 {
		t.Fatalf("expected buggy check-then-act debit to oversell (>1 successes), got %d", sum.BuggyOversellSuccessCount)
	}
	if sum.FixedAtomicSuccessCount != 1 {
		t.Fatalf("expected fixed atomic debit to allow exactly 1 success, got %d", sum.FixedAtomicSuccessCount)
	}

	// Buggy GORM 零值更新未生效 + 事务逃逸导致回滚失败（余额从 100 变成 70）
	if !sum.BuggyAccountActiveAfter || sum.BuggyAccountQuotaAfter != 500 {
		t.Fatalf("expected buggy struct update to silently drop false/0 zero values, got active=%v quota=%d",
			sum.BuggyAccountActiveAfter, sum.BuggyAccountQuotaAfter)
	}
	if sum.BuggyBalanceAfterRollback != 70 {
		t.Fatalf("expected buggy tx using outer db to leak balance=70 after rollback, got %d", sum.BuggyBalanceAfterRollback)
	}

	// Fixed 显式零值更新生效 + 事务回滚余额保持 100
	if sum.FixedAccountActiveAfter || sum.FixedAccountQuotaAfter != 0 {
		t.Fatalf("expected fixed map update to set active=false quota=0, got active=%v quota=%d",
			sum.FixedAccountActiveAfter, sum.FixedAccountQuotaAfter)
	}
	if sum.FixedBalanceAfterRollback != 100 {
		t.Fatalf("expected fixed tx rollback to preserve balance=100, got %d", sum.FixedBalanceAfterRollback)
	}
}
