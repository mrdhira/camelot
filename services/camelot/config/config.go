// Package config declares and validates Camelot's settings: flags, each
// also read from CAMELOT_<NAME> in the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Wigata-Intech/w-tools/cli"
)

// DefaultListen is the web server's default address: loopback only.
const DefaultListen = "127.0.0.1:7700"

// DefaultHomelabListen is the webhook receiver's default address: loopback only.
const DefaultHomelabListen = "127.0.0.1:8644"

// SignatureHeader is the V2 signature header; LegacySignatureHeader (V1, body-only, replayable) is refused.
const (
	SignatureHeader       = "X-Webhook-Signature-V2"
	LegacySignatureHeader = "X-Webhook-Signature"
)

// DefaultDocRoots are the document roots, relative to the vault.
var DefaultDocRoots = []string{"wiki/wigata-intech", "workspaces/wigata-monolithic/docs/trd"}

// Config is the validated settings.
type Config struct {
	Vault    string
	DB       string
	DocRoots []string
	Listen   string
	// Hosts are the Host header values the web server answers; any other gets 421.
	Hosts       []string
	BehindProxy bool
	Actor       string
	Zone        *time.Location
	LogLevel    slog.Level
	Homelab     Homelab
}

// Homelab is the homelab alert module's settings.
type Homelab struct {
	// Enabled starts the webhook receiver with serve.
	Enabled bool
	// Listen is the webhook receiver's address.
	Listen string
	// DB is the Python pipeline's dita.db, the default source of "homelab import"; read only.
	DB string
	// DedupeWindow is how long after an alert closes a repeat reopens it.
	DedupeWindow time.Duration
	Routes       []Route
}

// Route is one webhook route: POST /webhooks/{Path}, signed with the secret in
// the environment variable SecretEnv, the signature in header Header.
type Route struct {
	Path      string
	SecretEnv string
	Header    string
}

// Loader holds the declared flags until Load validates them.
type Loader struct {
	vault    *string
	db       *string
	docRoots *[]string
	listen   *string
	hosts    *[]string
	proxy    *bool
	actor    *string
	zone     *string
	logLevel *string
	homelab  struct {
		enabled *bool
		listen  *string
		db      *string
		dedupe  *int
		routes  *[]string
	}
}

// Declare declares the flags on fs.
func Declare(fs *cli.FlagSet) *Loader {
	l := &Loader{
		vault:    fs.String("vault", "", "the vault root (dita-os); default: the nearest parent of the working directory holding tasks/TASK.md"),
		db:       fs.String("db", "", "the SQLite database; default <vault>/.camelot/camelot.db"),
		docRoots: fs.StringList("doc-roots", DefaultDocRoots, "document roots, relative to the vault"),
		listen:   fs.String("listen", DefaultListen, "the web server's address; loopback only unless --behind-proxy"),
		hosts:    fs.StringList("hosts", nil, "extra Host header values the web server answers (camelot.localhost behind Caddy)"),
		proxy:    fs.Bool("behind-proxy", false, "in a container behind the local reverse proxy: any listen address, and --hosts required"),
		actor:    fs.String("actor", "dita", "who makes the changes: an agent's name, or dhira"),
		zone:     fs.String("time-zone", "Asia/Tokyo", "the IANA time zone of pages and of document dates"),
		logLevel: fs.String("log-level", "info", "debug, info, warn or error"),
	}
	l.homelab.enabled = fs.Bool("homelab-enabled", false, "serve also starts the homelab webhook receiver")
	l.homelab.listen = fs.String("homelab-listen", DefaultHomelabListen, "the webhook receiver's address; loopback only unless --behind-proxy")
	l.homelab.db = fs.String("homelab-db", "", "the Python pipeline's dita.db, read only: the default source of homelab import")
	l.homelab.dedupe = fs.Int("homelab-dedupe-window-s", 600, "seconds after an alert closes in which a repeat reopens it")
	l.homelab.routes = fs.StringList("homelab-routes", nil, "webhook routes, each path:SECRET_ENV[:signature-header] (header default "+SignatureHeader+"); the secret is read from the environment variable named")
	return l
}

