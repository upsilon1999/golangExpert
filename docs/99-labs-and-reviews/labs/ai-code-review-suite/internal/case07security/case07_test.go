package case07security

import "testing"

func TestCase07SecurityRedLines(t *testing.T) {
	sum := RunDemo()

	if !sum.BuggyJSONLeaksPasswordHash || sum.FixedJSONLeaksPasswordHash {
		t.Fatalf("password hash JSON redline check failed: %+v", sum)
	}
	if !sum.BuggySQLiPayloadInjected || !sum.FixedSQLiRejected {
		t.Fatalf("SQLi ORDER BY whitelist check failed: %+v", sum)
	}
	if !sum.BuggyIDORLeakedOtherUser || !sum.FixedIDORBlocked {
		t.Fatalf("IDOR user_id binding check failed: %+v", sum)
	}
	if !sum.BuggyAlgNoneAccepted || !sum.FixedAlgNoneRejected {
		t.Fatalf("JWT alg whitelist check failed: %+v", sum)
	}
}
