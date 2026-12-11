package config_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Wigata-Intech/w-tools/cli"

	"github.com/mrdhira/camelot/services/camelot/config"
)

func TestLoad(t *testing.T) {
	vault := t.TempDir()
	if err := os.MkdirAll(filepath.Join(vault, "tasks"), 0o700); err != nil {
		t.Fatal(err)
	}
	type expected struct {
		listen string
		db     string
		zone   string
		hosts  string
		err    string
	}
	tests := []struct {
		name     string
		input    []string
		expected expected
	}{
		{name: "defaults on the given vault", input: nil, expected: expected{listen: "127.0.0.1:7700", db: filepath.Join(vault, ".camelot", "camelot.db"), zone: "Asia/Tokyo"}},
		{name: "localhost and IPv6 loopback", input: []string{"-listen", "[::1]:9000", "-time-zone", "UTC"}, expected: expected{listen: "[::1]:9000", db: filepath.Join(vault, ".camelot", "camelot.db"), zone: "UTC"}},
		{name: "every interface is refused: no sign-in", input: []string{"-listen", ":7700"}, expected: expected{err: "must be a loopback address"}},
		{name: "behind the proxy any address, with its host names", input: []string{"-listen", "0.0.0.0:7700", "-behind-proxy", "-hosts", "Camelot.localhost"}, expected: expected{listen: "0.0.0.0:7700", db: filepath.Join(vault, ".camelot", "camelot.db"), zone: "Asia/Tokyo", hosts: "127.0.0.1:7700 localhost:7700 [::1]:7700 camelot.localhost"}},
		{name: "behind the proxy without host names", input: []string{"-listen", "0.0.0.0:7700", "-behind-proxy"}, expected: expected{err: "needs -hosts"}},
		{name: "a LAN address is refused", input: []string{"-listen", "192.168.1.10:7700"}, expected: expected{err: "must be a loopback address"}},
		{name: "a document root outside the vault", input: []string{"-doc-roots", "../elsewhere"}, expected: expected{err: "inside the vault"}},
		{name: "an empty actor", input: []string{"-actor", " "}, expected: expected{err: "-actor"}},
		{name: "an unknown time zone", input: []string{"-time-zone", "Mars/Olympus"}, expected: expected{err: "-time-zone"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var loader *config.Loader
			var got *config.Config
			var loadErr error
			cmd := &cli.Command{
				Name:  "camelot",
				Flags: func(fs *cli.FlagSet) { loader = config.Declare(fs) },
				Commands: []*cli.Command{{
					Name: "run",
					Run: func(_ context.Context, _ []string) error {
						got, loadErr = loader.Load()
						return nil
					},
				}},
			}
			os.Args = append([]string{"camelot", "-vault", vault}, append(tt.input, "run")...)
			if code := cmd.Execute(t.Context()); code != 0 {
				t.Fatalf("Execute() = %d", code)
			}
			if tt.expected.err != "" {
				if loadErr == nil || !strings.Contains(loadErr.Error(), tt.expected.err) {
					t.Fatalf("Load() error = %v, want it to mention %q", loadErr, tt.expected.err)
				}
				return
			}
			if loadErr != nil {
				t.Fatalf("Load() error = %v", loadErr)
			}
			if tt.expected.hosts != "" && strings.Join(got.Hosts, " ") != tt.expected.hosts {
				t.Errorf("Hosts = %v, want %s", got.Hosts, tt.expected.hosts)
			}
			if got.Listen != tt.expected.listen || got.DB != tt.expected.db || got.Zone.String() != tt.expected.zone {
				t.Errorf("Load() = %s %s %s, want %s %s %s", got.Listen, got.DB, got.Zone, tt.expected.listen, tt.expected.db, tt.expected.zone)
			}
		})
	}
}

