package case09mq

import "testing"

func TestCase09MQOutboxIdempotencyAndDLQ(t *testing.T) {
	sum := RunDemo()

	if !sum.BuggyOrderSavedButEventLost {
		t.Fatalf("expected buggy dual-write to leave order saved with 0 MQ events")
	}
	if !sum.FixedOutboxDeliveredAfterUp {
		t.Fatalf("expected fixed Outbox + Relay to deliver event once broker recovers")
	}
	if !sum.BuggyBlockedOnPoison || sum.BuggyDoubleCharged != 200 {
		t.Fatalf("expected buggy consumer to double-charge 200 and block on poison, got %+v", sum)
	}
	if sum.FixedHealthyProcessed != 2 || sum.FixedExactCharged != 300 || sum.FixedDLQCount != 1 {
		t.Fatalf("expected fixed consumer to process 2 unique healthy orders (total=300) and route 1 poison to DLQ, got %+v", sum)
	}
}
