// Package id provides prefixed short random IDs and TypeIDs (UUIDv7).
// New / NewTypeID accept fixed valid prefixes in code; corresponding Safe functions return argument errors for dynamic prefixes.
// Standard library random source failure terminates the process and is not recoverable. Domains bind prefix and format through named strings, constructors, and Validate.
// ValidPrefix checks prefixes; ValidShort / ValidTypeID check complete canonical IDs. None proves resource existence or permission.
// Parse / HasPrefix only split and check prefixes; ParseStrict accepts Crockford uppercase and O/I/L aliases, retaining input spelling.
// Decode128 decodes any 128-bit value and cannot replace TypeID validation. TypeID includes creation time, but sorting cannot replace business sequence numbers.
package id
