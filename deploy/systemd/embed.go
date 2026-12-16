// Package systemd embeds the shipped user unit so the Agent's install
// subcommand renders the same file CI verifies.
package systemd

import _ "embed"

// Unit is deploy/systemd/command-relay-agent.service.
//
//go:embed command-relay-agent.service
var Unit string
