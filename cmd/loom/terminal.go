package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/xzwache/loom/internal/provider"
)

var errInterrupted = errors.New("interrupted")

// terminal asks the person at the keyboard.
type terminal struct {
	input       *os.File
	lines       *bufio.Reader
	output      io.Writer
	interrupted <-chan struct{}
}

var _ provider.Terminal = (*terminal)(nil)

// openTerminal reports false when input is not a terminal. Questions end
// with errInterrupted when ctx does.
func openTerminal(ctx context.Context, input *os.File, output io.Writer) (provider.Terminal, bool) {
	if !isTerminal(input) {
		return nil, false
	}
	return &terminal{input: input, lines: bufio.NewReader(input), output: output, interrupted: ctx.Done()}, true
}

func (t *terminal) Say(text string) { fmt.Fprintln(t.output, text) }

func (t *terminal) Ask(question string) (string, error) {
	fmt.Fprint(t.output, question)
	return t.readLine()
}

func (t *terminal) AskSecret(question string) (string, error) {
	fmt.Fprint(t.output, question)
	showInput, err := hideInput(t.input)
	if err != nil {
		return "", fmt.Errorf("hide input ended with error: %w", err)
	}
	answer, readErr := t.readLine()
	fmt.Fprintln(t.output)
	return answer, errors.Join(readErr, showInput())
}

// readLine waits in a goroutine, because a read from a terminal cannot be
// cancelled. After an interrupt the goroutine lasts until loom exits, which
// is next.
func (t *terminal) readLine() (string, error) {
	type line struct {
		text string
		err  error
	}
	read := make(chan line, 1)
	go func() {
		text, err := t.lines.ReadString('\n')
		read <- line{text, err}
	}()
	select {
	case <-t.interrupted:
		return "", errInterrupted
	case got := <-read:
		if got.err != nil {
			return "", fmt.Errorf("read the answer: %w", got.err)
		}
		return strings.TrimRight(got.text, "\r\n"), nil
	}
}

func (t *terminal) OpenBrowser(url string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if err := exec.Command(opener, url).Run(); err != nil { //nolint:gosec // G204: a fixed program; the URL comes from a provider adapter
		return fmt.Errorf("open the browser: %w", err)
	}
	return nil
}
