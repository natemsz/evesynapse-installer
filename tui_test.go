package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

func leadingSpaces(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }

// TestBoltHeaderCentered: the header is centered in the terminal
// width and leads with blank lines, so the logo's top is never
// cut off at the terminal's edge.
func TestBoltHeaderCentered(t *testing.T) {
	m := model{width: 80}
	out := stripANSI(m.boltHeader())
	lines := strings.Split(out, "\n")
	// Two blank lines lead.
	if len(lines) < 2 || lines[0] != "" || lines[1] != "" {
		t.Fatalf("header does not lead with two blank lines: %q", lines[:2])
	}
	// The logo block is centered: centerBlock prepends
	// (80 - maxLogoWidth)/2 spaces to every logo line, where
	// the widest logo line is 16 wide, so the pad is 32. The
	// logo's own lines carry their internal leading spaces,
	// so each centered line leads with 32 plus its own.
	maxW := 0
	for _, ln := range logoFull {
		if w := lipgloss.Width(ln); w > maxW {
			maxW = w
		}
	}
	pad := (80 - maxW) / 2
	logo := lines[2:16]
	for i, ln := range logo {
		want := pad + leadingSpaces(stripANSI(logoFull[i]))
		if got := leadingSpaces(ln); got != want {
			t.Errorf("logo line %d leads with %d spaces, want %d", i, got, want)
		}
	}
	// The logo carries the real logo's dot: the bright center
	// dot color appears in the unstripped header.
	if raw := m.boltHeader(); !strings.Contains(raw, "\x1b[38;2;255;246;230m") {
		t.Error("header is missing the logo's center dot color")
	}
	// The wordmark is two lines, 13 wide, so the block leads
	// with (80-13)/2 = 33. It sits at lines 18-19: two lead
	// lines, 14 logo lines, two blank lines. The bottom line
	// starts with EVE, so it leads with 33; the top line holds
	// only the A's apex, eight spaces in from the block's left
	// edge, so it leads with 33 + 8 = 41. The bottom line reads
	// EVE, the accent dot, SYN, the drawn A, PSE; the A is a
	// Λ with the dot for its crossbar set inside it at the
	// bridge, so the bottom line holds the block A "█▀█" and
	// no stray combining dot rides above the letter.
	markTop := lines[18]
	markBot := lines[19]
	if got := leadingSpaces(markTop); got != 41 {
		t.Errorf("wordmark top leads with %d spaces, want 41: %q", got, markTop)
	}
	if got := leadingSpaces(markBot); got != 33 {
		t.Errorf("wordmark bottom leads with %d spaces, want 33: %q", got, markBot)
	}
	if !strings.Contains(markBot, "EVE") || !strings.Contains(markBot, "SYN") || !strings.Contains(markBot, "PSE") {
		t.Errorf("wordmark does not read as the site wordmark: %q", markBot)
	}
	if !strings.Contains(markBot, "╱·╲") {
		t.Errorf("wordmark A is not drawn with the dot at the bridge: %q", markBot)
	}
	if strings.Contains(markBot, "Λ̇") || strings.Contains(markTop, "Λ̇") {
		t.Error("wordmark still carries the stray dot above the A")
	}
	// The tagline and credits center on their own display
	// widths (lipgloss.Width, not len: the credits line holds a
	// multi-byte middle dot).
	for _, want := range []struct {
		line string
		want int
	}{
		{lines[21], (80 - lipgloss.Width(tagline)) / 2},
		{lines[22], (80 - lipgloss.Width(creditsLine)) / 2},
	} {
		if got := leadingSpaces(want.line); got != want.want {
			t.Errorf("line leads with %d spaces, want %d: %q", got, want.want, want.line)
		}
	}
}

// TestBoltScale: a short or narrow terminal shrinks the logo
// to half size, which is the smallest it ever goes, and a
// roomy one keeps it full size.
func TestBoltScale(t *testing.T) {
	if got := boltScale(80, 40); got != 1 {
		t.Errorf("boltScale(80, 40) = %d, want 1", got)
	}
	if got := boltScale(80, 0); got != 1 {
		t.Errorf("boltScale(80, 0) = %d, want 1", got)
	}
	if got := boltScale(80, 28); got != 2 {
		t.Errorf("boltScale(80, 28) = %d, want 2", got)
	}
	if got := boltScale(80, 20); got != 2 {
		t.Errorf("boltScale(80, 20) = %d, want 2: half size is the minimum", got)
	}
	if got := boltScale(30, 40); got != 2 {
		t.Errorf("boltScale(30, 40) = %d, want 2", got)
	}
}
