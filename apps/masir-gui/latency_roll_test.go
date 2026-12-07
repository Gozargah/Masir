package main

import (
	"bytes"
	"image"
	"testing"
	"time"
)

func TestLatencyDigitsRollBetweenValues(t *testing.T) {
	a := newTestApp(ukServers())
	a.open = sectionServers
	tt := tester(a)
	tt.Resize(float32(panelWidth), 800)
	tt.Advance(500 * time.Millisecond)
	box, ok := tt.Find("2,048")
	if !ok {
		t.Fatalf("no latency text: %v", tt.Texts())
	}
	crop := image.Rect(int(box.X)-2, int(box.Y)-2, int(box.X+box.W)+2, int(box.Y+box.H)+2)
	grab := func() []byte {
		img := tt.Image()
		b := img.Bounds()
		var buf bytes.Buffer
		for y := max(crop.Min.Y, b.Min.Y); y < min(crop.Max.Y, b.Max.Y); y++ {
			for x := max(crop.Min.X, b.Min.X); x < min(crop.Max.X, b.Max.X); x++ {
				r, g, bl, _ := img.At(x, y).RGBA()
				buf.WriteByte(byte(r >> 8))
				buf.WriteByte(byte(g >> 8))
				buf.WriteByte(byte(bl >> 8))
			}
		}
		return buf.Bytes()
	}
	before := grab()
	k := serverKey{"s1", "c1"}
	a.latency[k] = 2075
	bump(a.uiLatency)
	tt.Frame()
	mid := grab()
	tt.Advance(400 * time.Millisecond)
	after := grab()
	if bytes.Equal(mid, before) {
		t.Fatal("the digits jumped: the frame after the change already shows the old number")
	}
	if bytes.Equal(mid, after) {
		t.Fatal("the digits did not roll: the first frame already shows the new number")
	}
	if bytes.Equal(after, before) {
		t.Fatal("the number never changed")
	}
}
