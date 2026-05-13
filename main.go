package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
)

const defaultClickLink = "#continue > a:nth-child(1)"

type config struct {
	server         string
	cookieName     string
	clickLink      string
	timeout        time.Duration
	noConnect      bool
	verbose        bool
	authSource     string
	authAccount    string
	authKeychain   string
	authServerName string
}

type credentials struct {
	username string
	password string
}

type formFillResult struct {
	filled    bool
	submitted bool
}

func main() {
	cfg, err := parseArgs(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatal(err)
	}

	if !cfg.noConnect {
		cfg.logf("checking for openconnect in PATH")
		if err := ensureOpenConnectAvailable(); err != nil {
			log.Fatal(err)
		}
		cfg.logf("requesting sudo authorization for VPN startup")
		if err := authorizeVPN(); err != nil {
			log.Fatal(err)
		}
	}

	cfg.logf("starting browser authentication flow for %s", cfg.server)
	cookie, err := extractCookie(context.Background(), cfg)
	if err != nil {
		log.Fatal(err)
	}
	cfg.logf("captured cookie %q", cfg.cookieName)

	if cfg.noConnect {
		printOpenConnectCommand(cfg.server, cfg.cookieName, cookie)
		return
	}

	cfg.logf("starting openconnect")
	if err := startVPN(cfg.server, cfg.cookieName, cookie); err != nil {
		log.Fatal(err)
	}
}

func parseArgs(args []string) (config, error) {
	fs := flag.NewFlagSet("ocgo", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	cfg := config{}
	fs.StringVar(&cfg.cookieName, "n", "DSID", "name of the cookie")
	fs.StringVar(&cfg.cookieName, "name", "DSID", "name of the cookie")
	fs.StringVar(&cfg.clickLink, "click-link", defaultClickLink, "CSS selector of a link to click after each page load, if present")
	fs.DurationVar(&cfg.timeout, "timeout", 10*time.Minute, "maximum time to wait for the cookie")
	fs.BoolVar(&cfg.noConnect, "no-c", false, "print the OpenConnect command after login instead of asking sudo and starting the VPN")
	fs.BoolVar(&cfg.verbose, "v", false, "print verbose progress logs to stdout")
	fs.BoolVar(&cfg.verbose, "verbose", false, "print verbose progress logs to stdout")
	fs.StringVar(&cfg.authSource, "auth-source", "auto", "credential source to use for browser form prefilling: auto, none, env, or keychain")
	fs.StringVar(&cfg.authAccount, "auth-account", "", "account or username to use when retrieving authentication credentials")
	fs.StringVar(&cfg.authKeychain, "auth-keychain", "", "macOS keychain path to search instead of the default keychain search list")
	fs.StringVar(&cfg.authServerName, "auth-server", "", "server name to use when retrieving keychain internet-password credentials; defaults to the server URL host")

	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: %s [options] <server-url>\n\n", fs.Name())
		fmt.Fprintln(fs.Output(), "Open SSO/SAML page to retrieve an authentication cookie for Pulse Connect Secure VPN.")
		fmt.Fprintln(fs.Output(), "\nOptions:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return config{}, err
	}

	if fs.NArg() != 1 {
		fs.Usage()
		return config{}, errors.New("server URL is required")
	}

	cfg.server = fs.Arg(0)
	if (cfg.authSource == "keychain" || cfg.authSource == "auto") && cfg.authServerName == "" {
		serverURL, err := url.Parse(cfg.server)
		if err != nil {
			return config{}, fmt.Errorf("parse server URL for auth lookup: %w", err)
		}
		if serverURL.Hostname() == "" {
			return config{}, errors.New("server URL must include a hostname")
		}
		cfg.authServerName = serverURL.Hostname()
	}
	return cfg, nil
}

func (cfg config) logf(format string, args ...any) {
	if !cfg.verbose {
		return
	}
	fmt.Fprintf(os.Stdout, "[ocgo] "+format+"\n", args...)
}

func extractCookie(parent context.Context, cfg config) (string, error) {
	if cfg.timeout <= 0 {
		cfg.timeout = 10 * time.Minute
	}

	cfg.logf("loading credentials using auth source %q", cfg.authSource)
	creds, err := loadCredentials(parent, cfg)
	if err != nil {
		return "", err
	}
	if creds.valid() {
		cfg.logf("loaded credentials for account %q", creds.username)
	} else {
		cfg.logf("no credentials available; continuing with manual login")
	}

	userDataDir, err := os.MkdirTemp("", "ocgo-chrome-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(userDataDir)
	cfg.logf("using temporary Chrome profile at %s", userDataDir)
	if err := disableChromePasswordManager(userDataDir); err != nil {
		return "", err
	}

	allocOpts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.UserDataDir(userDataDir),
		chromedp.Flag("headless", false),
		chromedp.Flag("window-size", "460,600"),
		chromedp.Flag("app", cfg.server),
		chromedp.Flag("enable-automation", false),
		// chromedp.Flag("disable-gpu", false),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("no-default-browser-check", true),
		chromedp.Flag("disable-save-password-bubble", true),
		chromedp.Flag("disable-features", "PasswordManagerOnboarding,PasswordManagerAccountStorage,PasswordLeakDetection"),
	)
	if chromePath := findChromePath(); chromePath != "" {
		allocOpts = append(allocOpts, chromedp.ExecPath(chromePath))
		cfg.logf("using browser executable %s", chromePath)
	}

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(parent, allocOpts...)
	defer cancelAlloc()

	ctx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()

	ctx, cancelTimeout := context.WithTimeout(ctx, cfg.timeout)
	defer cancelTimeout()

	if err := chromedp.Run(ctx, network.Enable(), chromedp.Navigate(cfg.server)); err != nil {
		return "", err
	}
	cfg.logf("browser opened; waiting for cookie %q", cfg.cookieName)

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("cookie %q was not found before timeout: %w", cfg.cookieName, ctx.Err())
		case <-ticker.C:
			if creds.valid() {
				result, err := fillCredentialsIfPresent(ctx, creds)
				if err != nil {
					cfg.logf("credential prefill skipped: %v", err)
				} else if result.filled {
					cfg.logf("filled credentials into the authentication form")
					if result.submitted {
						cfg.logf("submitted the authentication form automatically")
					}
				}
			}

			if cfg.clickLink != "" {
				clicked, err := clickIfPresent(ctx, cfg.clickLink)
				if err != nil {
					cfg.logf("automatic click skipped for selector %q: %v", cfg.clickLink, err)
				} else if clicked {
					cfg.logf("clicked element matching selector %q", cfg.clickLink)
				}
			}

			value, found, err := readCookie(ctx, cfg.cookieName)
			if err != nil {
				return "", err
			}
			if found {
				cfg.logf("detected cookie %q in browser storage", cfg.cookieName)
				return value, nil
			}
		}
	}
}

