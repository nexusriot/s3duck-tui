//go:build unix

package imgterm

import (
	"os"

	"golang.org/x/sys/unix"
)

// CellPixels is a terminal cell's size in pixels, as the terminal reports
// it through TIOCGWINSZ; (0, 0) when it does not say (many leave the pixel
// fields zero, and Encode then assumes 10×20).
func CellPixels() (int, int) {
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 || ws.Xpixel == 0 || ws.Ypixel == 0 {
		return 0, 0
	}
	return int(ws.Xpixel) / int(ws.Col), int(ws.Ypixel) / int(ws.Row)
}
