// Command superbadger is a terminal chat client for a superbadger server.
package main

import (
	"flag"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"

	"superbadger-tui/internal/config"
	"superbadger-tui/internal/ui"
)

const (
	// Save the mode first and restore it after, rather than forcing it off:
	// some terminals (VTE) have it on by default.
	altScrollOn  = "\x1b[?1007s\x1b[?1007h"
	altScrollOff = "\x1b[?1007r"
)

func main() {
	server := flag.String("server", "", "server URL (overrides the saved setting for this run)")
	token := flag.String("token", "", "auth token (overrides the saved setting for this run)")
	noSplash := flag.Bool("no-splash", false, "skip the launch art")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: superbadger [--server URL] [--token TOKEN] [--no-splash]")
		flag.PrintDefaults()
	}
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "superbadger: reading config:", err)
		os.Exit(1)
	}
	// Flags apply to this run only; they are never written to the config file.
	cfg.Override(*server, *token, *noSplash)

	// Ask the terminal for its default text and page colors (OSC 10/11) for
	// the "terminal" theme's dim shades. Done before the program owns the
	// terminal; termenv fences the query with a cursor report every terminal
	// answers, and skips it under tmux/screen, so this doesn't stall.
	out := termenv.NewOutput(os.Stdout)
	if fg, ok := out.ForegroundColor().(termenv.RGBColor); ok {
		if bg, ok := out.BackgroundColor().(termenv.RGBColor); ok {
			ui.SetHostColors(string(fg), string(bg))
		}
	}

	// The mouse is deliberately not captured, so the terminal keeps native
	// highlight, copy and paste. For the wheel, ask for alternate scroll mode
	// (DECSET 1007): on the full screen, terminals that support it send wheel
	// turns as up/down arrows, which scroll the chat. Terminals without it
	// ignore the request; the keyboard still scrolls.
	fmt.Fprint(os.Stdout, altScrollOn)
	p := tea.NewProgram(ui.New(cfg), tea.WithAltScreen(), tea.WithReportFocus())
	_, err = p.Run()
	fmt.Fprint(os.Stdout, altScrollOff)
	if err != nil {
		fmt.Fprintln(os.Stderr, "superbadger:", err)
		os.Exit(1)
	}
}