func loadCredentialsFromEnv() credentials {
	return credentials{
		username: os.Getenv("OCGO_AUTH_USERNAME"),
		password: os.Getenv("OCGO_AUTH_PASSWORD"),
	}
}

func loadCredentials(ctx context.Context, cfg config) (credentials, error) {
	switch cfg.authSource {
	case "none":
		cfg.logf("credential prefill disabled")
		return credentials{}, nil
	case "", "auto":
		if creds := loadCredentialsFromEnv(); creds.valid() {
			cfg.logf("using credentials from environment variables")
			return creds, nil
		}
		creds, err := loadCredentialsFromDefaultStore(ctx, cfg)
		if err != nil {
			cfg.logf("default credential store lookup failed: %v", err)
			return credentials{}, nil
		}
		if creds.valid() {
			cfg.logf("using credentials from the default platform store")
		}
		return creds, nil
	case "env":
		cfg.logf("using environment-variable credentials")
		return loadCredentialsFromEnv(), nil
	case "keychain":
		cfg.logf("using macOS Keychain credentials")
		return loadCredentialsFromKeychain(ctx, cfg)
	default:
		return credentials{}, fmt.Errorf("unsupported auth source %q", cfg.authSource)
	}
}

func loadCredentialsFromDefaultStore(ctx context.Context, cfg config) (credentials, error) {
	switch runtime.GOOS {
	case "darwin":
		return loadCredentialsFromKeychain(ctx, cfg)
	default:
		return credentials{}, nil
	}
}

func (c credentials) valid() bool {
	return c.username != "" && c.password != ""
}

