package model

import (
	"encoding/json/jsontext"

	"github.com/vibeidle/morning/internal/llm"
)

// ToolResource combines persisted configuration with executable tools registered in code, without writing built-in tools to the database.
type ToolResource struct {
	// Kind is function (also the zero value) or custom raw text.
	Kind string
	// Format is the custom input format, if declared.
	Format *llm.ToolFormat

	// Tool contains tool identity and configuration; built-in tools have an empty Template.
	Tool Tool
	// Domain is the built-in declaration's stable display grouping key; configured tools have none.
	Domain string
	// Builtin reports whether this is an immutable built-in tool.
	Builtin bool
	// InputSchema describes execution arguments, distinct from the creation configuration schema.
	InputSchema jsontext.Value
	// ReadOnly reports whether the tool is read-only, determined by its implementation and validated configuration.
	ReadOnly bool
	// ManagementOnly restricts use to trusted management entry points.
	ManagementOnly bool
	// TimeoutSeconds is the time limit per call.
	TimeoutSeconds int64
}
