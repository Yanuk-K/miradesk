package opps

import "testing"

// Two live rows that came out of the first subject-capped scan wrong.
func TestSubjectOfLiveMisfits(t *testing.T) {
	// A main-dex perp carries no category; its coin is the only signal.
	if got := subjectOfPerp("XMR", ""); got != SubjectCrypto {
		t.Errorf("XMR with no category = %q, want crypto", got)
	}
	// The whole-word matcher saw "impeach" but not "impeached", so a politics
	// market fell to the sports tag on its event.
	if got := subjectOf("Pete Hegseth impeached by June 30, 2027?", nil, ""); got != SubjectPolitics {
		t.Errorf("impeached = %q, want politics", got)
	}
}
