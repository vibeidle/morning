package channel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const defaultResourcePageSize = 100

// ResourceHandler returns the content for one registered resource URI.
type ResourceHandler func(context.Context) (model.ResourceContent, error)

type registeredResource struct {
	spec    model.ResourceSpec
	handler ResourceHandler
}

// Resource registers a read-only resource declaration and handler before Run.
func (service *Service) Resource(spec model.ResourceSpec, handler ResourceHandler) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.running {
		return errors.ErrConflict.New("Register resources before Run.")
	}
	if !validResourceURI(spec.URI) {
		return errors.ErrInvalidArgument.New("Resource URI must be a valid URI with a scheme.")
	}
	if strings.TrimSpace(spec.Name) == "" || !utf8.ValidString(spec.Name) {
		return errors.ErrInvalidArgument.New("Resource name is required.")
	}
	if handler == nil {
		return errors.ErrInvalidArgument.New("Resource handler is required.")
	}
	if spec.Size != nil && *spec.Size < 0 {
		return errors.ErrInvalidArgument.New("Resource size must be non-negative.")
	}
	cloned, err := cloneResourceSpecChecked(spec)
	if err != nil {
		return err
	}
	if service.resources == nil {
		service.resources = make(map[string]registeredResource)
	}
	if _, exists := service.resources[cloned.URI]; exists {
		return errors.ErrConflict.New("Duplicate resource URI.")
	}
	service.resources[cloned.URI] = registeredResource{spec: cloned, handler: handler}
	return nil
}

// UI registers the Channel's UI manifest as the standard ui://manifest resource.
func (service *Service) UI(manifest model.UIManifest) error {
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	size := int64(len(raw))
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	text := string(raw)
	spec := model.ResourceSpec{
		URI:      model.UIManifestResourceURI,
		Name:     "ui-manifest",
		MIMEType: model.UIManifestMIMEType,
		Size:     &size,
		Meta:     map[string]any{model.MetaSHA256Key: digest},
	}
	return service.Resource(spec, func(context.Context) (model.ResourceContent, error) {
		return model.ResourceContent{
			URI:      model.UIManifestResourceURI,
			MIMEType: model.UIManifestMIMEType,
			Text:     text,
		}, nil
	})
}

// Skill registers a Markdown Skill as skill://<name>/SKILL.md.
func (service *Service) Skill(spec model.SkillSpec) error {
	if !id.ValidSemantic(spec.Name) {
		return errors.ErrInvalidArgument.New("Invalid skill name.")
	}
	if strings.TrimSpace(spec.Content) == "" || !utf8.ValidString(spec.Content) {
		return errors.ErrInvalidArgument.New("Skill content must be non-empty valid UTF-8.")
	}
	if len(spec.Content) > model.MaxChannelSkillBytes {
		return errors.ErrInvalidArgument.New("Skill content exceeds 256 KiB limit.")
	}
	size := int64(len(spec.Content))
	sum := sha256.Sum256([]byte(spec.Content))
	digest := hex.EncodeToString(sum[:])
	title := spec.Title
	if title == "" {
		title = spec.Name
	}
	uri := "skill://" + spec.Name + "/SKILL.md"
	content := spec.Content
	resSpec := model.ResourceSpec{
		URI:         uri,
		Name:        spec.Name,
		Title:       title,
		Description: spec.Description,
		MIMEType:    model.SkillMIMEType,
		Size:        &size,
		Meta:        map[string]any{model.MetaSHA256Key: digest},
	}
	return service.Resource(resSpec, func(context.Context) (model.ResourceContent, error) {
		return model.ResourceContent{
			URI:      uri,
			MIMEType: model.SkillMIMEType,
			Text:     content,
		}, nil
	})
}

func validResourceURI(raw string) bool {
	if raw == "" || len(raw) > 2048 || !utf8.ValidString(raw) {
		return false
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f }) {
		return false
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme != ""
}

func cloneResourceSpecChecked(spec model.ResourceSpec) (model.ResourceSpec, error) {
	if spec.Size != nil {
		size := *spec.Size
		spec.Size = &size
	}
	if spec.Meta != nil {
		meta, err := cloneResourceMeta(spec.Meta)
		if err != nil {
			return model.ResourceSpec{}, err
		}
		spec.Meta = meta
	}
	return spec, nil
}

func cloneResourceSpec(spec model.ResourceSpec) model.ResourceSpec {
	cloned, err := cloneResourceSpecChecked(spec)
	if err != nil {
		if spec.Size != nil {
			size := *spec.Size
			spec.Size = &size
		}
		spec.Meta = nil
		return spec
	}
	return cloned
}

func cloneResourceMeta(meta map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Resource metadata must be JSON-serializable.")
	}
	var cloned map[string]any
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil, errors.ErrInvalidArgument.New("Resource metadata must be JSON-serializable.")
	}
	return cloned, nil
}
