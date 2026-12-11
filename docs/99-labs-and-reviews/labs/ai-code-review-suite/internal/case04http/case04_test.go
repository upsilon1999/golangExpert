package case04http

import "testing"

func TestCase04HTTPAndGinTraps(t *testing.T) {
	sum := RunDemo()

	if !sum.BuggyUnauthorizedExecuted {
		t.Fatalf("expected buggy auth middleware to execute handler despite Abort")
	}
	if sum.FixedUnauthorizedExecuted {
		t.Fatalf("expected fixed auth middleware to block handler after Abort")
	}
	if sum.BuggyAuditRecordedUser != "user-B" {
		t.Fatalf("expected buggy async context reuse to misattribute audit to user-B, got %s", sum.BuggyAuditRecordedUser)
	}
	if sum.FixedAuditRecordedUser != "user-A" {
		t.Fatalf("expected fixed async handler to record user-A, got %s", sum.FixedAuditRecordedUser)
	}
	if sum.BuggyNewTCPConns < 8 {
		t.Fatalf("expected buggy client to open ~10 TCP connections, got %d", sum.BuggyNewTCPConns)
	}
	if sum.FixedNewTCPConns != 1 {
		t.Fatalf("expected fixed pooled client to reuse 1 TCP connection across 10 requests, got %d", sum.FixedNewTCPConns)
	}
}
