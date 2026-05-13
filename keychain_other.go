//go:build !darwin

package main

import (
	"context"
	"fmt"
	"runtime"
)

func loadCredentialsFromKeychain(_ context.Context, _ config) (credentials, error) {
	return credentials{}, fmt.Errorf("auth source %q is not supported on %s", "keychain", runtime.GOOS)
}
