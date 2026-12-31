package config

import (
	"fmt"
	"net/url"
	"strings"
)

func configureMCP(c *Config, resource, secret string) error {
	if resource == "" {
		return nil
	}
	u, err := url.Parse(resource)
	if err != nil || !safeOAuthURL(u) || u.Path != "/mcp" {
		return fmt.Errorf("MCP_RESOURCE_URL must be an HTTPS URL ending in /mcp; only loopback hosts can use HTTP")
	}
	issuer, err := url.Parse(c.AdminURL)
	if err != nil || !safeOAuthURL(issuer) {
		return fmt.Errorf("MCP login requires HTTPS ADMIN_URL; only loopback hosts can use HTTP")
	}
	if !validMCPSecret(secret) {
		return fmt.Errorf("MCP_EXCHANGE_SECRET must be 32 to 256 printable ASCII characters with no spaces")
	}
	c.MCPResourceURL = resource
	c.MCPExchangeSecret = secret
	return nil
}

func validMCPSecret(s string) bool {
	if len(s) < 32 || len(s) > 256 {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func safeOAuthURL(u *url.URL) bool {
	if u == nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(u.String(), "#") {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}
