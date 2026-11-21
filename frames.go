package main

// boltScaleMin and boltScaleMax bound how far the logo may
// shrink or grow: never smaller than half size, so it stays a
// readable logo, and never larger than its native full size,
// so a tall terminal does not blow it up. The scale is the
// divisor: 1 is full size, 2 is half.
const (
	boltScaleMin = 2
	boltScaleMax = 1
)

// boltScale picks how much to shrink the logo for a terminal
// of the given size, so it never runs off the top of a short
// or narrow screen. The full logo is 14 lines tall and 16
// wide; the header around it is 8 more lines. A terminal
// that cannot hold the full header with room for the form
// below it gets the logo at half size, which is the smallest
// it ever goes. An unknown size (0) keeps the full logo.
func boltScale(width, height int) int {
	scale := boltScaleMax
	if height > 0 && height < 32 {
		scale = boltScaleMin
	}
	if width > 0 && width < 40 {
		scale = boltScaleMin
	}
	return scale
}
