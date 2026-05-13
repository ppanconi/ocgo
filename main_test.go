package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

func TestParseArgsEnablesVerboseFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-v", "https://vpn.example.org/saml"},
		{"--verbose", "https://vpn.example.org/saml"},
	} {
		cfg, err := parseArgs(args)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.verbose {
			t.Fatalf("parseArgs(%v) verbose = false, want true", args)
		}
	}
}

func TestParseArgsDerivesAuthServerForKeychainSource(t *testing.T) {
	cfg, err := parseArgs([]string{"--auth-source", "keychain", "https://vpn.example.org/saml"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.authServerName != "vpn.example.org" {
		t.Fatalf("parseArgs() authServerName = %q, want %q", cfg.authServerName, "vpn.example.org")
	}
}

func TestParseArgsDerivesAuthServerForAutoSource(t *testing.T) {
	cfg, err := parseArgs([]string{"https://vpn.example.org/saml"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.authSource != "auto" {
		t.Fatalf("parseArgs() authSource = %q, want %q", cfg.authSource, "auto")
	}
	if cfg.authServerName != "vpn.example.org" {
		t.Fatalf("parseArgs() authServerName = %q, want %q", cfg.authServerName, "vpn.example.org")
	}
}

func TestConfigLogfWritesOnlyWhenVerbose(t *testing.T) {
	originalStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = originalStdout
	}()

	verboseCfg := config{verbose: true}
	verboseCfg.logf("hello %s", "world")

	quietCfg := config{verbose: false}
	quietCfg.logf("this should not appear")

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	if !strings.Contains(got, "[ocgo] hello world\n") {
		t.Fatalf("log output = %q, want verbose message", got)
	}
	if strings.Contains(got, "this should not appear") {
		t.Fatalf("log output = %q, unexpected quiet message", got)
	}
}

func TestLoadCredentialsUsesConfiguredSource(t *testing.T) {
	t.Setenv("OCGO_AUTH_USERNAME", "alice")
	t.Setenv("OCGO_AUTH_PASSWORD", "secret")

	got, err := loadCredentials(context.Background(), config{authSource: "env"})
	if err != nil {
		t.Fatal(err)
	}
	if got.username != "alice" || got.password != "secret" {
		t.Fatalf("loadCredentials() = %#v", got)
	}
}

func TestLoadCredentialsAutoPrefersEnvironmentOverride(t *testing.T) {
	t.Setenv("OCGO_AUTH_USERNAME", "alice")
	t.Setenv("OCGO_AUTH_PASSWORD", "secret")

	got, err := loadCredentials(context.Background(), config{authSource: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if got.username != "alice" || got.password != "secret" {
		t.Fatalf("loadCredentials() = %#v", got)
	}
}

func TestLoadCredentialsRejectsUnknownSource(t *testing.T) {
	_, err := loadCredentials(context.Background(), config{authSource: "mystery"})
	if err == nil {
		t.Fatal("loadCredentials() error = nil, want unsupported source error")
	}
}

func TestLoadCredentialsFromEnvRequiresBothFields(t *testing.T) {
	t.Setenv("OCGO_AUTH_USERNAME", "alice")
	t.Setenv("OCGO_AUTH_PASSWORD", "secret")

	got := loadCredentialsFromEnv()
	if !got.valid() {
		t.Fatal("loadCredentialsFromEnv() returned invalid credentials")
	}
	if got.username != "alice" || got.password != "secret" {
		t.Fatalf("loadCredentialsFromEnv() = %#v", got)
	}
}

func TestCredentialsValidRequiresUsernameAndPassword(t *testing.T) {
	tests := []struct {
		name string
		in   credentials
		want bool
	}{
		{
			name: "both fields set",
			in: credentials{
				username: "alice",
				password: "secret",
			},
			want: true,
		},
		{
			name: "missing username",
			in: credentials{
				password: "secret",
			},
		},
		{
			name: "missing password",
			in: credentials{
				username: "alice",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.in.valid(); got != tt.want {
				t.Fatalf("credentials.valid() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestShellCommandQuotesCookie(t *testing.T) {
	got := shellCommand([]string{
		"sudo",
		"openconnect",
		"--protocol=nc",
		"--cookie",
		"DSID=value with ' quote",
		"https://vpn.example.org/Linux",
	})

	want := `sudo openconnect --protocol=nc --cookie 'DSID=value with '"'"' quote' https://vpn.example.org/Linux`
	if got != want {
		t.Fatalf("shellCommand() = %q, want %q", got, want)
	}
}

func TestShellCommandLeavesSimpleArgumentsUnquoted(t *testing.T) {
	got := shellCommand([]string{
		"sudo",
		"openconnect",
		"--protocol=nc",
		"--cookie",
		"DSID=abc123",
		"https://vpn.example.org/Linux",
	})

	want := "sudo openconnect --protocol=nc --cookie DSID=abc123 https://vpn.example.org/Linux"
	if got != want {
		t.Fatalf("shellCommand() = %q, want %q", got, want)
	}
}

func TestContainsAnyIDMatchesWholeFieldsOnly(t *testing.T) {
	if !containsAnyID("ubuntu debian", "debian") {
		t.Fatal("containsAnyID() did not match an existing ID field")
	}
	if containsAnyID("notdebian", "debian") {
		t.Fatal("containsAnyID() matched a partial ID field")
	}
}

func TestReadOSRelease(t *testing.T) {
	path := t.TempDir() + "/os-release"
	if err := os.WriteFile(path, []byte("ID=ubuntu\nID_LIKE=\"debian\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := readOSRelease(path)
	if err != nil {
		t.Fatal(err)
	}
	if got["ID"] != "ubuntu" || got["ID_LIKE"] != "debian" {
		t.Fatalf("readOSRelease() = %#v", got)
	}
}

func TestOpenConnectInstallHintIncludesMacOS(t *testing.T) {
	got := genericOpenConnectInstallHint()
	if !strings.Contains(got, "macOS:          brew install openconnect") {
		t.Fatalf("genericOpenConnectInstallHint() = %q", got)
	}
}
