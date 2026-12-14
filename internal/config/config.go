// Package config loads the dashboard configuration from environment variables.
package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/artifactstore"
)

// DefaultTemplateSource is the official tb-templates catalog.
const DefaultTemplateSource = "https://raw.githubusercontent.com/finn-freitag/tb-templates/main/catalog.json"

// Config is the complete runtime configuration.
type Config struct {
	DatabaseURL string
	DataDir     string
	SecretKey   string

	BaseDomain    string // e.g. servers.finnfreitag.com
	DashboardHost string // e.g. dashboard.finnfreitag.com (optional)
	PublicURL     string // public URL of the dashboard, used in emails/links (optional)

	HTTPListen string // UI/API listener, default :8080
	GRPCListen string // agent listener, default :7443
	GRPCHosts  []string
	// GRPCEndpoint is what agents should use as dashboard.endpoint (shown to the admin).
	GRPCEndpoint string

	PortRangeStart int
	PortRangeEnd   int

	GatewayHTTPListen       string // default :80, empty = off
	GatewayHTTPSListen      string // default :443, empty = off
	GatewayPublicAddress    string // bind address for exposure "public", default 0.0.0.0
	GatewayTailscaleAddress string // bind address for exposure "tailscale"
	GatewayFallbackHTTP     string // host:port for unknown hosts on :80
	GatewayFallbackHTTPS    string // host:port for unknown SNI on :443
	GatewayRateLimit        int    // new connections per source IP per minute, 0 = off

	ACMEEmail    string
	ACMEDirURL   string // optional, e.g. Let's Encrypt staging
	ACMECacheDir string

	GuacamoleURL        string
	GuacamoleJSONSecret string
	GuacamoleUpstream   string // e.g. http://127.0.0.1:8081
	// GuacamoleLoginHelper routes Guacamole logins through a small page the
	// gateway serves on the Guacamole host (fresh session per login). Only
	// valid when the gateway serves TOSSBOX_GUACAMOLE_URL's host.
	GuacamoleLoginHelper bool

	// TrustedProxies are reverse proxies whose X-Forwarded-For header is
	// believed (client IPs for login rate limiting, audit and allowlists).
	TrustedProxies []netip.Prefix

	TemplateSources []string

	AdminUsername string
	AdminPassword string

	// Artifacts: storage of off-node backups and captured images.
	Artifacts artifactstore.Config
	// ArtifactMaxBytes is the size limit of a single artifact.
	ArtifactMaxBytes int64
	// ArtifactTokenTTL is the lifetime of upload/download tokens for agents.
	ArtifactTokenTTL time.Duration
	// SMTP for email notifications, OIDC for single sign-on.
	SMTP SMTP
	OIDC OIDC
	// DisablePasswordLogin turns the local username/password login off
	// (TOSSBOX_PASSWORD_LOGIN=false); API tokens keep working.
	DisablePasswordLogin bool

	SessionTTL    time.Duration
	SecureCookies bool
	LogLevel      string
	LogFormat     string // text | json
}

