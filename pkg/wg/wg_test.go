package wg

import (
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	got, err := parse("pZ6bXZnkTjVnTRP0sFjMnAOd3hK5m8Hk8mQXm3WgK1k=\t1800000000\n")
	if err != nil || !got.Equal(time.Unix(1800000000, 0)) {
		t.Fatalf("%v %v", got, err)
	}
	got, err = parse("pZ6bXZnkTjVnTRP0sFjMnAOd3hK5m8Hk8mQXm3WgK1k=\t0\n")
	if err != nil || !got.IsZero() {
		t.Fatalf("no handshake yet: %v %v", got, err)
	}
	if _, err := parse("key\tsoon\n"); err == nil {
		t.Fatal("garbage parsed")
	}
}
