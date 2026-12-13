// Package providertest provides test doubles for sign-in.
package providertest

import (
	"errors"
	"strings"

	"github.com/xzwache/loom/internal/provider"
)

// ScriptedTerminal gives its answers in order and records what it is told
// and asked.
type ScriptedTerminal struct {
	Answers []string
	Output  strings.Builder
	// Secrets counts the questions asked with AskSecret.
	Secrets int
}

var _ provider.Terminal = (*ScriptedTerminal)(nil)

func (t *ScriptedTerminal) Say(text string) { t.Output.WriteString(text + "\n") }

func (t *ScriptedTerminal) Ask(question string) (string, error) {
	t.Output.WriteString(question + "\n")
	if len(t.Answers) == 0 {
		return "", errors.New("providertest: no answer left for " + question)
	}
	answer := t.Answers[0]
	t.Answers = t.Answers[1:]
	return answer, nil
}

func (t *ScriptedTerminal) AskSecret(question string) (string, error) {
	t.Secrets++
	return t.Ask(question)
}

func (t *ScriptedTerminal) OpenBrowser(url string) error {
	t.Output.WriteString("browser: " + url + "\n")
	return nil
}
