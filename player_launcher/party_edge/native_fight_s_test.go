package main

import (
	"encoding/binary"
	"testing"
)

func TestSNativeCombined(t *testing.T) {
	record := func(seq uint32, op byte) []byte {
		b := []byte{1, 0, 0, 0, 0, 10, 0, 2, 0, 8, 0, 1, op, 0, 0, 0, 0, 0, 42}
		binary.LittleEndian.PutUint32(b[1:], seq)
		return b
	}
	multi := func(seq, prior uint32, op byte) []byte {
		b := []byte{0, 3, 0, 0, 0, 0, 0, 0}
		binary.LittleEndian.PutUint32(b[2:], seq+1)
		return append(append(b, record(seq, op)...), record(prior, 7)...)
	}
	a, b := multi(40, 17, 12), multi(41, 18, 118)
	if !fightNeighbours(a, b) || fightNeighbours(a, multi(41, 17, 119)) || fightNeighbours(a, multi(41, 40, 118)) {
		t.Fatal("co-loss")
	}
	var c syncCountsS
	c.observe(a)
	c.observe(b)
	if c.AI != 2 || c.HP != 1 || c.Object != 1 || c.RetryTail != 2 {
		t.Fatal(c)
	}
	for _, op := range []byte{116, 117, 119, 120} {
		c.observe(record(44, op))
	}
	if c.Map != 1 || c.Dungeon != 1 || c.Request != 1 || c.Response != 1 {
		t.Fatal(c)
	}
	before := c
	c.observe(append(a, 1))
	if c != before {
		t.Fatal("partial parse")
	}
	for _, i := range []int{0, 1, 2, 6, 7, 8, 9, 13, 15, 16, 17, 27, 32, 34, 35, 36} {
		d := append([]byte(nil), b...)
		d[i] ^= 0x80
		if fightNeighbours(a, d) {
			t.Fatal(i)
		}
	}
}
