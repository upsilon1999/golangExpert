package case11rag

import "testing"

func TestCase11RAGChunkingHNSWAndTenantIsolation(t *testing.T) {
	sum := RunDemo()

	if sum.BuggyInvalidUTF8Chunks == 0 {
		t.Fatalf("expected buggy byte-slicing to corrupt Chinese UTF-8 chunks")
	}
	if sum.FixedInvalidUTF8Chunks != 0 {
		t.Fatalf("expected fixed rune-slicing to produce 0 invalid UTF-8 chunks, got %d", sum.FixedInvalidUTF8Chunks)
	}
	if sum.BuggyHNSWAligned || !sum.FixedHNSWAligned {
		t.Fatalf("HNSW alignment check mismatch: buggy=%v fixed=%v", sum.BuggyHNSWAligned, sum.FixedHNSWAligned)
	}
	if sum.BuggyCrossTenantLeaks == 0 {
		t.Fatalf("expected buggy RRF search to leak tenant-B document")
	}
	if sum.FixedCrossTenantLeaks != 0 {
		t.Fatalf("expected fixed RRF search to have 0 cross-tenant leaks, got %d", sum.FixedCrossTenantLeaks)
	}
}
