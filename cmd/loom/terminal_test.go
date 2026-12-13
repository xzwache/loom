package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"testing"
)

func newPipeTerminal(t *testing.T, ctx context.Context) (*terminal, *os.File) {
	t.Helper()
	input, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = keyboard.Close()
		_ = input.Close()
	})
	return &terminal{input: input, lines: bufio.NewReader(input), output: io.Discard, interrupted: ctx.Done()}, keyboard
}

func TestTerminalReadsOneLinePerQuestion(t *testing.T) {
	term, keyboard := newPipeTerminal(t, context.Background())
	if _, err := keyboard.WriteString("first\r\n\nthird\n"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"first", "", "third"} {
		if got, err := term.Ask("? "); err != nil || got != want {
			t.Errorf("Ask = %q, %v; want %q", got, err, want)
		}
	}
	_ = keyboard.Close()
	if _, err := term.Ask("? "); !errors.Is(err, io.EOF) {
		t.Errorf("Ask after the input closed = %v, want io.EOF", err)
	}
}

func TestTerminalStopsWaitingOnInterrupt(t *testing.T) {
	ctx, interrupt := context.WithCancel(context.Background())
	term, _ := newPipeTerminal(t, ctx)
	interrupt()
	if _, err := term.Ask("? "); !errors.Is(err, errInterrupted) {
		t.Errorf("Ask after an interrupt = %v, want errInterrupted", err)
	}
}

func TestTerminalNeverShowsASecretItCannotHide(t *testing.T) {
	term, keyboard := newPipeTerminal(t, context.Background())
	if _, err := keyboard.WriteString("sk-key\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := term.AskSecret("? "); err == nil {
		t.Errorf("AskSecret on a pipe = %q, want an error", got)
	}
}

func TestOpenTerminalRefusesOtherInput(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if _, ok := openTerminal(context.Background(), null, io.Discard); ok {
		t.Errorf("openTerminal(%s) = true, want false", os.DevNull)
	}
}