// Load reads the configuration from the environment.
func Load() (*Config, error) {
	c := &Config{
		DatabaseURL:             env("TOSSBOX_DATABASE_URL", "postgres://tossbox:tossbox@127.0.0.1:5432/tossbox?sslmode=disable"),
		DataDir:                 env("TOSSBOX_DATA_DIR", "/data"),
		SecretKey:               env("TOSSBOX_SECRET_KEY", ""),
		BaseDomain:              strings.ToLower(strings.Trim(env("TOSSBOX_BASE_DOMAIN", "servers.localhost"), ".")),
		DashboardHost:           strings.ToLower(env("TOSSBOX_DASHBOARD_HOST", "")),
		PublicURL:               strings.TrimRight(env("TOSSBOX_PUBLIC_URL", ""), "/"),
		HTTPListen:              env("TOSSBOX_HTTP_LISTEN", ":8080"),
		GRPCListen:              env("TOSSBOX_GRPC_LISTEN", ":7443"),
		GRPCHosts:               list(env("TOSSBOX_GRPC_HOSTS", "")),
		GRPCEndpoint:            env("TOSSBOX_GRPC_ENDPOINT", ""),
		GatewayHTTPListen:       env("TOSSBOX_GATEWAY_HTTP_LISTEN", ":80"),
		GatewayHTTPSListen:      env("TOSSBOX_GATEWAY_HTTPS_LISTEN", ":443"),
		GatewayPublicAddress:    env("TOSSBOX_GATEWAY_PUBLIC_ADDRESS", "0.0.0.0"),
		GatewayTailscaleAddress: env("TOSSBOX_GATEWAY_TAILSCALE_ADDRESS", ""),
		GatewayFallbackHTTP:     env("TOSSBOX_GATEWAY_FALLBACK_HTTP", ""),
		GatewayFallbackHTTPS:    env("TOSSBOX_GATEWAY_FALLBACK_HTTPS", ""),
		ACMEEmail:               env("TOSSBOX_ACME_EMAIL", ""),
		ACMEDirURL:              env("TOSSBOX_ACME_DIRECTORY_URL", ""),
		GuacamoleURL:            strings.TrimRight(env("TOSSBOX_GUACAMOLE_URL", ""), "/"),
		GuacamoleJSONSecret:     env("TOSSBOX_GUACAMOLE_JSON_SECRET", ""),
		GuacamoleUpstream:       env("TOSSBOX_GUACAMOLE_UPSTREAM", "http://127.0.0.1:8081"),
		TemplateSources:         list(env("TOSSBOX_TEMPLATE_SOURCES", DefaultTemplateSource)),
		AdminUsername:           env("TOSSBOX_ADMIN_USERNAME", "admin"),
		AdminPassword:           env("TOSSBOX_ADMIN_PASSWORD", ""),
		LogLevel:                env("TOSSBOX_LOG_LEVEL", "info"),
		LogFormat:               env("TOSSBOX_LOG_FORMAT", "text"),
	}
	c.ACMECacheDir = env("TOSSBOX_ACME_CACHE_DIR", c.DataDir+"/acme")
	if err := c.loadArtifacts(); err != nil {
		return nil, err
	}

	var err error
	if c.PortRangeStart, c.PortRangeEnd, err = portRange(env("TOSSBOX_PORT_RANGE", "40000-49999")); err != nil {
		return nil, err
	}
	if c.GatewayRateLimit, err = strconv.Atoi(env("TOSSBOX_GATEWAY_RATE_LIMIT", "60")); err != nil {
		return nil, fmt.Errorf("TOSSBOX_GATEWAY_RATE_LIMIT: %w", err)
	}
	ttl, err := time.ParseDuration(env("TOSSBOX_SESSION_TTL", "720h"))
	if err != nil {
		return nil, fmt.Errorf("TOSSBOX_SESSION_TTL: %w", err)
	}
	c.SessionTTL = ttl
	c.SecureCookies = env("TOSSBOX_SECURE_COOKIES", "auto") == "true" ||
		(env("TOSSBOX_SECURE_COOKIES", "auto") == "auto" && strings.HasPrefix(c.PublicURL, "https://"))

	if c.GRPCEndpoint == "" {
		host := c.DashboardHost
		if host == "" && len(c.GRPCHosts) > 0 {
			host = c.GRPCHosts[0]
		}
		if host == "" {
			host = "localhost"
		}
		c.GRPCEndpoint = host + ":" + portOf(c.GRPCListen)
	}
	if c.GuacamoleURL != "" && len(c.GuacamoleJSONSecret) != 32 {
		return nil, fmt.Errorf("TOSSBOX_GUACAMOLE_JSON_SECRET must be 32 hex characters when TOSSBOX_GUACAMOLE_URL is set")
	}
	switch h := env("TOSSBOX_GUACAMOLE_LOGIN_HELPER", "auto"); h {
	case "true", "false":
		c.GuacamoleLoginHelper = h == "true"
	case "auto":
		// With ACME the gateway itself terminates TLS for the Guacamole
		// host, so it certainly serves the helper page.
		if u, err := url.Parse(c.GuacamoleURL); err == nil && c.GuacamoleURL != "" {
			c.GuacamoleLoginHelper = strings.EqualFold(u.Hostname(), c.GuacamoleHost()) && c.ACMEEmail != ""
		}
	default:
		return nil, fmt.Errorf("TOSSBOX_GUACAMOLE_LOGIN_HELPER: want auto, true or false, got %q", h)
	}
	for _, e := range list(env("TOSSBOX_TRUSTED_PROXIES", "")) {
		p, err := netip.ParsePrefix(e)
		if err != nil {
			a, err2 := netip.ParseAddr(e)
			if err2 != nil {
				return nil, fmt.Errorf("TOSSBOX_TRUSTED_PROXIES: %q is not an IP or CIDR", e)
			}
			p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		c.TrustedProxies = append(c.TrustedProxies, p.Masked())
	}
	if err := c.loadAccounts(); err != nil {
		return nil, err
	}
	return c, nil
}

// GuacamoleEnabled reports whether the optional Guacamole integration is configured.
func (c *Config) GuacamoleEnabled() bool { return c.GuacamoleURL != "" && c.GuacamoleJSONSecret != "" }

// GuacamoleHost is the hostname Guacamole is served on by the gateway.
func (c *Config) GuacamoleHost() string { return "guacamole." + c.BaseDomain }

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func portRange(s string) (int, int, error) {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return 0, 0, fmt.Errorf("TOSSBOX_PORT_RANGE: want START-END, got %q", s)
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(a))
	hi, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || lo < 1 || hi > 65535 || lo > hi {
		return 0, 0, fmt.Errorf("TOSSBOX_PORT_RANGE: invalid range %q", s)
	}
	return lo, hi, nil
}

