package main

import "testing"

func TestRawSubQueueDropsOldest(t *testing.T) {
	sub := newRawSub()
	const extra = 3
	for i := 0; i < rawSubBuffer+extra; i++ {
		sub.push(rawFrame{data: []byte{byte(i), byte(i >> 8)}})
	}
	for i := extra; i < rawSubBuffer+extra; i++ {
		frame, ok := sub.pop()
		if !ok {
			t.Fatalf("queue empty at frame %d", i)
		}
		if len(frame.data) != 2 || int(frame.data[0])|int(frame.data[1])<<8 != i {
			t.Fatalf("frame %d: got data %v", i, frame.data)
		}
	}
	if frame, ok := sub.pop(); ok {
		t.Fatalf("queue has extra frame %v", frame.data)
	}
}