func fillCredentialsIfPresent(ctx context.Context, creds credentials) (formFillResult, error) {
	if !creds.valid() {
		return formFillResult{}, nil
	}

	usernameJSON, err := json.Marshal(creds.username)
	if err != nil {
		return formFillResult{}, err
	}
	passwordJSON, err := json.Marshal(creds.password)
	if err != nil {
		return formFillResult{}, err
	}

	var result formFillResult
	err = chromedp.Run(ctx, chromedp.EvaluateAsDevTools(
		fmt.Sprintf(`(() => {
			const username = %s;
			const password = %s;

			const isVisible = (element) => {
				if (!element || element.disabled || element.readOnly) {
					return false;
				}
				const style = window.getComputedStyle(element);
				return style.display !== "none" && style.visibility !== "hidden";
			};

			const usernameSelectors = [
				'input[autocomplete="username"]',
				'input[name="username"]',
				'input[name="user"]',
				'input[name="email"]',
				'input[id="username"]',
				'input[id="email"]',
				'input[type="email"]',
				'input[type="text"]'
			];
			const passwordSelectors = [
				'input[autocomplete="current-password"]',
				'input[name="password"]',
				'input[id="password"]',
				'input[type="password"]'
			];

			const findField = (selectors) => {
				for (const selector of selectors) {
					for (const element of document.querySelectorAll(selector)) {
						if (isVisible(element)) {
							return element;
						}
					}
				}
				return null;
			};

			const fillField = (element, value) => {
				if (!element || element.value === value) {
					return false;
				}
				element.focus();
				element.value = value;
				element.dispatchEvent(new Event('input', { bubbles: true }));
				element.dispatchEvent(new Event('change', { bubbles: true }));
				return true;
			};

			const submitForm = (usernameField, passwordField) => {
				if (!usernameField || !passwordField) {
					return false;
				}

				const form = passwordField.form || usernameField.form || passwordField.closest('form') || usernameField.closest('form');
				if (!form || form.dataset.ocgoSubmitted === "true") {
					return false;
				}

				const submitButtonSelectors = [
					'button[type="submit"]',
					'input[type="submit"]',
					'button:not([type])'
				];
				for (const selector of submitButtonSelectors) {
					for (const button of form.querySelectorAll(selector)) {
						if (isVisible(button) && !button.disabled) {
							form.dataset.ocgoSubmitted = "true";
							button.click();
							return true;
						}
					}
				}

				if (typeof form.requestSubmit === "function") {
					form.dataset.ocgoSubmitted = "true";
					form.requestSubmit();
					return true;
				}

				if (typeof form.submit === "function") {
					form.dataset.ocgoSubmitted = "true";
					form.submit();
					return true;
				}

				return false;
			};

			const usernameField = findField(usernameSelectors);
			const passwordField = findField(passwordSelectors);
			const filledUsername = fillField(usernameField, username);
			const filledPassword = fillField(passwordField, password);
			const shouldSubmit =
				usernameField &&
				passwordField &&
				usernameField.value === username &&
				passwordField.value === password &&
				(filledUsername || filledPassword);
			const submitted = shouldSubmit ? submitForm(usernameField, passwordField) : false;
			return {
				filled: filledUsername || filledPassword,
				submitted
			};
		})()`, usernameJSON, passwordJSON),
		&result,
	))
	if err != nil {
		return formFillResult{}, err
	}
	return result, nil
}

func clickIfPresent(ctx context.Context, selector string) (bool, error) {
	var clicked bool
	selectorJSON, err := json.Marshal(selector)
	if err != nil {
		return false, err
	}

	err = chromedp.Run(ctx, chromedp.EvaluateAsDevTools(
		fmt.Sprintf(`(() => {
			const selector = %s;
			const link = document.querySelector(selector);
			if (link && typeof link.click === "function" && link.dataset.ocgoClicked !== "true") {
				link.dataset.ocgoClicked = "true";
				link.click();
				return true;
			}
			return false;
		})()`, selectorJSON),
		&clicked,
	))
	if err != nil {
		return false, err
	}
	return clicked, nil
}

func readCookie(ctx context.Context, name string) (string, bool, error) {
	var cookies []*network.Cookie
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		cookies, err = storage.GetCookies().Do(ctx)
		return err
	}))
	if err != nil {
		return "", false, err
	}

	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie.Value, true, nil
		}
	}

	return "", false, nil
}

func startVPN(server, cookieName, cookieValue string) error {
	cmd := openConnectCommand(server)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}

	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return err
	}

	if _, err := fmt.Fprintf(stdin, "%s=%s", cookieName, cookieValue); err != nil {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		return err
	}
	if err := stdin.Close(); err != nil {
		_ = cmd.Process.Kill()
		return err
	}

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("VPN disconnected: %w", err)
	}
	return nil
}

