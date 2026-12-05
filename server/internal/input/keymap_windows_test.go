package input

import "testing"

func TestEveryKeyReachesWindows(t *testing.T) {
	for name, code := range keymap {
		if _, ok := keyFor(code); !ok {
			t.Errorf("%s (evdev %d) has no Windows key", name, code)
		}
	}
	for _, c := range punct {
		if _, ok := keyFor(c.code); !ok {
			t.Errorf("evdev %d has no Windows key", c.code)
		}
	}
}
