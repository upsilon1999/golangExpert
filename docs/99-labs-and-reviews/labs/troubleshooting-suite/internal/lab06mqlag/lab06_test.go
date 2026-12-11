package lab06mqlag

import "testing"

func TestMQLagPoisonPillAndIdempotency(t *testing.T) {
	buggy, fixed, dlq := RunComparison()

	// 验证 Buggy：卡死在 Offset 5，剩余 15 条 Lag 堆积，且前 3 条重投导致 3 笔双倍扣款
	if buggy.RemainingLag != 15 {
		t.Fatalf("expected buggy consumer to stall with Lag=15, got %d", buggy.RemainingLag)
	}
	if buggy.DoubleChargeCount != 3 {
		t.Fatalf("expected buggy non-idempotent consumer to suffer 3 double charges, got %d", buggy.DoubleChargeCount)
	}

	// 验证 Fixed：1 条毒丸送入 DLQ，Lag 清零，19 笔合法订单不多不少每笔只扣 1 次（19,000 分）
	if fixed.RemainingLag != 0 {
		t.Fatalf("expected fixed consumer to drain Lag to 0, got %d", fixed.RemainingLag)
	}
	if fixed.DLQCount != 1 || len(dlq) != 1 || dlq[0].OriginalOffset != 5 {
		t.Fatalf("expected 1 poison pill at offset 5 routed to DLQ, got %+v", dlq)
	}
	if fixed.DoubleChargeCount != 0 {
		t.Fatalf("expected 0 double charges with idempotency table, got %d", fixed.DoubleChargeCount)
	}
	if fixed.UniqueOrdersPaid != 19 || fixed.TotalChargedCents != 19000 {
		t.Fatalf("expected 19 unique orders totaling 19000 cents, got unique=%d cents=%d",
			fixed.UniqueOrdersPaid, fixed.TotalChargedCents)
	}

	t.Logf("Buggy: committed=%d lag=%d dlq=%d doubleCharges=%d totalCents=%d",
		buggy.CommittedOffset, buggy.RemainingLag, buggy.DLQCount, buggy.DoubleChargeCount, buggy.TotalChargedCents)
	t.Logf("Fixed: committed=%d lag=%d dlq=%d doubleCharges=%d totalCents=%d (19 valid orders x 1000)",
		fixed.CommittedOffset, fixed.RemainingLag, fixed.DLQCount, fixed.DoubleChargeCount, fixed.TotalChargedCents)
}
