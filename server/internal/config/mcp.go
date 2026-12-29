package config

import (
	"fmt"
	"net/url"
	"strings"
)

func configureMCP(c *Config, resource string) error {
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
	c.MCPResourceURL = resource
	return nil
}

func safeOAuthURL(u *url.URL) bool {
	if u == nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(u.String(), "#") {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}
