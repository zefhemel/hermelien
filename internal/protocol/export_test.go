package protocol

import "reflect"

// FrameType returns the "t" tag of a frame value ("" if v is not a frame).
func FrameType(v any) string { return frameTable[reflect.TypeOf(v)].tag }

// DecodeServerFrame decodes a server → client frame into EventsFrame,
// SnapshotFrame, LiveFrame, AckFrame, ErrorFrame, PongFrame, SessionsChangedFrame or ChatClosedFrame.
func DecodeServerFrame(b []byte) (any, error) { return decodeFrame(b, false) }
