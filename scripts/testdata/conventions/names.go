package conventions

import (
	standard "errors"

	"github.com/vibeidle/morning/internal/base/model"
	domain "github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

var (
	_ = standard.Is
	_ model.FileID
	_ domain.File
	_ errors.Definition
)
