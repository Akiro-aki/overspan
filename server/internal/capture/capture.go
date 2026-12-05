// Package capture produces raw frames from one monitor.
package capture

import "overspan/internal/encode"

// Capturer yields frames of one output. Next may block until the screen
// changes. Close (from any goroutine) unblocks it.
type Capturer interface {
	Next(full bool) (*encode.Raw, error)
	Close()
}
