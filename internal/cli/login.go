package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// clientConfig is what `cocon login` stores in the user's config
// directory: one server and a personal API token for it. COCON_URL,
// --url and COCON_TOKEN take precedence over it.
type clientConfig struct {
	URL     string `json:"url"`
	Token   string `json:"token"`
	TokenID string `json:"tokenId,omitempty"`
	Tenant  string `json:"tenant,omitempty"`
	Email   string `json:"email,omitempty"`
}

// clientConfigPath is $COCON_CONFIG_DIR/config.json, or cocon/config.json
// in the OS user config directory (~/.config on Linux, ~/Library/Application
// Support on macOS, %AppData% on Windows).
func clientConfigPath() (string, error) {
	if d := os.Getenv("COCON_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "config.json"), nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no user config directory (set COCON_CONFIG_DIR): %w", err)
	}
	return filepath.Join(d, "cocon", "config.json"), nil
}

// loadClientConfig returns the stored login, or nil if there is none. A
// file that others can read is refused, like ssh does with keys.
func loadClientConfig() (*clientConfig, string, error) {
	path, err := clientConfigPath()
	if err != nil {
		return nil, "", err
	}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, path, nil
	}
	if err != nil {
		return nil, path, err
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, path, fmt.Errorf("%s is readable by others (mode %04o): run chmod 600 %q or cocon login again", path, fi.Mode().Perm(), path)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the path is the user's own config file
	if err != nil {
		return nil, path, err
	}
	var c clientConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, path, fmt.Errorf("%s: %w", path, err)
	}
	return &c, path, nil
}

// saveClientConfig writes the login atomically with mode 0600 in a
// directory with mode 0700.
func saveClientConfig(c *clientConfig) (string, error) {
	path, err := clientConfigPath()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".config-*.json") // created with mode 0600
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = f.Close()
		return "", err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return path, os.Rename(tmp, path)
}

// normalizeServerURL accepts "cocon.example.com" (https assumed),
// "http://localhost:8080/" and the like, and returns scheme://host[/path]
// without a trailing slash.
func normalizeServerURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid server URL %q", raw)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	return strings.TrimRight(u.String(), "/"), nil
}

// sameServer reports whether two server URLs name the same server, so a
// stored token is never sent to another one.
func sameServer(a, b string) bool {
	na, errA := normalizeServerURL(a)
	nb, errB := normalizeServerURL(b)
	return errA == nil && errB == nil && na == nb
}

// parseExpiry turns "90d", "12h" or "" (never) into an expiry time.
func parseExpiry(s string, now time.Time) (*time.Time, error) {
	if s == "" || s == "never" {
		return nil, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid expiry %q (use e.g. 30d, 12h or never)", s)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid expiry %q (use e.g. 30d, 12h or never)", s)
		}
	}
	t := now.Add(d).UTC().Truncate(time.Second)
	return &t, nil
}

type loginFlags struct {
	tenant, email, name, expires string
	passwordStdin, tokenStdin    bool
}

