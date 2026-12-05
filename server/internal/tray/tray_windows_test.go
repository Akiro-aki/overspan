package tray

import (
	"os"
	"testing"
	"time"
)

// TestLiveTray shows the icon for a moment: OVERSPAN_LIVE=1 on a desktop.
func TestLiveTray(t *testing.T) {
	if os.Getenv("OVERSPAN_LIVE") == "" {
		t.Skip("set OVERSPAN_LIVE=1 on a Windows desktop")
	}
	it, err := New("overspan-test", "Overspan test")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []Badge{BadgeNone, BadgeAttention, BadgeLive, BadgePaused} {
		it.Set(State{Badge: b, Tooltip: "Overspan test\nbadge", Menu: []MenuItem{{Label: "Head", Disabled: true}, {Separator: true}, {Label: "Sub", Children: []MenuItem{{Label: "A & B"}}}}})
		if it.icons[b] == 0 {
			t.Errorf("no icon for badge %d", b)
		}
		time.Sleep(300 * time.Millisecond)
	}
	it.Close()
}
