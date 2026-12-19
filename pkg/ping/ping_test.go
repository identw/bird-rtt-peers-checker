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

func TestHistory(t *testing.T) {
	h := NewHistory(10 * time.Minute)
	if _, sent := h.Loss(); sent != 0 {
		t.Fatalf("empty history counts %d packets", sent)
	}
	start := time.Unix(1_700_000_000, 0)
	// 20 windows of 30 packets: 10 minutes, 6 of 600 lost.
	for i := range 20 {
		lost := 0
		if i%3 == 0 && i < 18 { // windows 0, 3, ..., 15
			lost = 1
		}
		h.Add(start.Add(time.Duration(i)*30*time.Second), 30, 30-lost)
	}
	loss, sent := h.Loss()
	if sent != 600 || loss < 0.0099 || loss > 0.0101 {
		t.Fatalf("loss %v of %d packets, want 1%% of 600", loss, sent)
	}
	// The next window pushes the first (with a loss) out.
	h.Add(start.Add(20*30*time.Second), 30, 30)
	if loss, sent := h.Loss(); sent != 600 || loss > 0.0084 {
		t.Fatalf("after the span moved: loss %v of %d", loss, sent)
	}
	// Duplicates do not make a negative loss.
	h.Add(start.Add(21*30*time.Second), 30, 31)
	if loss, _ := h.Loss(); loss < 0 {
		t.Fatalf("negative loss %v", loss)
	}
}