// Load validates the flags into a Config.
func (l *Loader) Load() (*Config, error) {
	c := &Config{DocRoots: *l.docRoots, Listen: *l.listen, Actor: strings.TrimSpace(*l.actor)}
	vault := *l.vault
	if vault == "" {
		found, err := findVault()
		if err != nil {
			return nil, err
		}
		vault = found
	}
	abs, err := filepath.Abs(vault)
	if err != nil {
		return nil, fmt.Errorf("invalid configuration: -vault: %w", err)
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("invalid configuration: -vault (env CAMELOT_VAULT): %s is not a directory", abs)
	}
	c.Vault = abs
	c.DB = *l.db
	if c.DB == "" {
		c.DB = filepath.Join(abs, ".camelot", "camelot.db")
	}
	for _, root := range c.DocRoots {
		if filepath.IsAbs(root) || strings.Contains(filepath.ToSlash(filepath.Clean(root)), "..") {
			return nil, fmt.Errorf("invalid configuration: -doc-roots (env CAMELOT_DOC_ROOTS): %q must be relative and inside the vault", root)
		}
	}
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return nil, fmt.Errorf("invalid configuration: -listen (env CAMELOT_LISTEN): %w", err)
	}
	c.BehindProxy = *l.proxy
	if ip := net.ParseIP(host); !c.BehindProxy && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("invalid configuration: -listen (env CAMELOT_LISTEN): %q must be a loopback address; Camelot has no sign-in", c.Listen)
	}
	if c.BehindProxy && len(*l.hosts) == 0 {
		return nil, errors.New("invalid configuration: -behind-proxy (env CAMELOT_BEHIND_PROXY) needs -hosts (env CAMELOT_HOSTS), the names the proxy serves")
	}
	c.Hosts = []string{"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port}
	for _, h := range *l.hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || strings.ContainsAny(h, "/ ") {
			return nil, fmt.Errorf("invalid configuration: -hosts (env CAMELOT_HOSTS): %q is not a host name", h)
		}
		c.Hosts = append(c.Hosts, h)
	}
	if c.Actor == "" || strings.ContainsAny(c.Actor, "\r\n") {
		return nil, errors.New("invalid configuration: -actor (env CAMELOT_ACTOR): must be one non-empty line")
	}
	loc, err := time.LoadLocation(*l.zone)
	if err != nil {
		return nil, fmt.Errorf("invalid configuration: -time-zone (env CAMELOT_TIME_ZONE): %w", err)
	}
	c.Zone = loc
	if err := c.LogLevel.UnmarshalText([]byte(*l.logLevel)); err != nil {
		return nil, fmt.Errorf("invalid configuration: -log-level (env CAMELOT_LOG_LEVEL): %w", err)
	}
	if c.Homelab, err = l.loadHomelab(c); err != nil {
		return nil, err
	}
	return c, nil
}

var (
	routePath = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	envName   = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	headerKey = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

// loadHomelab validates the homelab block.
func (l *Loader) loadHomelab(c *Config) (Homelab, error) {
	h := Homelab{Enabled: *l.homelab.enabled, Listen: *l.homelab.listen, DB: *l.homelab.db, DedupeWindow: time.Duration(*l.homelab.dedupe) * time.Second}
	host, _, err := net.SplitHostPort(h.Listen)
	if err != nil {
		return h, fmt.Errorf("invalid configuration: -homelab-listen (env CAMELOT_HOMELAB_LISTEN): %w", err)
	}
	if ip := net.ParseIP(host); !c.BehindProxy && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return h, fmt.Errorf("invalid configuration: -homelab-listen (env CAMELOT_HOMELAB_LISTEN): %q must be a loopback address", h.Listen)
	}
	if h.Enabled && h.Listen == c.Listen {
		return h, fmt.Errorf("invalid configuration: -homelab-listen (env CAMELOT_HOMELAB_LISTEN): %q is the web server's address", h.Listen)
	}
	if *l.homelab.dedupe < 1 {
		return h, fmt.Errorf("invalid configuration: -homelab-dedupe-window-s (env CAMELOT_HOMELAB_DEDUPE_WINDOW_S): %d (at least 1)", *l.homelab.dedupe)
	}
	seen := map[string]bool{}
	for _, raw := range *l.homelab.routes {
		parts := strings.Split(strings.TrimSpace(raw), ":")
		r := Route{Path: parts[0], Header: SignatureHeader}
		if len(parts) > 1 {
			r.SecretEnv = parts[1]
		}
		if len(parts) > 2 {
			r.Header = parts[2]
		}
		switch {
		case len(parts) > 3 || !routePath.MatchString(r.Path):
			return h, fmt.Errorf("invalid configuration: -homelab-routes (env CAMELOT_HOMELAB_ROUTES): %q is not path:SECRET_ENV[:header] with a lowercase path", raw)
		case r.SecretEnv == "":
			return h, fmt.Errorf("invalid configuration: -homelab-routes (env CAMELOT_HOMELAB_ROUTES): route %q has no secret_env; every route is signed", r.Path)
		case !envName.MatchString(r.SecretEnv):
			return h, fmt.Errorf("invalid configuration: -homelab-routes (env CAMELOT_HOMELAB_ROUTES): route %q: secret_env %q is not an environment variable name (A-Z, 0-9, _); put the secret in that variable, never here", r.Path, r.SecretEnv)
		case !headerKey.MatchString(r.Header):
			return h, fmt.Errorf("invalid configuration: -homelab-routes (env CAMELOT_HOMELAB_ROUTES): route %q: %q is not a header name", r.Path, r.Header)
		case strings.EqualFold(r.Header, LegacySignatureHeader):
			return h, fmt.Errorf("invalid configuration: -homelab-routes (env CAMELOT_HOMELAB_ROUTES): route %q: %s (V1) is refused; use %s", r.Path, LegacySignatureHeader, SignatureHeader)
		case seen[r.Path]:
			return h, fmt.Errorf("invalid configuration: -homelab-routes (env CAMELOT_HOMELAB_ROUTES): route %q twice", r.Path)
		}
		seen[r.Path] = true
		h.Routes = append(h.Routes, r)
	}
	if h.Enabled && len(h.Routes) == 0 {
		return h, errors.New("invalid configuration: -homelab-enabled (env CAMELOT_HOMELAB_ENABLED) needs -homelab-routes (env CAMELOT_HOMELAB_ROUTES)")
	}
	return h, nil
}

// findVault walks up from the working directory to the first directory holding tasks/TASK.md.
func findVault() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("invalid configuration: -vault: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "tasks", "TASK.md")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("invalid configuration: -vault (env CAMELOT_VAULT) is not set and no parent directory holds tasks/TASK.md")
		}
		dir = parent
	}
}
