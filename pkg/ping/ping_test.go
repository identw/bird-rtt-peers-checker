package ping

import (
	"testing"
	"time"
)

func TestBaselineIsTheMinimumOfTheLastDay(t *testing.T) {
	var b Baseline
	start := time.Unix(1_800_000_000, 0)
	b.Add(start, 40*time.Millisecond)
	b.Add(start.Add(time.Hour), 30*time.Millisecond)
	b.Add(start.Add(2*time.Hour), 50*time.Millisecond)
	if v := b.Value(); v != 30*time.Millisecond {
		t.Fatalf("baseline %v", v)
	}

	// A day later the 30 ms hour is gone.
	b.Add(start.Add(25*time.Hour), 60*time.Millisecond)
	if v := b.Value(); v != 50*time.Millisecond {
		t.Fatalf("baseline after a day %v", v)
	}

	// After a long silence nothing old is left.
	b.Add(start.Add(100*time.Hour), 70*time.Millisecond)
	if v := b.Value(); v != 70*time.Millisecond {
		t.Fatalf("baseline after silence %v", v)
	}
}

func TestBaselineIgnoresWindowsWithoutReplies(t *testing.T) {
	var b Baseline
	b.Add(time.Now(), 0)
	if b.Value() != 0 {
		t.Fatal("no data, still a baseline")
	}
}
