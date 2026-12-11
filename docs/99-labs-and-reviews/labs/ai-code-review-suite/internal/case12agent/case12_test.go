package case12agent

import "testing"

func TestCase12AgentGuardrailsAndStateMachine(t *testing.T) {
	sum := RunDemo()

	if sum.BuggyStepsBurned != 50 || sum.FixedStepsBurned > 2 {
		t.Fatalf("expected buggy loop to burn 50 steps and fixed breaker to stop at <=2, got buggy=%d fixed=%d",
			sum.BuggyStepsBurned, sum.FixedStepsBurned)
	}
	if sum.BuggyAccessedTenant != "tenant-VICTIM" || sum.FixedAccessedTenant != "tenant-A" {
		t.Fatalf("expected buggy tool to leak tenant-VICTIM and fixed to enforce tenant-A, got buggy=%s fixed=%s",
			sum.BuggyAccessedTenant, sum.FixedAccessedTenant)
	}
	if sum.BuggyTicketsCreated != 3 || sum.FixedTicketsCreated != 1 {
		t.Fatalf("expected buggy retries to create 3 duplicate tickets and fixed idempotency to create 1, got buggy=%d fixed=%d",
			sum.BuggyTicketsCreated, sum.FixedTicketsCreated)
	}
	if sum.BuggyStatusAfterAbort != "RUNNING" || sum.FixedStatusAfterAbort != "FAILED_CIRCUIT_OPEN" {
		t.Fatalf("expected buggy zombie RUNNING and fixed FAILED_CIRCUIT_OPEN, got buggy=%s fixed=%s",
			sum.BuggyStatusAfterAbort, sum.FixedStatusAfterAbort)
	}
}