func printOpenConnectCommand(server, cookieName, cookieValue string) {
	fmt.Printf("\nAuthorization succeeded.\n\nTo start the VPN session, run:\n\n  %s\n\n",
		shellCommand([]string{
			"sudo",
			"openconnect",
			"--protocol=nc",
			"--cookie",
			fmt.Sprintf("%s=%s", cookieName, cookieValue),
			server,
		}),
	)
}

func shellCommand(args []string) string {
	command := ""
	for i, arg := range args {
		if i > 0 {
			command += " "
		}
		command += shellQuote(arg)
	}
	return command
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}

	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == '.' || r == '/' || r == ':' || r == '=' {
			continue
		}
		return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
	}
	return s
}

func authorizeVPN() error {
	if os.Geteuid() == 0 {
		return nil
	}

	cmd := exec.Command("sudo", "-v")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sudo authorization failed: %w", err)
	}
	return nil
}

func ensureOpenConnectAvailable() error {
	if _, err := exec.LookPath("openconnect"); err == nil {
		return nil
	}

	return fmt.Errorf("openconnect command was not found.\n\nInstall OpenConnect for your operating system, then run ocgo again:\n\n%s",
		openConnectInstallHint(),
	)
}

func openConnectInstallHint() string {
	if runtime.GOOS == "darwin" {
		return "  brew install openconnect"
	}

	osRelease, err := readOSRelease("/etc/os-release")
	if err != nil {
		return genericOpenConnectInstallHint()
	}

	ids := strings.Join([]string{osRelease["ID"], osRelease["ID_LIKE"]}, " ")
	switch {
	case containsAnyID(ids, "debian", "ubuntu"):
		return "  sudo apt install openconnect"
	case containsAnyID(ids, "fedora", "rhel", "centos"):
		return "  sudo dnf install openconnect"
	case containsAnyID(ids, "arch", "manjaro"):
		return "  sudo pacman -S openconnect"
	default:
		return genericOpenConnectInstallHint()
	}
}

func genericOpenConnectInstallHint() string {
	return strings.Join([]string{
		"  macOS:          brew install openconnect",
		"  Debian/Ubuntu: sudo apt install openconnect",
		"  Fedora/RHEL:   sudo dnf install openconnect",
		"  Arch/Manjaro:  sudo pacman -S openconnect",
	}, "\n")
}

func readOSRelease(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[key] = strings.Trim(strings.TrimSpace(value), `"`)
	}
	return values, nil
}

func containsAnyID(ids string, candidates ...string) bool {
	fields := strings.Fields(strings.ToLower(ids))
	for _, field := range fields {
		for _, candidate := range candidates {
			if field == candidate {
				return true
			}
		}
	}
	return false
}

func openConnectCommand(server string) *exec.Cmd {
	args := []string{
		"--protocol=nc",
		"--cookie-on-stdin",
		server,
	}
	if os.Geteuid() == 0 {
		return exec.Command("openconnect", args...)
	}
	return exec.Command("sudo", append([]string{"-n", "openconnect"}, args...)...)
}

func disableChromePasswordManager(userDataDir string) error {
	defaultProfileDir := filepath.Join(userDataDir, "Default")
	if err := os.MkdirAll(defaultProfileDir, 0o700); err != nil {
		return err
	}

	preferences := map[string]any{
		"credentials_enable_service":    false,
		"credentials_enable_autosignin": false,
		"autofill": map[string]any{
			"credit_card_enabled": false,
			"profile_enabled":     false,
		},
		"profile": map[string]any{
			"password_manager_enabled":        false,
			"password_manager_leak_detection": false,
		},
	}

	data, err := json.Marshal(preferences)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(defaultProfileDir, "Preferences"), data, 0o600); err != nil {
		return err
	}

	policyDir := filepath.Join(userDataDir, "policies", "managed")
	if err := os.MkdirAll(policyDir, 0o700); err != nil {
		return err
	}
	policy := map[string]any{
		"PasswordManagerEnabled": false,
	}
	data, err = json.Marshal(policy)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(policyDir, "ocgo.json"), data, 0o600)
}

func findChromePath() string {
	for _, name := range []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser", "chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}
