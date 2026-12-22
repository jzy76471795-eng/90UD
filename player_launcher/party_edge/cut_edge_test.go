package main

import "testing"

func TestCutRequiresWholeOrderedDatagrams(t *testing.T) {
	var left, right cutLane
	if !left.report().matches(right.report()) {
		t.Fatal("empty")
	}
	for _, chunk := range []string{"ab", "c", "again", "again"} {
		left.record([]byte(chunk), true)
	}
	for _, bad := range [][]string{{"a", "bc", "again", "again"}, {"c", "ab", "again", "again"}, {"ab", "c", "again"}, {"ab", "c", "again", "again", "again"}, {"ab", "c", "again", "new"}} {
		var b cutLane
		for _, chunk := range bad {
			b.record([]byte(chunk), false)
		}
		if left.report().matches(b.report()) {
			t.Fatal("missing, reordered, extra or changed body permitted a cut")
		}
	}
	for _, chunk := range []string{"ab", "c", "again", "again"} {
		right.record([]byte(chunk), false)
	}
	right.record([]byte("return"), true)
	if left.report().matches(right.report()) {
		t.Fatal("one-way confirmed")
	}
	left.record([]byte("return"), false)
	if !left.report().matches(right.report()) {
		t.Fatal("did not drain both ways")
	}
}
