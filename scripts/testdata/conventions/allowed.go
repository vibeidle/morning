package conventions

import (
	stderrors "errors"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

var (
	_ base.FileID
	_ model.File
	_ errors.Definition
	_ = stderrors.Is
)
