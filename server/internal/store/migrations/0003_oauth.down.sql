-- Loses every MCP connection. Each MCP client must sign in again.
DROP TABLE oauth_tokens;
DROP TABLE oauth_grants;
DROP TABLE oauth_codes;
DROP TABLE oauth_requests;