func TestLoadHomelab(t *testing.T) {
	vault := t.TempDir()
	tests := []struct {
		name     string
		input    []string
		env      map[string]string
		expected config.Homelab
		err      string
	}{
		{name: "defaults: off, loopback, 600 s", expected: config.Homelab{Listen: "127.0.0.1:8644", DedupeWindow: 600 * time.Second}},
		{name: "enabled with routes", input: []string{"-homelab-enabled", "-homelab-routes", "kuma:HL_KUMA_SECRET,beszel:HL_BESZEL_SECRET:X-Beszel-Signature", "-homelab-dedupe-window-s", "60"},
			expected: config.Homelab{Enabled: true, Listen: "127.0.0.1:8644", DedupeWindow: time.Minute, Routes: []config.Route{
				{Path: "kuma", SecretEnv: "HL_KUMA_SECRET", Header: "X-Webhook-Signature-V2"}, {Path: "beszel", SecretEnv: "HL_BESZEL_SECRET", Header: "X-Beszel-Signature"}}}},
		{name: "from the environment", env: map[string]string{"CAMELOT_HOMELAB_ENABLED": "true", "CAMELOT_HOMELAB_ROUTES": "kuma:HL_KUMA_SECRET", "CAMELOT_HOMELAB_DB": "/data/dita.db"},
			expected: config.Homelab{Enabled: true, Listen: "127.0.0.1:8644", DB: "/data/dita.db", DedupeWindow: 600 * time.Second, Routes: []config.Route{{Path: "kuma", SecretEnv: "HL_KUMA_SECRET", Header: "X-Webhook-Signature-V2"}}}},
		{name: "a route without secret_env", input: []string{"-homelab-routes", "kuma"}, err: "has no secret_env"},
		{name: "a route with an empty secret_env", input: []string{"-homelab-routes", "kuma:"}, err: "has no secret_env"},
		{name: "a secret inlined instead of its variable's name", input: []string{"-homelab-routes", "kuma:s3cr3t-value"}, err: "not an environment variable name"},
		{name: "the V1 header", input: []string{"-homelab-routes", "kuma:HL_KUMA_SECRET:X-Webhook-Signature"}, err: "(V1) is refused"},
		{name: "a route twice", input: []string{"-homelab-routes", "kuma:A,kuma:B"}, err: "twice"},
		{name: "an uppercase path", input: []string{"-homelab-routes", "Kuma:A"}, err: "lowercase path"},
		{name: "enabled without routes", input: []string{"-homelab-enabled"}, err: "needs -homelab-routes"},
		{name: "every interface", input: []string{"-homelab-listen", ":8644"}, err: "must be a loopback address"},
		{name: "the web server's address", input: []string{"-homelab-enabled", "-homelab-routes", "kuma:A", "-homelab-listen", "127.0.0.1:7700"}, err: "web server's address"},
		{name: "a zero window", input: []string{"-homelab-dedupe-window-s", "0"}, err: "at least 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			var loader *config.Loader
			var got *config.Config
			var loadErr error
			cmd := &cli.Command{
				Name:     "camelot",
				Flags:    func(fs *cli.FlagSet) { loader = config.Declare(fs) },
				Commands: []*cli.Command{{Name: "run", Run: func(_ context.Context, _ []string) error { got, loadErr = loader.Load(); return nil }}},
			}
			os.Args = append([]string{"camelot", "-vault", vault}, append(tt.input, "run")...)
			if code := cmd.Execute(t.Context()); code != 0 {
				t.Fatalf("Execute() = %d", code)
			}
			if tt.err != "" {
				if loadErr == nil || !strings.Contains(loadErr.Error(), tt.err) {
					t.Fatalf("Load() error = %v, want it to mention %q", loadErr, tt.err)
				}
				return
			}
			if loadErr != nil {
				t.Fatalf("Load() error = %v", loadErr)
			}
			if !reflect.DeepEqual(got.Homelab, tt.expected) {
				t.Errorf("Homelab = %+v, want %+v", got.Homelab, tt.expected)
			}
		})
	}
}
