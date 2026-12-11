package case06bigtable

import "testing"

func TestCase06BigTablePaginationAndExport(t *testing.T) {
	sum := RunDemo()

	if sum.BuggyRowsScanned < 190_000 || sum.BuggyQueryCount != 22 {
		t.Fatalf("expected buggy deep pagination + COUNT + N+1 to scan >=190k rows and run 22 queries, got scanned=%d queries=%d",
			sum.BuggyRowsScanned, sum.BuggyQueryCount)
	}
	if sum.FixedRowsScanned > 50 || sum.FixedQueryCount != 2 {
		t.Fatalf("expected fixed keyset + batch query to scan <=50 rows in 2 queries, got scanned=%d queries=%d",
			sum.FixedRowsScanned, sum.FixedQueryCount)
	}
	if sum.BuggyExportPeakRows != 100_000 {
		t.Fatalf("expected buggy export to buffer all 100000 rows, got %d", sum.BuggyExportPeakRows)
	}
	if sum.FixedExportPeakRows != 1000 || sum.FixedExportTotalRows != 100_000 {
		t.Fatalf("expected fixed streaming export peak=1000 total=100000, got peak=%d total=%d",
			sum.FixedExportPeakRows, sum.FixedExportTotalRows)
	}
}
