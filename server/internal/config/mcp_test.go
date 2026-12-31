package config

import (
	"strings"
	"testing"
)

func TestMCPConfigRequiresExactSafeURLsAndSecret(t *testing.T) {
	secret := strings.Repeat("s", 32)
	c := Config{AdminURL: "http://localhost:8080"}
	if err := configureMCP(&c, "", ""); err != nil || c.MCPResourceURL != "" || c.MCPExchangeSecret != "" {
		t.Fatalf("disabled MCP: %v %+v", err, c)
	}
	if err := configureMCP(&c, "http://localhost:8081/mcp", secret); err != nil || c.MCPResourceURL != "http://localhost:8081/mcp" || c.MCPExchangeSecret != secret {
		t.Fatalf("%v %q %q", err, c.MCPResourceURL, c.MCPExchangeSecret)
	}
	for _, resource := range []string{
		"http://remote.example/mcp",
		"http://localhost.evil.example/mcp",
		"https://mcp.example/mcp?x=1",
		"https://mcp.example/mcp#fragment",
	} {
		if err := configureMCP(&c, resource, secret); err == nil {
			t.Errorf("accepted %s", resource)
		}
	}
	for _, badSecret := range []string{
		"",
		strings.Repeat("s", 31),
		strings.Repeat("s", 257),
		strings.Repeat("s", 31) + " ",
		strings.Repeat("s", 31) + "\n",
		strings.Repeat("é", 32),
	} {
		if err := configureMCP(&c, "http://localhost:8081/mcp", badSecret); err == nil {
			t.Errorf("accepted bad secret %q", badSecret)
		}
	}
}
