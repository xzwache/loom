package provider

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strings"
)

// KeychainProgram is macOS's own security program.
const KeychainProgram = "/usr/bin/security"

const (
	keychainService = "loom"
	// security exits with the low byte of the macOS error code.
	keychainItemNotFound  = 44 // errSecItemNotFound
	keychainNoInteraction = 36 // errSecInteractionNotAllowed
)

// Keychain keeps credentials in the macOS login Keychain: one item per
// provider, service "loom", account the provider's name. It runs the security
// program, which then owns the items. A rebuilt loom is never asked for them,
// but neither is anything else that runs security as this user; the hard
// limits keep loom's own model from running it.
type Keychain struct {
	// Program is an absolute path, so that a security planted earlier on PATH
	// is never run.
	Program string
}

// Load fails with fs.ErrNotExist when nothing is saved for the provider.
func (k Keychain) Load(providerName string, credential any) error {
	output, err := k.run("", "find-generic-password", "-s", keychainService, "-a", providerName, "-w")
	if err != nil {
		return fmt.Errorf("load credentials error: %w", err)
	}
	// The JSON error is left out: it can quote the item.
	if json.Unmarshal(output, credential) != nil {
		return fmt.Errorf("load credentials: the Keychain item %s/%s is damaged; run `loom login %s` again", keychainService, providerName, providerName)
	}
	return nil
}

func (k Keychain) Save(providerName string, credential any) error {
	data, err := json.Marshal(credential)
	if err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	// On stdin, not as an argument, where ps would show it.
	command := fmt.Sprintf("add-generic-password -U -s %s -a %s -X %s\n", keychainService, providerName, hex.EncodeToString(data))
	if _, err := k.run(command, "-i"); err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	return nil
}

// Delete fails with fs.ErrNotExist when nothing is saved for the provider.
func (k Keychain) Delete(providerName string) error {
	if _, err := k.run("", "delete-generic-password", "-s", keychainService, "-a", providerName); err != nil {
		return fmt.Errorf("delete credentials: %w", err)
	}
	return nil
}

func (k Keychain) run(input string, args ...string) ([]byte, error) {
	command := exec.Command(k.Program, args...) //nolint:gosec // G204: Program is set by loom, not taken from input
	command.Stdin = strings.NewReader(input)
	output, err := command.Output()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		return output, err
	}
	switch exitError.ExitCode() {
	case keychainItemNotFound:
		return nil, fmt.Errorf("not in the Keychain: %w", fs.ErrNotExist)
	case keychainNoInteraction:
		return nil, errors.New("the login Keychain is locked and cannot ask for its password here (over SSH?); " +
			"unlock it with `security unlock-keychain`, or set the key's environment variable")
	}
	// stderr can repeat the command, and a saved one holds the secret.
	if input != "" {
		return nil, fmt.Errorf("%s exited with code %d", k.Program, exitError.ExitCode())
	}
	return nil, fmt.Errorf("%s: %s", k.Program, strings.TrimSpace(string(exitError.Stderr)))
}
