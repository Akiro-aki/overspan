package input

// The Injector API is the same on every platform: buttons and keys are evdev
// codes (keymap.go), and the pointer and pen cover the whole desktop in
// 0..AbsMax.

const (
	BtnLeft   = 0x110
	BtnRight  = 0x111
	BtnMiddle = 0x112
	BtnSide   = 0x113
	BtnExtra  = 0x114

	// AbsMax is the resolution of the absolute axes.
	AbsMax = 65535

	// PressureMax is the resolution of the pressure axis.
	PressureMax = 4095
)

// PenState is one pen sample from a viewer.
type PenState struct {
	X, Y         int32 // 0..AbsMax over the desktop
	Pressure     int32 // 0..PressureMax
	TiltX, TiltY int32 // degrees
	InRange      bool  // hovering or touching
	Touching     bool
	Barrel       bool // first side button
	Eraser       bool
}

func clamp(v int32) int32 { return max(0, min(AbsMax, v)) }

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}
