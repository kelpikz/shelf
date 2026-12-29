package config

import "testing"

func TestMCPConfigRequiresExactSafeURLs(t *testing.T) {
	c := Config{AdminURL: "http://localhost:8080"}
	if err := configureMCP(&c, "http://localhost:8081/mcp"); err != nil || c.MCPResourceURL != "http://localhost:8081/mcp" {
		t.Fatalf("%v %q", err, c.MCPResourceURL)
	}
	for _, resource := range []string{
		"http://remote.example/mcp",
		"http://localhost.evil.example/mcp",
		"https://mcp.example/mcp?x=1",
		"https://mcp.example/mcp#fragment",
	} {
		if err := configureMCP(&c, resource); err == nil {
			t.Errorf("accepted %s", resource)
		}
	}
}
