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
	for _, ln := range logoFrames[0] {
		if w := lipgloss.Width(ln); w > maxW {
			maxW = w
		}
	}
	pad := (80 - maxW) / 2
	logo := lines[2:16]
	for i, ln := range logo {
		want := pad + leadingSpaces(stripANSI(logoFrames[0][i]))
		if got := leadingSpaces(ln); got != want {
			t.Errorf("logo line %d leads with %d spaces, want %d", i, got, want)
		}
	}
	// The logo carries the real logo's dot: the bright center
	// dot color appears in the unstripped header.
	if raw := m.boltHeader(); !strings.Contains(raw, "\x1b[38;2;255;246;230m") {
		t.Error("header is missing the logo's center dot color")
	}
	// The wordmark is the traced Braille wordmark, 4 lines, 72 wide,
	// so the block leads with (80-72)/2 = 4. It sits at lines 18-21:
	// two lead lines, 14 logo lines, two blank lines. The traced
	// wordmark reads EVE·SYNAPSE in Braille dots; the A is the Λ
	// with its dot, as the SVG draws it.
	mark := lines[18:22]
	if len(mark) != 4 {
		t.Fatalf("wordmark is %d lines, want 4", len(mark))
	}
	for i, ln := range mark {
		if got := leadingSpaces(ln); got != 4 {
			t.Errorf("wordmark line %d leads with %d spaces, want 4: %q", i, got, ln)
		}
	}
	joined := strings.Join(mark, "\n")
	// The Braille wordmark carries no ASCII letters; check it is
	// non-blank and spans the expected width. Each line leads with
	// the 4-space center pad, so the content width is the line
	// width minus the pad.
	if strings.TrimSpace(joined) == "" {
		t.Error("wordmark is blank")
	}
	if w := lipgloss.Width(mark[0]) - 4; w != 72 {
		t.Errorf("wordmark line 0 content is %d wide, want 72", w)
	}
	// The tagline and credits center on their own display
	// widths (lipgloss.Width, not len: the credits line holds a
	// multi-byte middle dot).
	for _, want := range []struct {
		line string
		want int
	}{
		{lines[23], (80 - lipgloss.Width(tagline)) / 2},
		{lines[24], (80 - lipgloss.Width(creditsLine)) / 2},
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