func newLoginCmd() *cobra.Command {
	var f loginFlags
	cmd := &cobra.Command{
		Use:   "login <url>",
		Short: "Log in to a cocon server and store a personal API token",
		Long: `Login asks for your tenant, email and password, creates a personal API token
named after this machine, and stores it with the server URL in the user
config directory (cocon/config.json, mode 0600). The session used to
create the token is revoked right away. Logging in again replaces (and
revokes) the stored token.

Remote commands (validate, test, plan, deploy, pull, agent-token) then
need no environment. COCON_URL (or --url) and COCON_TOKEN still take
precedence, and the stored token is only ever sent to the stored server.

  cocon login https://cocon.example.com
  echo "$PASSWORD" | cocon login cocon.example.com --tenant acme --email you@example.com --password-stdin
  echo "$COCON_TOKEN" | cocon login cocon.example.com --token-stdin   # an existing personal token (cct_…)`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLogin(cmd, args[0], f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.tenant, "tenant", "", "tenant slug (asked if not given)")
	fl.StringVar(&f.email, "email", "", "email (asked if not given)")
	fl.BoolVar(&f.passwordStdin, "password-stdin", false, "read the password from standard input")
	fl.BoolVar(&f.tokenStdin, "token-stdin", false, "store an existing personal API token read from standard input instead of logging in")
	fl.StringVar(&f.name, "token-name", "", `name of the created token (default "cocon CLI on <hostname>")`)
	fl.StringVar(&f.expires, "expires", "never", "lifetime of the created token, e.g. 90d or 12h, or never")
	cmd.MarkFlagsMutuallyExclusive("password-stdin", "token-stdin")
	return cmd
}

func runLogin(cmd *cobra.Command, rawURL string, f loginFlags) error {
	ctx := cmd.Context()
	base, err := normalizeServerURL(rawURL)
	if err != nil {
		return err
	}
	expiresAt, err := parseExpiry(f.expires, time.Now())
	if err != nil {
		return err
	}
	old, _, _ := loadClientConfig() // replaced below; an unreadable file is overwritten
	stdin := bufio.NewReader(cmd.InOrStdin())
	cfg := &clientConfig{URL: base}

	if f.tokenStdin {
		tok, err := readLine(stdin)
		if err != nil || tok == "" {
			return errors.New("no token on standard input")
		}
		if !strings.HasPrefix(tok, "cct_") {
			return errors.New("not a personal API token (cct_…); agent tokens (cca_…) are for MCP clients, sessions (ccs_…) expire")
		}
		cfg.Token = tok
	} else {
		if cfg.Tenant, err = ask(cmd, stdin, "Tenant: ", f.tenant, f.passwordStdin); err != nil {
			return err
		}
		if cfg.Email, err = ask(cmd, stdin, "Email: ", f.email, f.passwordStdin); err != nil {
			return err
		}
		password, err := readPassword(cmd, stdin, f.passwordStdin)
		if err != nil {
			return err
		}
		anon := &apiClient{base: base, http: &http.Client{Timeout: 30 * time.Second}}
		var session struct {
			Token string `json:"token"`
		}
		if err := anon.do(ctx, "POST", "/v1/auth/login", map[string]string{"tenant": cfg.Tenant, "email": cfg.Email, "password": password}, &session); err != nil {
			return fmt.Errorf("log in to %s: %w", base, err)
		}
		sc := &apiClient{base: base, token: session.Token, http: anon.http}
		name := f.name
		if name == "" {
			host, _ := os.Hostname()
			name = "cocon CLI on " + cmp.Or(host, "this machine")
		}
		in := map[string]any{"name": name}
		if expiresAt != nil {
			in["expiresAt"] = expiresAt.Format(time.RFC3339)
		}
		var created struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		err = sc.do(ctx, "POST", "/v1/me/tokens", in, &created)
		_ = sc.do(context.WithoutCancel(ctx), "POST", "/v1/auth/logout", nil, nil) // the session is not needed any more
		if err != nil {
			return fmt.Errorf("create a personal API token: %w", err)
		}
		cfg.Token, cfg.TokenID = created.Token, created.ID
	}

	c := &apiClient{base: base, token: cfg.Token, http: &http.Client{Timeout: 30 * time.Second}}
	var me struct {
		Email string `json:"email"`
	}
	if err := c.do(ctx, "GET", "/v1/me", nil, &me); err != nil {
		return fmt.Errorf("check the token: %w", err)
	}
	if cfg.Email == "" {
		cfg.Email = me.Email
	}
	path, err := saveClientConfig(cfg)
	if err != nil {
		return err
	}
	// Re-logging in to the same server: the replaced token is revoked.
	if old != nil && old.TokenID != "" && old.TokenID != cfg.TokenID && sameServer(old.URL, base) {
		oc := &apiClient{base: base, token: old.Token, http: c.http}
		_ = oc.do(ctx, "DELETE", "/v1/me/tokens/"+url.PathEscape(old.TokenID), nil, nil)
	}
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "Logged in to %s as %s.\n", base, me.Email)
	fmt.Fprintf(w, "Token stored in %s\n", path)
	if os.Getenv("COCON_URL") != "" || os.Getenv("COCON_TOKEN") != "" {
		fmt.Fprintln(w, "Note: COCON_URL or COCON_TOKEN is set and takes precedence over this login.")
	}
	return nil
}

func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// ask returns the flag value, or asks on a terminal.
func ask(cmd *cobra.Command, r *bufio.Reader, prompt, value string, passwordStdin bool) (string, error) {
	if value != "" {
		return value, nil
	}
	name := strings.ToLower(strings.TrimSuffix(prompt, ": "))
	if passwordStdin || !term.IsTerminal(int(os.Stdin.Fd())) { //nolint:gosec // file descriptors fit in int
		return "", fmt.Errorf("no terminal to ask for the %s: use --%s", name, name)
	}
	fmt.Fprint(cmd.ErrOrStderr(), prompt)
	v, err := readLine(r)
	if err != nil {
		return "", err
	}
	if v = strings.TrimSpace(v); v == "" {
		return "", fmt.Errorf("no %s given", name)
	}
	return v, nil
}

func readPassword(cmd *cobra.Command, r *bufio.Reader, fromStdin bool) (string, error) {
	if fromStdin {
		pw, err := readLine(r)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		if pw == "" {
			return "", errors.New("no password on standard input")
		}
		return pw, nil
	}
	fd := int(os.Stdin.Fd()) //nolint:gosec // file descriptors fit in int
	if !term.IsTerminal(fd) {
		return "", errors.New("no terminal to ask for the password: use --password-stdin or --token-stdin")
	}
	fmt.Fprint(cmd.ErrOrStderr(), "Password: ")
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(cmd.ErrOrStderr())
	return string(b), err
}

func newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Revoke the stored personal API token and remove it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, path, err := loadClientConfig()
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if cfg == nil {
				fmt.Fprintln(w, "Not logged in.")
				return nil
			}
			if cfg.TokenID != "" {
				c := &apiClient{base: cfg.URL, token: cfg.Token, http: &http.Client{Timeout: 30 * time.Second}}
				if err := c.do(cmd.Context(), "DELETE", "/v1/me/tokens/"+url.PathEscape(cfg.TokenID), nil, nil); err != nil {
					var ae *apiError
					if !errors.As(err, &ae) || (ae.Status != http.StatusUnauthorized && ae.Status != http.StatusNotFound) {
						return fmt.Errorf("revoke the token (the login is kept): %w", err)
					}
				}
			} else {
				fmt.Fprintln(w, "The token was pasted with --token-stdin; revoke it on the server if it is no longer needed.")
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			fmt.Fprintf(w, "Logged out of %s.\n", cfg.URL)
			return nil
		},
	}
}
