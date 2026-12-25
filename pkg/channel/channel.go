// Package channel connects source accounts to morning through a Channel service.
//
// Create a Service with New(Config), then register tools with Handle or Tool,
// raw file handlers with Files, and middleware with Use before calling Run.
// MorningURL selects HTTP(S) or a Unix socket carrying the same Channel protocol.
// The Service provides tool discovery, calls, and file routes and owns remote registration,
// API key recovery, heartbeats, the reverse connection, event reporting, and sync.
// Tool arguments are validated against their declared schemas; handlers own business behavior.
package channel
