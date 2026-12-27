// Package config reads the server settings from env variables.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kelpikz/shelf/server/internal/utils"
)

type Config struct {
	OwnerEmail         string
	OwnerGitHubID      int64 // the number of the Owner's GitHub account; it never changes
	GitHubClientID     string
	GitHubClientSecret string
	// AdminURL is the origin of the admin host, for example
	// "https://files-admin.ajitha.fyi". It has no path and no trailing slash.
	AdminURL string
	// FilesURL is the origin of the Sites host, for example
	// "https://files.ajitha.fyi". It has no path and no trailing slash.
	FilesURL            string
	DataDir             string
	BindAddr            string // empty means all addresses
	Port                string
	UploadMinFreeBytes  uint64
	SiteStorageMaxBytes int64
	// Upload limits. The CLI reads them from GET /api/v1/limits.
	UploadMaxBytes         int64 // the .tar.gz
	UploadMaxUnpackedBytes int64
	UploadTimeout          time.Duration
	MCPResourceURL         string
	MCPClientID            string
	MCPRedirectURIs        []string
}

// Load reads the config. Values from a local .env file are used only when the
// env variable is not already set.
func Load() (Config, error) {
	if err := loadDotEnv(".env"); err != nil {
		return Config{}, err
	}

	c := Config{
		OwnerEmail:         os.Getenv("OWNER_EMAIL"),
		GitHubClientID:     os.Getenv("GITHUB_CLIENT_ID"),
		GitHubClientSecret: os.Getenv("GITHUB_CLIENT_SECRET"),
		AdminURL:           strings.TrimSuffix(os.Getenv("ADMIN_URL"), "/"),
		FilesURL:           strings.TrimSuffix(os.Getenv("FILES_URL"), "/"),
		DataDir:            dataDir(),
		BindAddr:           os.Getenv("BIND_ADDR"),
		Port:               envOr("PORT", "8080"),
	}

	ownerID := os.Getenv("OWNER_GITHUB_ID")

	var missing []string
	for name, v := range map[string]string{
		"OWNER_EMAIL":          c.OwnerEmail,
		"OWNER_GITHUB_ID":      ownerID,
		"GITHUB_CLIENT_ID":     c.GitHubClientID,
		"GITHUB_CLIENT_SECRET": c.GitHubClientSecret,
		"ADMIN_URL":            c.AdminURL,
		"FILES_URL":            c.FilesURL,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing env variables: %s", strings.Join(missing, ", "))
	}

	admin, err := checkOrigin("ADMIN_URL", c.AdminURL, "https://files-admin.example.com")
	if err != nil {
		return Config{}, err
	}
	files, err := checkOrigin("FILES_URL", c.FilesURL, "https://files.example.com")
	if err != nil {
		return Config{}, err
	}
	// The server picks the Admin page or the Sites by the host name.
	if strings.EqualFold(admin.Host, files.Host) {
		return Config{}, fmt.Errorf("ADMIN_URL and FILES_URL must have different hosts, got %q for both", admin.Host)
	}

	// The Owner check compares ASCII only (see auth.IsOwner).
	if !utils.IsASCII(c.OwnerEmail) || strings.Count(c.OwnerEmail, "@") != 1 {
		return Config{}, fmt.Errorf("OWNER_EMAIL must be one plain ASCII email address, got %q", c.OwnerEmail)
	}

	c.OwnerGitHubID, err = strconv.ParseInt(ownerID, 10, 64)
	if err != nil || c.OwnerGitHubID <= 0 {
		return Config{}, fmt.Errorf("OWNER_GITHUB_ID must be the number of a GitHub account, got %q", ownerID)
	}
	c.UploadMinFreeBytes, err = strconv.ParseUint(envOr("UPLOAD_MIN_FREE_BYTES", "1073741824"), 10, 64)
	if err != nil {
		return Config{}, fmt.Errorf("UPLOAD_MIN_FREE_BYTES must be a nonnegative byte count")
	}
	c.SiteStorageMaxBytes, err = strconv.ParseInt(envOr("SITE_STORAGE_MAX_BYTES", "0"), 10, 64)
	if err != nil || c.SiteStorageMaxBytes < 0 {
		return Config{}, fmt.Errorf("SITE_STORAGE_MAX_BYTES must be a nonnegative byte count")
	}
	if c.UploadMaxBytes, err = positive("UPLOAD_MAX_BYTES", 10<<20); err != nil {
		return Config{}, err
	}
	if c.UploadMaxUnpackedBytes, err = positive("UPLOAD_MAX_UNPACKED_BYTES", 50<<20); err != nil {
		return Config{}, err
	}
	seconds, err := positive("UPLOAD_TIMEOUT_SECONDS", 120)
	if err != nil {
		return Config{}, err
	}
	c.UploadTimeout = time.Duration(seconds) * time.Second

	if err := configureMCP(&c, os.Getenv("MCP_RESOURCE_URL"), envOr("MCP_CLIENT_ID", "shelf-mcp"), os.Getenv("MCP_REDIRECT_URIS")); err != nil {
		return Config{}, err
	}
	return c, nil
}

// positive reads a whole number above 0, or gives fallback when name is not set.
func positive(name string, fallback int64) (int64, error) {
	v, err := strconv.ParseInt(envOr(name, strconv.FormatInt(fallback, 10)), 10, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%s must be a whole number above 0", name)
	}
	return v, nil
}

// LoadDataDir reads only DATA_DIR. The recovery tools in cmd/ use it, so
// they work without the GitHub secrets.
func LoadDataDir() (string, error) {
	if err := loadDotEnv(".env"); err != nil {
		return "", err
	}
	return dataDir(), nil
}

func dataDir() string { return envOr("DATA_DIR", "data") }

// checkOrigin checks that value is a plain origin, like example.
func checkOrigin(name, value, example string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.Path != "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(value, "#") {
		return nil, fmt.Errorf("%s must look like %s, got %q", name, example, value)
	}
	host := u.Hostname()
	if u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && !strings.HasSuffix(host, ".localhost") {
		log.Printf("warning: %s uses http, not https: %s", name, value)
	}
	return u, nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if _, set := os.LookupEnv(key); !set {
			os.Setenv(key, value)
		}
	}
	return s.Err()
}
