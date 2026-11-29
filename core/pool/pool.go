// Package pool provides size-classed byte buffer pools.
package pool

import "sync"

// FrameSize is the size of a frame buffer: header + max data payload.
const FrameSize = 7 + 16384

var frames = sync.Pool{New: func() any { b := make([]byte, FrameSize); return &b }}

// Get returns a buffer of length FrameSize.
func Get() *[]byte { return frames.Get().(*[]byte) }

// Put returns a buffer obtained from Get.
func Put(b *[]byte) {
	if b == nil || cap(*b) < FrameSize {
		return
	}
	*b = (*b)[:FrameSize]
	frames.Put(b)
}
