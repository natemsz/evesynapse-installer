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
// width and leads with blank lines, so the bolt's top is never
// cut off at the terminal's edge.
func TestBoltHeaderCentered(t *testing.T) {
	m := model{frame: 0, width: 80}
	out := stripANSI(m.boltHeader())
	lines := strings.Split(out, "\n")
	// Two blank lines lead.
	if len(lines) < 2 || lines[0] != "" || lines[1] != "" {
		t.Fatalf("header does not lead with two blank lines: %q", lines[:2])
	}
	// The bolt block is 20 wide in an 80-wide terminal, so the
	// block's left edge sits at (80-20)/2 = 30: the widest bolt
	// line (no internal leading spaces) leads with exactly 30,
	// and no bolt line leads with fewer.
	bolt := lines[2:18]
	minLead := 1 << 30
	for _, ln := range bolt {
		if l := leadingSpaces(ln); l < minLead {
			minLead = l
		}
	}
	if minLead != 30 {
		t.Errorf("bolt block left edge at %d, want 30", minLead)
	}
	// The wordmark is 59 wide with no internal leading spaces,
	// so each of its lines leads with (80-59)/2 = 10.
	mark := lines[19:24]
	for i, ln := range mark {
		if got := leadingSpaces(ln); got != 10 {
			t.Errorf("wordmark line %d leads with %d spaces, want 10: %q", i, got, ln)
		}
	}
	if !strings.Contains(mark[0], "█████") {
		t.Errorf("wordmark does not read as block letters: %q", mark[0])
	}
	// The tagline and credits center on their own display
	// widths (lipgloss.Width, not len: the credits line holds a
	// multi-byte middle dot).
	for _, want := range []struct {
		line string
		want int
	}{
		{lines[25], (80 - lipgloss.Width(tagline)) / 2},
		{lines[26], (80 - lipgloss.Width(creditsLine)) / 2},
	} {
		if got := leadingSpaces(want.line); got != want.want {
			t.Errorf("line leads with %d spaces, want %d: %q", got, want.want, want.line)
		}
	}
}
