package webui

import "testing"

func TestOnlyLiveStartForcesFollowing(t *testing.T) {
	for _, start := range []string{"end", "beginning", "recent", "offset", "timestamp"} {
		for _, follow := range []bool{false, true} {
			opts := ReadOptions{Topic: "orders", Partitions: []int32{0}, Start: start, Follow: follow,
				Recent: 100, Timestamp: "2026-01-01T00:00:00Z"}
			if err := opts.validate(); err != nil {
				t.Fatal(err)
			}
			if want := start == "end" || follow; opts.Follow != want {
				t.Errorf("start %s with follow %t: got %t, want %t", start, follow, opts.Follow, want)
			}
		}
	}
}
