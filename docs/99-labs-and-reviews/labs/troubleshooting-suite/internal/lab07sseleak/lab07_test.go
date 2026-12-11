package lab07sseleak

import "testing"

func TestSSEClientDisconnectStopLossAndBilling(t *testing.T) {
	buggy, fixed, err := RunComparison()
	if err != nil {
		t.Fatalf("RunComparison failed: %v", err)
	}

	// 验证 Buggy：客户端只看 3 个 token 就走了，上游却白白烧完全部 30 个 token，且记账失败！
	if buggy.UpstreamBurnedTokens != 30 {
		t.Fatalf("expected buggy gateway to burn all 30 upstream tokens after disconnect, got %d", buggy.UpstreamBurnedTokens)
	}
	if buggy.BillingWriteFailures == 0 {
		t.Fatalf("expected buggy gateway billing to fail because r.Context() was already cancelled")
	}

	// 验证 Fixed：客户端断开后上游被迅速掐断（远小于 30），并且已吐出的 token 准确记入 MicroUSD 账本！
	if !fixed.UpstreamAbortedEarly {
		t.Fatalf("expected fixed gateway to abort upstream stream early on client disconnect")
	}
	if fixed.UpstreamBurnedTokens >= 15 {
		t.Fatalf("expected fixed gateway to stop burning tokens quickly (<15), got %d", fixed.UpstreamBurnedTokens)
	}
	if fixed.BillingWriteFailures != 0 || fixed.BilledMicroUSD <= 0 {
		t.Fatalf("expected fixed gateway to record MicroUSD billing via WithoutCancel, got billed=%d failures=%d",
			fixed.BilledMicroUSD, fixed.BillingWriteFailures)
	}

	t.Logf("Buggy: clientGot=%d upstreamBurned=%d/30 aborted=%v billedMicroUSD=%d billFails=%d",
		buggy.ClientReceivedTokens, buggy.UpstreamBurnedTokens, buggy.UpstreamAbortedEarly,
		buggy.BilledMicroUSD, buggy.BillingWriteFailures)
	t.Logf("Fixed: clientGot=%d upstreamBurned=%d/30 aborted=%v billedMicroUSD=%d billFails=%d",
		fixed.ClientReceivedTokens, fixed.UpstreamBurnedTokens, fixed.UpstreamAbortedEarly,
		fixed.BilledMicroUSD, fixed.BillingWriteFailures)
}
