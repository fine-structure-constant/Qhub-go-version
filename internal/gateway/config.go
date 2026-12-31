package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"qoderhub/internal/qoder"
)

type fileConfig struct {
	Listen      string           `json:"listen"`
	AdminListen string           `json:"admin_listen"`
	AdminPath   string           `json:"admin_path"`
	SecretsFile string           `json:"secrets_file,omitempty"`
	AdminKeyEnv string           `json:"admin_key_env"`
	MaxInflight int              `json:"max_inflight"`
	MaxBodyMiB  int              `json:"max_body_mib"`
	Timeout     string           `json:"request_timeout"`
	Keys        []keyConfig      `json:"keys"`
	Upstreams   []upstreamConfig `json:"upstreams"`
	Routes      []routeConfig    `json:"routes"`
	Qoder       qoder.Settings   `json:"qoder,omitempty"`
}

type keyConfig struct {
	ID        string `json:"id"`
	SecretEnv string `json:"secret_env"`
}

type upstreamConfig struct {
	ID        string `json:"id"`
	Type      string `json:"type,omitempty"`
	URL       string `json:"url,omitempty"`
	SecretEnv string `json:"secret_env,omitempty"`
}

type routeConfig struct {
	ID        string   `json:"id"`
	Model     string   `json:"model"`
	Keys      []string `json:"keys,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	Realm     string   `json:"realm,omitempty"`
	Upstreams []string `json:"upstreams"`
}

type backend struct {
	origin *url.URL
	secret string
	native bool
}

// Config contains a validated snapshot. Its maps and slices are private and
// stay immutable for the lifetime of all requests using it.
type Config struct {
	data         fileConfig
	path         string
	revision     string
	timeout      time.Duration
	adminKey     [sha256.Size]byte
	keys         map[string][sha256.Size]byte
	managed      []managedKey
	legacyPolicy bool
	backends     map[string]backend
	routes       []route
	native       *qoder.Provider
}

var (
	identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	adminPath  = regexp.MustCompile(`^/[A-Za-z0-9_-]+(?:/[A-Za-z0-9_-]+)*$`)
)

func LoadConfig(filename string) (*Config, error) {
	fullPath, err := filepath.Abs(filename)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, errors.New("gateway config exceeds 1 MiB")
	}
	var data fileConfig
	if err := decodeConfig(raw, &data); err != nil {
		return nil, err
	}
	revision := sha256.Sum256(raw)
	cfg := &Config{
		data: data, path: fullPath, revision: hex.EncodeToString(revision[:8]),
		keys: make(map[string][sha256.Size]byte), backends: make(map[string]backend),
	}
	if err := cfg.prepare(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func decodeConfig(raw []byte, data *fileConfig) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(data); err != nil {
		return fmt.Errorf("invalid gateway config: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("expected one JSON gateway config object")
	}
	return nil
}

func (c *Config) prepare() error {
	defaults := &c.data
	if defaults.Listen == "" {
		defaults.Listen = "127.0.0.1:8790"
	}
	if defaults.AdminListen == "" {
		defaults.AdminListen = defaults.Listen
	}
	if !listenerAddress(defaults.Listen) || !listenerAddress(defaults.AdminListen) {
		return errors.New("listen and admin_listen must use a loopback IP or 0.0.0.0 with a port")
	}
	if !c.SharedPort() {
		publicHost, publicPort, _ := net.SplitHostPort(defaults.Listen)
		adminHost, adminPort, _ := net.SplitHostPort(defaults.AdminListen)
		if publicPort == adminPort && (publicHost == "0.0.0.0" || adminHost == "0.0.0.0") && !strings.Contains(publicHost+adminHost, ":") {
			return errors.New("separate IPv4 listeners require different ports when binding 0.0.0.0")
		}
	}
	if defaults.AdminPath == "" {
		defaults.AdminPath = "/dashboard"
	}
	if !adminPath.MatchString(defaults.AdminPath) {
		return errors.New("admin_path must be an absolute path prefix without a trailing slash")
	}
	switch strings.Split(defaults.AdminPath[1:], "/")[0] {
	case "v1", "models", "chat", "responses", "messages", "livez":
		return errors.New("admin_path conflicts with an API path")
	}
	if defaults.MaxInflight == 0 {
		defaults.MaxInflight = 8
	}
	if defaults.MaxBodyMiB == 0 {
		defaults.MaxBodyMiB = 16
	}
	if defaults.MaxInflight < 1 || defaults.MaxInflight > 128 ||
		defaults.MaxBodyMiB < 1 || defaults.MaxBodyMiB > 64 {
		return errors.New("max_inflight must be 1–128 and max_body_mib must be 1–64")
	}
	if defaults.Timeout == "" {
		defaults.Timeout = "15m"
	}
	timeout, err := time.ParseDuration(defaults.Timeout)
	if err != nil || timeout < time.Second || timeout > time.Hour {
		return errors.New("request_timeout must be a duration between 1s and 1h")
	}
	c.timeout = timeout
	if defaults.Qoder.AccountsDir == "" {
		defaults.Qoder.AccountsDir = "accounts"
	}
	defaults.Qoder.AccountsDir = c.resolvePath(defaults.Qoder.AccountsDir)
	defaults.Qoder.DefaultsFile = c.path + ".models.local.json"
	if defaults.Qoder.DefaultRealm == "" {
		defaults.Qoder.DefaultRealm = "cn"
	}
	if err := c.prepareCredentials(); err != nil {
		return err
	}
	if err := c.prepareRoutes(); err != nil {
		return err
	}
	return c.loadManaged()
}

func (c *Config) prepareCredentials() error {
	fileSecrets, err := c.fileSecrets()
	if err != nil {
		return err
	}
	adminSecret, err := readSecret(c.data.AdminKeyEnv, fileSecrets)
	if err != nil {
		return fmt.Errorf("admin_key_env: %w", err)
	}
	c.adminKey = sha256.Sum256([]byte(adminSecret))
	used := map[[sha256.Size]byte]struct{}{c.adminKey: {}}
	if len(c.data.Upstreams) == 0 {
		return errors.New("configure at least one upstream")
	}
	configured := c.data.Keys
	c.data.Keys = []keyConfig{}
	for _, key := range configured {
		// The former bootstrap credential is retired even if still present
		// in hub-secrets.json. Keep its ACL for previously issued keys.
		if key.ID == "personal" && key.SecretEnv == "HUB_PERSONAL_KEY" {
			c.legacyPolicy = true
			continue
		}
		c.data.Keys = append(c.data.Keys, key)
		if _, found := c.keys[key.ID]; found || !identifier.MatchString(key.ID) {
			return fmt.Errorf("invalid or duplicate key ID %q", key.ID)
		}
		secret, err := readSecret(key.SecretEnv, fileSecrets)
		if err != nil {
			return fmt.Errorf("key %q: %w", key.ID, err)
		}
		sum := sha256.Sum256([]byte(secret))
		if _, found := used[sum]; found {
			return fmt.Errorf("key %q must have a distinct secret", key.ID)
		}
		c.keys[key.ID] = sum
		used[sum] = struct{}{}
	}
	if _, duplicate := c.keys["personal"]; duplicate && c.legacyPolicy {
		return errors.New("duplicate personal policy")
	}
	for _, item := range c.data.Upstreams {
		if _, found := c.backends[item.ID]; found || !identifier.MatchString(item.ID) {
			return fmt.Errorf("invalid or duplicate upstream ID %q", item.ID)
		}
		if item.Type == "qoder" {
			if item.URL != "" || item.SecretEnv != "" {
				return fmt.Errorf("native Qoder upstream %q uses the Qoder account directory", item.ID)
			}
			if c.native == nil {
				provider, err := qoder.New(c.data.Qoder)
				if err != nil {
					return err
				}
				c.native = provider
			}
			c.backends[item.ID] = backend{native: true}
			continue
		}
		if item.Type != "" && item.Type != "http" {
			return fmt.Errorf("unknown upstream type for %q", item.ID)
		}
		origin, err := backendOrigin(item.URL)
		if err != nil {
			return fmt.Errorf("upstream %q: %w", item.ID, err)
		}
		secret, err := readSecret(item.SecretEnv, fileSecrets)
		if err != nil {
			return fmt.Errorf("upstream %q: %w", item.ID, err)
		}
		if _, found := used[sha256.Sum256([]byte(secret))]; found {
			return fmt.Errorf("upstream %q must use a separate backend credential", item.ID)
		}
		c.backends[item.ID] = backend{origin: origin, secret: secret}
	}
	return nil
}

func listenerAddress(address string) bool {
	host, textPort, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	port, err := strconv.ParseUint(textPort, 10, 16)
	if err != nil || port == 0 {
		return false
	}
	parsed, err := netip.ParseAddr(host)
	return err == nil && (parsed.IsLoopback() || host == "0.0.0.0")
}

func backendOrigin(raw string) (*url.URL, error) {
	origin, err := url.Parse(raw)
	if err != nil || origin.Hostname() == "" || origin.User != nil ||
		origin.Opaque != "" || origin.RawQuery != "" || origin.ForceQuery ||
		origin.Fragment != "" || origin.RawPath != "" || (origin.Path != "" && origin.Path != "/") {
		return nil, errors.New("url must be an HTTP origin without a path or credentials")
	}
	if origin.Scheme == "https" {
		return origin, nil
	}
	if address, err := netip.ParseAddr(origin.Hostname()); origin.Scheme == "http" && err == nil && address.IsLoopback() {
		return origin, nil
	}
	return nil, errors.New("use HTTPS for an upstream outside the local loopback interface")
}

func (c *Config) resolvePath(filename string) string {
	if filepath.IsAbs(filename) {
		return filepath.Clean(filename)
	}
	return filepath.Join(filepath.Dir(c.path), filename)
}

func (c *Config) fileSecrets() (map[string]string, error) {
	if c.data.SecretsFile == "" {
		return nil, nil
	}
	c.data.SecretsFile = c.resolvePath(c.data.SecretsFile)
	file, err := os.Open(c.data.SecretsFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var values map[string]string
	decoder := json.NewDecoder(io.LimitReader(file, 1<<18))
	if decoder.Decode(&values) != nil || values == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("secrets_file must be a JSON object of key names and strings")
	}
	return values, nil
}

func readSecret(name string, fileSecrets map[string]string) (string, error) {
	if !envName.MatchString(name) {
		return "", errors.New("expected an environment variable name")
	}
	secret, found := os.LookupEnv(name)
	if !found {
		secret = fileSecrets[name]
	}
	if len(secret) < 24 || len(secret) > 4096 || strings.IndexFunc(secret, func(r rune) bool {
		return r <= 32 || r >= 127
	}) >= 0 {
		return "", fmt.Errorf("%s must contain 24–4096 printable ASCII characters without spaces", name)
	}
	return secret, nil
}

func (c *Config) PublicAddr() string { return c.data.Listen }
func (c *Config) AdminAddr() string  { return c.data.AdminListen }
func (c *Config) AdminPath() string  { return c.data.AdminPath }
func (c *Config) SharedPort() bool   { return c.PublicAddr() == c.AdminAddr() }
