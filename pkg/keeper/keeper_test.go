package keeper

import "testing"

func TestVoteFailsOnTwoOfTheLastThree(t *testing.T) {
	v := &vote{ok: true}
	for i, step := range []struct {
		pass, ok bool
	}{
		{false, true},  // one failure is noise
		{true, true},   //
		{false, false}, // two of the last three
		{false, false}, //
		{true, false},  // still two of the last three
		{true, true},   // one failure left in the window
	} {
		v.record(step.pass)
		if v.ok != step.ok {
			t.Fatalf("step %d: ok = %v, want %v", i, v.ok, step.ok)
		}
	}
}
