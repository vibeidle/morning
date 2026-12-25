package http

import (
	jsonv1 "encoding/json"
	json "encoding/json/v2"
	"slices"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// pageResponseSize measures the actual success envelope encoding, including code, data, pagination, and escaping.
func pageResponseSize(value any) int {
	raw, err := json.Marshal(basehttp.OKResponse(value), jsonv1.OmitEmptyWithLegacySemantics(true), base.LocalTimes)
	if err != nil {
		return model.MaxResponseBytes + 1
	}
	return len(raw)
}

// fitItemWindow returns the number of consecutive items from the specified end that fit the public response budget; returns 0 if even one item exceeds it.
func fitItemWindow[T any](build func([]T) any, items []T, fromEnd bool) int {
	used := pageResponseSize(build([]T{}))
	fitted := 0
	add := func(index int) bool {
		size := encodedSize(items[index])
		if fitted > 0 {
			size++
		}
		if used+size > model.MaxResponseBytes {
			return false
		}
		used += size
		fitted++
		return true
	}
	if fromEnd {
		for index := range slices.Backward(items) {
			if !add(index) {
				break
			}
		}
	} else {
		for index := range items {
			if !add(index) {
				break
			}
		}
	}
	return fitted
}

func encodedSize(value any) int {
	raw, err := json.Marshal(value, jsonv1.OmitEmptyWithLegacySemantics(true), base.LocalTimes)
	if err != nil {
		return model.MaxResponseBytes + 1
	}
	return len(raw)
}

// publicPageError indicates that one record still exceeds the protocol limit after expansion for the public API.
func publicPageError() error {
	return errors.ErrUpstream.New("Channel record cannot fit the public response budget.")
}
