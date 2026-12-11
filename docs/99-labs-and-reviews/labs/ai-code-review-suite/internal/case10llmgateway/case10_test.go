package case10llmgateway

import (
	"bufio"
	"errors"
	"testing"
)

func TestCase10LLMGatewaySSEAndBilling(t *testing.T) {
	sum := RunDemo()

	if !errors.Is(sum.BuggyLargeFrameErr, bufio.ErrTooLong) {
		t.Fatalf("expected buggy bufio.Scanner to fail with ErrTooLong on 80KB SSE frame, got %v", sum.BuggyLargeFrameErr)
	}
	if sum.FixedLargeFrameChunks != 1 {
		t.Fatalf("expected fixed bufio.Reader to read 80KB SSE frame cleanly, got %d chunks", sum.FixedLargeFrameChunks)
	}
	if sum.BuggyBillingFailures == 0 || sum.BuggyBilledMicroUSD != 0 {
		t.Fatalf("expected buggy billing on canceled ctx to fail with 0 MicroUSD, got failures=%d billed=%d",
			sum.BuggyBillingFailures, sum.BuggyBilledMicroUSD)
	}
	if sum.FixedBillingFailures != 0 || sum.FixedBilledMicroUSD <= 0 {
		t.Fatalf("expected fixed WithoutCancel billing to succeed with >0 MicroUSD, got failures=%d billed=%d",
			sum.FixedBillingFailures, sum.FixedBilledMicroUSD)
	}
	if !sum.FloatSumHasDrift || sum.FixedExactMicroUSDSum != 100_000 {
		t.Fatalf("expected float drift and exact 100000 MicroUSD, got drift=%v micro=%d",
			sum.FloatSumHasDrift, sum.FixedExactMicroUSDSum)
	}
}
