package model

import "slices"

// MaxRecordBytes is the encoding limit for one Session, Message, or Submessage.
const MaxRecordBytes = 3670016

// MaxResponseBytes is the protocol limit for a success response envelope, including pagination and escaping.
const MaxResponseBytes = 4194304

// MaxPageBytes is the soft target for items when assembling a page; one record can still occupy a page alone up to its limit.
const MaxPageBytes = MaxRecordBytes

// MaxTableDefinitionBytes bounds both submitted and canonical table definitions.
const MaxTableDefinitionBytes = 1 << 20

// WorkspaceEnvelopeLimit allows worst-case JSON escaping for a catalog tool's arguments, or the REST route that shares its body; decoded budgets remain in the service.
func WorkspaceEnvelopeLimit(tool string) int64 {
	switch tool {
	case "doc.edit", "table.upsert", "table.delete", "table.create", "table.column", "table.view":
		return 6*(1<<20) + 64<<10
	case "plugin.install":
		return 6*MaxPluginBundleBytes + 64<<10
	case "doc.write":
		return 6*(4<<20) + 64<<10
	case "table.batch":
		return 6*(16<<20) + 64<<10
	default:
		return 1 << 20
	}
}

type sized interface {
	Size() int
}

// PageFit returns the length of the prefix in read order that fits [MaxPageBytes], retaining at least one record when nonempty.
func PageFit[T sized](items []T) int {
	used := 2
	for index, item := range items {
		size := item.Size()
		if index > 0 {
			size++
		}
		if index > 0 && used+size > MaxPageBytes {
			return index
		}
		used += size
	}
	return len(items)
}

// PageFitFromEnd returns the length of the suffix in read order that fits [MaxPageBytes], retaining at least one record when nonempty.
func PageFitFromEnd[T sized](items []T) int {
	used := 2
	for index, item := range slices.Backward(items) {
		size := item.Size()
		accepted := len(items) - 1 - index
		if accepted > 0 {
			size++
		}
		if accepted > 0 && used+size > MaxPageBytes {
			return accepted
		}
		used += size
	}
	return len(items)
}
