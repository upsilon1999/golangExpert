package lab02connpool

import (
	"testing"
	"time"
)

func TestHTTPPoolReuseReproAndFix(t *testing.T) {
	buggy, fixed, err := RunHTTPPoolComparison(80, 12)
	if err != nil {
		t.Fatalf("RunHTTPPoolComparison failed: %v", err)
	}

	if buggy.NewTCPConns < 60 {
		t.Fatalf("expected buggy client (undrained body) to open nearly 80 TCP conns, got %d", buggy.NewTCPConns)
	}
	if fixed.NewTCPConns > 16 {
		t.Fatalf("expected fixed client to reuse connections (<=16 new TCP conns), got %d", fixed.NewTCPConns)
	}

	t.Logf("HTTP Pool | Buggy: %d reqs -> %d TCP conns (reuse %.1f%%) | Fixed: %d reqs -> %d TCP conns (reuse %.1f%%)",
		buggy.Requests, buggy.NewTCPConns, buggy.ReuseRatePct,
		fixed.Requests, fixed.NewTCPConns, fixed.ReuseRatePct)
}

func TestDBPoolExhaustionReproAndFix(t *testing.T) {
	buggy, fixed := RunDBPoolComparison(5, 30, 2*time.Millisecond)

	if buggy.LeakedConns != 5 {
		t.Fatalf("expected buggy pool to exhaust all 5 connections, got leaked=%d", buggy.LeakedConns)
	}
	if buggy.AcquireTimeouts == 0 {
		t.Fatalf("expected buggy pool to suffer acquire timeouts after exhaustion")
	}

	if fixed.LeakedConns != 0 || fixed.AcquireTimeouts != 0 || fixed.Succeeded != 30 {
		t.Fatalf("expected fixed pool 30/30 success with 0 leaks, got %+v", fixed)
	}

	t.Logf("DB Pool   | Buggy: ok=%d timeout=%d leaked=%d/%d | Fixed: ok=%d timeout=%d leaked=%d/%d",
		buggy.Succeeded, buggy.AcquireTimeouts, buggy.LeakedConns, buggy.MaxConns,
		fixed.Succeeded, fixed.AcquireTimeouts, fixed.LeakedConns, fixed.MaxConns)
}
