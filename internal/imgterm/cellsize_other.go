//go:build !unix

package imgterm

// CellPixels is unknown off Unix; Encode assumes 10×20.
func CellPixels() (int, int) { return 0, 0 }
