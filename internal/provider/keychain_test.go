package provider_test

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/provider"
)

// fakeSecurityFolder, when set, makes the test binary act as the security
// program, with its items as files in that folder. The real Keychain is never
// touched.
const fakeSecurityFolder = "LOOM_TEST_FAKE_SECURITY"

func TestMain(m *testing.M) {
	if folder := os.Getenv(fakeSecurityFolder); folder != "" {
		os.Exit(fakeSecurity(folder, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeSecurity(folder string, args []string) int {
	arguments, err := os.OpenFile(filepath.Join(folder, "arguments"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 1
	}
	defer arguments.Close()
	fmt.Fprintln(arguments, strings.Join(args, " "))
	if _, err := os.Stat(filepath.Join(folder, "locked")); err == nil {
		fmt.Fprintln(os.Stderr, "security: User interaction is not allowed.")
		return 36
	}
	if len(args) == 1 && args[0] == "-i" {
		line, _ := io.ReadAll(os.Stdin)
		args = strings.Fields(string(line))
	}
	options := map[string]string{}
	for i := 1; i+1 < len(args); i++ {
		if args[i] == "-s" || args[i] == "-a" || args[i] == "-X" {
			options[args[i]] = args[i+1]
			i++
		}
	}
	item := filepath.Join(folder, options["-s"]+"."+options["-a"])
	switch args[0] {
	case "find-generic-password":
		data, err := os.ReadFile(item)
		if err != nil {
			fmt.Fprintln(os.Stderr, "security: The specified item could not be found in the keychain.")
			return 44
		}
		fmt.Println(string(data))
	case "add-generic-password":
		data, err := hex.DecodeString(options["-X"])
		if err != nil || os.WriteFile(item, data, 0o600) != nil {
			return 1
		}
	case "delete-generic-password":
		if os.Remove(item) != nil {
			return 44
		}
	default:
		fmt.Fprintln(os.Stderr, "security: unknown command "+args[0])
		return 1
	}
	return 0
}

// newFakeKeychain returns a Keychain on the fake security, and its folder.
func newFakeKeychain(t *testing.T) (*provider.Keychain, string) {
	t.Helper()
	folder := t.TempDir()
	t.Setenv(fakeSecurityFolder, folder)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &provider.Keychain{Program: program}, folder
}

func TestKeychainSavesLoadsAndDeletes(t *testing.T) {
	keychain, folder := newFakeKeychain(t)
	var got map[string]string
	if err := keychain.Load("openai", &got); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Load before Save = %v, want fs.ErrNotExist", err)
	}
	for _, value := range []string{"first", "second"} {
		if err := keychain.Save("openai", map[string]string{"api_key": value}); err != nil {
			t.Fatalf("Save error: %v", err)
		}
	}
	if err := keychain.Load("openai", &got); err != nil || got["api_key"] != "second" {
		t.Errorf("Load = %v, %v; want the second key", got, err)
	}
	if err := keychain.Delete("openai"); err != nil {
		t.Errorf("Delete error: %v", err)
	}
	if err := keychain.Delete("openai"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("second Delete = %v, want fs.ErrNotExist", err)
	}
	arguments, err := os.ReadFile(filepath.Join(folder, "arguments"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(arguments), "second") || strings.Contains(string(arguments), hex.EncodeToString([]byte("second"))) {
		t.Errorf("the key was passed as an argument, where ps shows it:\n%s", arguments)
	}
}

func TestKeychainLockedIsAClearError(t *testing.T) {
	keychain, folder := newFakeKeychain(t)
	if err := os.WriteFile(filepath.Join(folder, "locked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := keychain.Load("anthropic", &struct{}{})
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "Keychain is locked") {
		t.Errorf("Load = %v, want a locked Keychain error, not 'not saved'", err)
	}
}

func TestKeychainDamagedItem(t *testing.T) {
	keychain, folder := newFakeKeychain(t)
	if err := os.WriteFile(filepath.Join(folder, "loom.anthropic"), []byte("sk-in-the-wrong-place"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := keychain.Load("anthropic", &struct{}{})
	if err == nil || !strings.Contains(err.Error(), "is damaged") || strings.Contains(err.Error(), "sk-in") {
		t.Errorf("Load = %v, want it damaged, without quoting the item", err)
	}
}

func newKeychainAPIKey(t *testing.T, dir, environmentKey string) apiKeyFixture {
	t.Helper()
	keychain, _ := newFakeKeychain(t)
	fixture := newAPIKey(t, provider.AnthropicAPI, dir, environmentKey)
	fixture.options.Keychain = keychain
	fixture.APIKey = provider.NewAPIKey(fixture.options)
	return fixture
}

func TestAPIKeyInTheKeychain(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := newKeychainAPIKey(t, dir, "")
	terminal, err := signIn(t, p, "sk-saved")
	if err != nil {
		t.Fatalf("SignIn error: %v", err)
	}
	if output := terminal.Output.String(); !strings.Contains(output, "Saved in the Keychain.") {
		t.Errorf("sign-in says %q, want it saved in the Keychain", output)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a key file was written: %v", entries)
	}
	want := provider.Status{SignedIn: true, Account: "saved key"}
	if status, err := p.Status(ctx); err != nil || status != want {
		t.Errorf("status = %+v, %v; want %+v", status, err, want)
	}
	if _, err := p.NewModel(ctx); err != nil || *p.usedKey != "sk-saved" {
		t.Errorf("model key = %q, %v; want the Keychain's", *p.usedKey, err)
	}
	if err := p.SignOut(ctx); err != nil {
		t.Fatalf("SignOut error: %v", err)
	}
	if err := p.SignOut(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Errorf("second SignOut = %v, want ErrNotSignedIn", err)
	}
}

func TestAKeyFileIsMovedOnlyByLogin(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	file := filepath.Join(dir, "anthropic.json")
	if err := os.WriteFile(file, []byte(`{"api_key":"sk-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newKeychainAPIKey(t, dir, "")
	if _, err := p.NewModel(ctx); err != nil || *p.usedKey != "sk-old" {
		t.Errorf("model key = %q, %v; want the file's", *p.usedKey, err)
	}
	status, err := p.Status(ctx)
	if err != nil || !status.SignedIn || !strings.Contains(status.Detail, "loom login anthropic` moves it to the Keychain") {
		t.Errorf("status = %+v, %v; want it to say how to move the key", status, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("the key file is gone without a login: %v", err)
	}

	terminal, err := signIn(t, p, "sk-new")
	if err != nil {
		t.Fatalf("SignIn error: %v", err)
	}
	if output := terminal.Output.String(); !strings.Contains(output, "the old key file is deleted") {
		t.Errorf("sign-in says %q, want it to say the file is deleted", output)
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the key file is still there: %v", err)
	}
	if status, err := p.Status(ctx); err != nil || status.Detail != "" {
		t.Errorf("status after login = %+v, %v; want the Keychain key", status, err)
	}
}

func TestALockedKeychainDoesNotFallBackToTheFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "anthropic.json"), []byte(`{"api_key":"sk-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newKeychainAPIKey(t, dir, "")
	if err := os.WriteFile(filepath.Join(os.Getenv(fakeSecurityFolder), "locked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.NewModel(context.Background()); err == nil || !strings.Contains(err.Error(), "Keychain is locked") {
		t.Errorf("NewModel = %v, want the locked Keychain error", err)
	}
	if *p.usedKey != "" {
		t.Errorf("used key %q from the file", *p.usedKey)
	}
}
