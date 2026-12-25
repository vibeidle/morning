//go:build go1.27

// Copyright 2026 Example Authors.
// SPDX-License-Identifier: MIT

// Package sample exercises the comment checks.
package sample

//go:generate go version

// @Summary A Swag operation

// Settings refers to AGENTS.md. A URL such as
// https://example.org/internal/missing.go and the import path
// github.com/vibeidle/morning/internal/missing.go are not repository paths.
type Settings struct {
	// Value is the displayed text.
	Value string
}

const Example = "// see internal/missing.go"
