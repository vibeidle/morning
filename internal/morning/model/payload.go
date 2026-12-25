package model

import (
	"fmt"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ParsePayload validates the protocol object and size before converting to database JSON; SQL NULL means not provided.
func ParsePayload(raw []byte) (sqltype.JSON, error) {
	if err := base.ValidateObject(raw); err != nil {
		return sqltype.JSON{}, err
	}
	if len(raw) == 0 {
		return sqltype.JSON{}, nil
	}
	return sqltype.ParseJSON(raw)
}

// validatePayload checks only business shape and size; construction or Scan already guarantees SQL JSON syntax and value domains.
func validatePayload(value sqltype.JSON) error {
	raw := value.Bytes()
	if len(raw) != 0 && (len(raw) > base.MaxPayloadBytes || raw[0] != '{') {
		return fmt.Errorf("payload must be a JSON object of at most %d KiB", base.MaxPayloadBytes>>10)
	}
	return nil
}
