package config

// Version is shared by the CLI, health endpoint and MCP handshake. The release
// build sets it from the validated Git tag via go build -ldflags -X.
var Version = "2.0.0-dev"
