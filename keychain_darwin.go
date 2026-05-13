//go:build darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

var keychainAccountPattern = regexp.MustCompile(`"acct"<blob>="([^"]+)"`)

func loadCredentialsFromKeychain(ctx context.Context, cfg config) (credentials, error) {
	password, err := findKeychainInternetPassword(ctx, cfg)
	if err != nil {
		return credentials{}, err
	}

	account := cfg.authAccount
	if account == "" {
		account, err = findKeychainInternetAccount(ctx, cfg)
		if err != nil {
			return credentials{}, err
		}
	}
	if account == "" {
		return credentials{}, errors.New("keychain credential lookup did not return an account name")
	}

	return credentials{
		username: account,
		password: password,
	}, nil
}

func findKeychainInternetPassword(ctx context.Context, cfg config) (string, error) {
	args := []string{"find-internet-password", "-w", "-s", cfg.authServerName}
	if cfg.authAccount != "" {
		args = append(args, "-a", cfg.authAccount)
	}
	if cfg.authKeychain != "" {
		args = append(args, cfg.authKeychain)
	}

	output, err := exec.CommandContext(ctx, "security", args...).Output()
	if err != nil {
		return "", fmt.Errorf("find keychain password: %w", err)
	}

	password := strings.TrimSpace(string(output))
	if password == "" {
		return "", errors.New("keychain password lookup returned an empty password")
	}
	return password, nil
}

func findKeychainInternetAccount(ctx context.Context, cfg config) (string, error) {
	args := []string{"find-internet-password", "-g", "-s", cfg.authServerName}
	if cfg.authKeychain != "" {
		args = append(args, cfg.authKeychain)
	}

	output, err := exec.CommandContext(ctx, "security", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("find keychain account: %w", err)
	}

	account, ok := parseKeychainInternetAccount(string(output))
	if !ok {
		return "", errors.New("could not parse keychain account name")
	}
	return account, nil
}

func parseKeychainInternetAccount(output string) (string, bool) {
	matches := keychainAccountPattern.FindStringSubmatch(output)
	if len(matches) != 2 || matches[1] == "" {
		return "", false
	}
	return matches[1], true
}