func portOf(listen string) string {
	if i := strings.LastIndex(listen, ":"); i >= 0 {
		return listen[i+1:]
	}
	return listen
}

// loadArtifacts reads the TOSSBOX_ARTIFACTS_* variables.
func (c *Config) loadArtifacts() error {
	a := artifactstore.Config{
		Backend:          strings.ToLower(env("TOSSBOX_ARTIFACTS_BACKEND", "local")),
		Dir:              env("TOSSBOX_ARTIFACTS_DIR", c.DataDir+"/artifacts"),
		S3Endpoint:       env("TOSSBOX_ARTIFACTS_S3_ENDPOINT", ""),
		S3Region:         env("TOSSBOX_ARTIFACTS_S3_REGION", ""),
		S3Bucket:         env("TOSSBOX_ARTIFACTS_S3_BUCKET", ""),
		S3Prefix:         env("TOSSBOX_ARTIFACTS_S3_PREFIX", ""),
		S3AccessKey:      env("TOSSBOX_ARTIFACTS_S3_ACCESS_KEY", ""),
		S3SecretKey:      env("TOSSBOX_ARTIFACTS_S3_SECRET_KEY", ""),
		S3PathStyle:      strings.ToLower(env("TOSSBOX_ARTIFACTS_S3_PATH_STYLE", "auto")),
		S3Insecure:       env("TOSSBOX_ARTIFACTS_S3_INSECURE", "false") == "true",
		ResticBinary:     env("TOSSBOX_ARTIFACTS_RESTIC_BINARY", "restic"),
		ResticRepository: env("TOSSBOX_ARTIFACTS_RESTIC_REPOSITORY", ""),
		ResticPassword:   env("TOSSBOX_ARTIFACTS_RESTIC_PASSWORD", ""),
	}
	if f := env("TOSSBOX_ARTIFACTS_RESTIC_PASSWORD_FILE", ""); f != "" && a.ResticPassword == "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("TOSSBOX_ARTIFACTS_RESTIC_PASSWORD_FILE: %w", err)
		}
		a.ResticPassword = strings.TrimRight(string(b), "\r\n")
	}
	if a.S3SecretKey == "" {
		if f := env("TOSSBOX_ARTIFACTS_S3_SECRET_KEY_FILE", ""); f != "" {
			b, err := os.ReadFile(f)
			if err != nil {
				return fmt.Errorf("TOSSBOX_ARTIFACTS_S3_SECRET_KEY_FILE: %w", err)
			}
			a.S3SecretKey = strings.TrimSpace(string(b))
		}
	}
	if v := env("TOSSBOX_ARTIFACTS_S3_PART_SIZE_MB", ""); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 5 {
			return fmt.Errorf("TOSSBOX_ARTIFACTS_S3_PART_SIZE_MB: want a number >= 5, got %q", v)
		}
		a.S3PartSize = n << 20
	}
	switch a.Backend {
	case "local", "s3", "restic":
	default:
		return fmt.Errorf("TOSSBOX_ARTIFACTS_BACKEND: want local, s3 or restic, got %q", a.Backend)
	}
	c.Artifacts = a
	gb, err := strconv.ParseInt(env("TOSSBOX_ARTIFACTS_MAX_SIZE_GB", "500"), 10, 64)
	if err != nil || gb < 1 {
		return fmt.Errorf("TOSSBOX_ARTIFACTS_MAX_SIZE_GB: want a positive number")
	}
	c.ArtifactMaxBytes = gb << 30
	ttl, err := time.ParseDuration(env("TOSSBOX_ARTIFACTS_TOKEN_TTL", "24h"))
	if err != nil || ttl < 10*time.Minute || ttl > 7*24*time.Hour {
		return fmt.Errorf("TOSSBOX_ARTIFACTS_TOKEN_TTL: want a duration between 10m and 168h")
	}
	c.ArtifactTokenTTL = ttl
	return nil
}
