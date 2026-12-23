package main

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// TestScreenFitsAndCenters: at any terminal size the screen stays
// inside the terminal, and its content has even side margins.
func TestScreenFitsAndCenters(t *testing.T) {
	for _, size := range [][2]int{{60, 20}, {80, 24}, {100, 32}, {120, 40}, {200, 60}} {
		w, h := size[0], size[1]
		lines := strings.Split(stripANSI(compose(w, h, 0, center(w, "body"))), "\n")
		if len(lines) > h {
			t.Errorf("%dx%d: screen is %d lines tall", w, h, len(lines))
		}
		left, right := w, w
		for _, ln := range lines {
			if lipgloss.Width(ln) > w {
				t.Errorf("%dx%d: line is %d wide", w, h, lipgloss.Width(ln))
			}
			if strings.TrimSpace(ln) == "" {
				continue
			}
			left = min(left, len(ln)-len(strings.TrimLeft(ln, " ")))
			trimmed := strings.TrimRight(ln, " ")
			right = min(right, w-lipgloss.Width(trimmed))
		}
		if d := left - right; d < -1 || d > 1 {
			t.Errorf("%dx%d: margins are %d left and %d right", w, h, left, right)
		}
	}
}

// TestFailedScreenShowsTheError: the failure screen names the step
// and the reason, not only the progress lines before it.
func TestFailedScreenShowsTheError(t *testing.T) {
	m := newModel(&answers{dbLocal: true}, false)
	m.width, m.height = 80, 24
	next, _ := m.Update(installDoneMsg{err: errors.New("the server log says why"), output: "Starting PostgreSQL...\n"})
	screen := stripANSI(next.View())
	for _, want := range []string{"The install stopped at:", "the server log says why", "Starting PostgreSQL..."} {
		if !strings.Contains(screen, want) {
			t.Errorf("the screen does not show %q:\n%s", want, screen)
		}
	}
}

// TestAutostartCanBeTurnedOff: the question starts on yes, and the
// other answer reaches the review.
func TestAutostartCanBeTurnedOff(t *testing.T) {
	m := newModel(&answers{autostart: true, given: map[string]bool{}}, false)
	m.width, m.height = 100, 60
	m.enterStage(stageAutostart)
	if m.choice != 0 {
		t.Errorf("the question starts on answer %d, want the recommended one", m.choice)
	}
	var next tea.Model = m
	next, _ = next.Update(tea.KeyMsg{Type: tea.KeyDown})
	next, _ = next.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if next.(model).a.autostart {
		t.Error("choosing the other answer left autostart on")
	}
	if screen := stripANSI(next.View()); !strings.Contains(screen, autostartLabel()) {
		t.Errorf("the review does not list the choice:\n%s", screen)
	}
}
