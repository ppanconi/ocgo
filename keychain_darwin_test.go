//go:build darwin

package main

import "testing"

func TestParseKeychainInternetAccount(t *testing.T) {
	output := `keychain: "/Users/example/Library/Keychains/login.keychain-db"
class: "inet"
attributes:
    0x00000007 <blob>="vpn.example.org"
    "acct"<blob>="alice@example.org"
password: "secret"`

	got, ok := parseKeychainInternetAccount(output)
	if !ok {
		t.Fatal("parseKeychainInternetAccount() did not find an account")
	}
	if got != "alice@example.org" {
		t.Fatalf("parseKeychainInternetAccount() = %q, want %q", got, "alice@example.org")
	}
}
