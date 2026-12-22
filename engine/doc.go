// Package engine is the embeddable AOCI-CODE kernel: the deterministic core
// the aoci binary runs behind its CLI and MCP entry points, offered as a Go
// library so a scheduler or a remote service can open a repository, read its
// formal cognition and governance facts, and execute the nine MCP tools in
// process without spawning a server.
//
// The library implements nothing a second time. Every read is the loader,
// projection, and governance assessment the CLI and the MCP tools use, and
// every write goes through the same nine tools, hosted over an in-memory MCP
// transport. The public types are projections of formal bytes; the machine
// contracts under spec/public remain authoritative, and the aoci-engine-
// library contract there states what this package promises.
//
// The engine calls no model, holds no credential, and reaches no remote
// service. Open and the read projections do not mutate process-wide Locale
// state, and multiple repositories with different Locales can be opened and
// served concurrently in the same process.
package engine
