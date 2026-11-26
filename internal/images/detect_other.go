//go:build !unix

package images

import (
	"os"
	"time"
)

// DetectKitty guesses kitty graphics support from the environment on
// platforms where the terminal cannot be queried.
func DetectKitty(time.Duration) bool {
	return os.Getenv("KITTY_WINDOW_ID") != "" || os.Getenv("TERM") == "xterm-kitty" ||
		os.Getenv("TERM_PROGRAM") == "ghostty"
}

// CellSize is unknown on this platform.
func CellSize() (w, h int) { return 0, 0 }
