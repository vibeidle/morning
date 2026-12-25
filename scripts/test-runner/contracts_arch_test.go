package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeArchFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckServicePeerImports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/service/workspace/service.go": `package workspace

import (
	_ "github.com/vibeidle/morning/internal/morning/model"
	_ "github.com/vibeidle/morning/internal/morning/service/workspace/table"
)
`,
		"internal/morning/service/workspace/table/kind.go": `package table

import _ "github.com/vibeidle/morning/internal/morning/service/admin"
`,
		"internal/morning/service/chat/execute.go": `package chat

import _ "github.com/vibeidle/morning/internal/morning/service/plugin"
`,
		"internal/morning/service/web/routing.go": `package web

import _ "github.com/vibeidle/morning/internal/morning/service/plugin"
`,
		"internal/morning/service/chat/execute_test.go": `package chat

import _ "github.com/vibeidle/morning/internal/morning/service/admin"
`,
	})
	err := checkServicePeerImports(root)
	if err == nil {
		t.Fatal("expected peer service import violations")
	}
	for _, want := range []string{
		"internal/morning/service/workspace/table/kind.go:3:",
		"internal/morning/service/chat/execute.go:3:",
		"internal/morning/service/web/routing.go:3:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"service.go", "execute_test.go"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}

	cleanRoot := t.TempDir()
	writeArchFiles(t, cleanRoot, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/service/workspace/service.go": `package workspace

import _ "github.com/vibeidle/morning/internal/morning/service/workspace/table"
`,
		"internal/morning/service/workspace/table/kind.go": "package table\n",
		"internal/morning/service/chat/execute_test.go": `package chat

import _ "github.com/vibeidle/morning/internal/morning/service/plugin"
`,
	})
	if err := checkServicePeerImports(cleanRoot); err != nil {
		t.Fatalf("clean tree failed: %v", err)
	}
}

func TestCheckNoOrphanFoundationPackages(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"cmd/morning/main.go": `package main

import (
	_ "github.com/vibeidle/morning/internal/base/usedbase"
	_ "github.com/vibeidle/morning/pkg/usedpkg"
)
`,
		"pkg/channel/channel.go": `package channel

import _ "github.com/vibeidle/morning/pkg/sdkdep"
`,
		"pkg/usedpkg/used.go":                 "package usedpkg\n",
		"pkg/sdkdep/dep.go":                   "package sdkdep\n",
		"internal/base/usedbase/used.go":      "package usedbase\n",
		"pkg/database/databasetest/helper.go": "package databasetest\n\nimport _ \"testing\"\n",
		"internal/morning/db/db_test.go":      "package db\n\nimport _ \"github.com/vibeidle/morning/pkg/database/databasetest\"\n",
		"pkg/foo/orphan.go":                   "package foo\n",
		"pkg/web/orphan.go":                   "package web\n",
		"internal/base/dead/dead.go":          "package dead\n",
		"web/src/ignored.go":                  "package ignored\n",
	})
	err := checkNoOrphanFoundationPackages(root)
	if err == nil {
		t.Fatal("expected orphan foundation package violations")
	}
	for _, want := range []string{
		"pkg/foo/orphan.go:1:",
		"pkg/web/orphan.go:1:",
		"internal/base/dead/dead.go:1:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"usedpkg", "sdkdep", "usedbase", "databasetest", "web/src"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected orphan report for %s in:\n%v", unwanted, err)
		}
	}

	for _, deadDir := range []string{"pkg/foo", "pkg/web", "internal/base/dead"} {
		if err := os.RemoveAll(filepath.Join(root, deadDir)); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkNoOrphanFoundationPackages(root); err != nil {
		t.Fatalf("clean tree failed: %v", err)
	}
}

func TestCheckNoPackageLevelErrorConstructors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/service/chat/bad.go": `package chat

import (
	stderrors "errors"

	"github.com/vibeidle/morning/pkg/errors"
)

var (
	errBadNew   = errors.ErrNotFound.New("static")
	errBadWrap  = errors.ErrInternal.Wrap(stderrors.New("x"), "boom")
	errDefined  = errors.Define("chat.bad", errors.NotFound, "Bad", "")
	errStd      = stderrors.New("sentinel")
	lazyFactory = func() error { return errors.ErrInternal.New("runtime") }
	eagerIIFE   = func() error {
		return errors.ErrInternal.New("init iife")
	}()
	parenIIFE = (func() error {
		return errors.ErrUnavailable.New("paren init iife")
	})()
)

func atRuntime() error { return errors.ErrInternal.New("runtime") }
`,
		"internal/morning/service/chat/bad_test.go": `package chat

import "github.com/vibeidle/morning/pkg/errors"

var errAllowedInTest = errors.ErrInternal.New("test")
`,
		"pkg/channel/file_open.go": `package channel

import "github.com/vibeidle/morning/pkg/errors"

var ErrFileNotFound = errors.ErrNotFound.New("File is not stored locally.")
`,
		"pkg/other/bad.go": `package other

import apperr "github.com/vibeidle/morning/pkg/errors"

var ErrPkgStack = apperr.ErrUnavailable.Newf("down: %s", "init")
var ErrPkgIIFE = func() error { return apperr.ErrUpstream.New("init") }()
`,
		"scripts/upgrade/bad.go": `package main

import "github.com/vibeidle/morning/pkg/errors"

var errUpgradeInit = errors.ErrInternal.New("upgrade init")
`,
	})
	err := checkNoPackageLevelErrorConstructors(root)
	if err == nil {
		t.Fatal("expected package-level error constructor violations")
	}
	for _, want := range []string{
		"internal/morning/service/chat/bad.go:10:",
		"internal/morning/service/chat/bad.go:11:",
		"internal/morning/service/chat/bad.go:16:",
		"internal/morning/service/chat/bad.go:19:",
		"pkg/other/bad.go:5:",
		"pkg/other/bad.go:6:",
		"scripts/upgrade/bad.go:5:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"bad_test.go", "file_open.go", "bad.go:12:", "bad.go:13:", "bad.go:14:", "bad.go:23:"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}

func TestCheckNoAnonymousStructEmbedding(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/model/bad.go": `package model

type Base struct{ ID string }
type Child struct {
	Base
	Name string
}
`,
		"internal/morning/http/dto.go": `package http

import "io"

type Pagination struct{ Limit int }
type ItemsResp struct {
	Pagination
}
type ListQuery struct {
	Pagination
}
type helperWriter struct {
	io.ReadCloser
}
`,
		"internal/base/http/http.go": `package http

import "net/http"

type EnvelopeStatus struct{ Code int }
type Response struct {
	EnvelopeStatus
	Data any
}
type responseWrapper struct {
	http.ResponseWriter
}
`,
		"pkg/channel/http/http.go": `package channelhttp

import "io"

type EnvelopeStatus struct{ Code int }
type Response struct {
	EnvelopeStatus
	Data any
}
type bodyWrapper struct {
	io.ReadCloser
}
`,
		"internal/base/channelclient/dto.go": `package channelclient

type Counts struct{ N int }
type EstimateItem struct {
	Counts
}
`,
		"pkg/channel/model/dto.go": `package model

type Counts struct{ N int }
type EstimateItem struct {
	Counts
}
`,
		"internal/base/auth/jwt.go": `package auth

type Registered struct{}
type Claims struct{ Registered }
`,
		"internal/morning/http/dto_test.go": `package http

type TestResp struct {
	Pagination
}
`,
	})
	err := checkNoAnonymousStructEmbedding(root)
	if err == nil {
		t.Fatal("expected anonymous struct embedding violations")
	}
	for _, want := range []string{
		"internal/morning/model/bad.go:5:",
		"internal/morning/http/dto.go:7:",
		"internal/morning/http/dto.go:10:",
		"internal/base/http/http.go:7:",
		"pkg/channel/http/http.go:7:",
		"internal/base/channelclient/dto.go:5:",
		"pkg/channel/model/dto.go:5:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"helperWriter", "responseWrapper", "bodyWrapper", "jwt.go", "dto_test.go"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}

func TestCheckNoDialectInServices(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/service/workspace/bad.go": `package workspace

func query(dialect string, x any) bool {
	if dialect == "postgres" || dialect == "sqlite" {
		_ = WorkspaceDialect()
		_ = WorkspaceDDL()
		_ = Dialector
		return true
	}
	return false
}
`,
		"internal/morning/service/web/routing.go": `package web

const backend = "postgres"
`,
		"internal/morning/service/workspace/bad_test.go": `package workspace

const testDialect = "postgres"
`,
		"internal/morning/db/ok.go": `package db

const dialect = "postgres"
`,
	})
	err := checkNoDialectInServices(root)
	if err == nil {
		t.Fatal("expected SQL dialect violations in service layer")
	}
	for _, want := range []string{
		"bad.go:4:",
		`"postgres"`,
		`"sqlite"`,
		"bad.go:5:",
		"WorkspaceDialect",
		"bad.go:6:",
		"WorkspaceDDL",
		"bad.go:7:",
		"Dialector",
		"internal/morning/service/web/routing.go:3:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"bad_test.go", "db/ok.go"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}

func TestCheckPersistedModelTimeAndTags(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/db/db.go": `package db

import (
	clock "time"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func migrate(h any, dynamic any, projection any) {
	h.AutoMigrate(ctx, &model.Good{}, new(model.Bad{}), new(model.BadAutoInc), &model.BadAutoIncCanonical{}, &model.APIKey{}, &model.BadLegacyCol{}, &model.BadEmbed{}, dynamic)
	h.Write().WithContext(ctx).AutoMigrate(projection, &model.Good{})
}

func save() {
	_ = model.Good{CreatedAt: clock.Now(), UpdatedAt: sqltype.NormalizeTime(clock.Now())}
	_ = &model.Good{UpdatedAt: clock.Now().UTC()}
	_ = []model.Good{{UpdatedAt: clock.Now()}}
	_ = []*model.Good{{CreatedAt: clock.Now()}}
	_ = []model.Good{{UpdatedAt: sqltype.NormalizeTime(clock.Now())}}
}
`,
		"internal/morning/http/ai.go": `package http

import "time"

type SkillResp struct {
	UpdatedAt time.Time
}

func resp() []SkillResp {
	_ = SkillResp{UpdatedAt: time.Now()}
	return []SkillResp{{UpdatedAt: time.Now()}}
}
`,
		"internal/morning/db/db_test.go": `package db

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

func testSave() { _ = model.Good{CreatedAt: time.Now()} }
`,
		"internal/morning/model/models.go": `package model

import "time"

type EmbeddedMeta struct {
	Spec string ` + "`json:\"spec\" gorm:\"column:spec;type:text;not null\"`" + `
}

type Good struct {
	Sequence  int64        ` + "`json:\"sequence\" gorm:\"column:sequence;primaryKey;autoIncrement\"`" + `
	Name      string       ` + "`json:\"name\" gorm:\"column:name;type:text;not null\"`" + `
	Meta      EmbeddedMeta ` + "`json:\"meta\" gorm:\"embedded;embeddedPrefix:meta_\"`" + `
	CreatedAt time.Time    ` + "`json:\"createdAt\" gorm:\"column:created_at;type:time;not null\"`" + `
	UpdatedAt time.Time    ` + "`json:\"updatedAt\" gorm:\"column:updated_at;type:time;not null\"`" + `
	Transient bool         ` + "`json:\"-\" gorm:\"-\"`" + `
}

type APIKey struct {
	Key string ` + "`json:\"key\" gorm:\"column:key;type:varchar(100);uniqueIndex;not null\"`" + `
}

type BadLegacyCol struct {
	Key string ` + "`json:\"key\" gorm:\"column:replacement_key;type:varchar(100)\"`" + `
}

type BadAutoInc struct {
	ID int64 ` + "`json:\"id\" gorm:\"column:id;primaryKey;autoIncrement;type:varchar(32)\"`" + `
}

type BadAutoIncCanonical struct {
	ID int64 ` + "`json:\"id\" gorm:\"column:id;primaryKey;autoIncrement;type:text\"`" + `
}

type BadEmbed struct {
	Meta EmbeddedMeta ` + "`gorm:\"embedded;embeddedPrefix:meta_\"`" + `
}

type Bad struct {
	MissingJSON string ` + "`gorm:\"column:missing_json;type:text\"`" + `
	MissingType string ` + "`json:\"missingType\" gorm:\"column:missing_type\"`" + `
	NewVarchar  string ` + "`json:\"newVarchar\" gorm:\"column:new_varchar;type:varchar(64)\"`" + `
	MissingCol  string ` + "`json:\"missingCol\" gorm:\"type:text\"`" + `
}
`,
	})
	err := checkPersistedModelTimeAndTags(root)
	if err == nil {
		t.Fatal("expected persisted model time and tag violations")
	}
	for _, want := range []string{
		"internal/morning/db/db.go:11:",
		"dynamic",
		"internal/morning/db/db.go:12:",
		"projection",
		"internal/morning/db/db.go:16:",
		"internal/morning/db/db.go:17:",
		"internal/morning/db/db.go:18:",
		"internal/morning/db/db.go:19:",
		"internal/morning/model/models.go:23:",
		"internal/morning/model/models.go:27:",
		"internal/morning/model/models.go:31:",
		"internal/morning/model/models.go:35:",
		"internal/morning/model/models.go:39:",
		"internal/morning/model/models.go:40:",
		"internal/morning/model/models.go:41:",
		"internal/morning/model/models.go:42:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"db_test.go", "http/ai.go", "db.go:20:", "Good.Sequence", "Good.Transient", "Good.Meta", "APIKey.Key"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}

	renamedLegacyRoot := t.TempDir()
	writeArchFiles(t, renamedLegacyRoot, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/db/db.go": `package db

import "github.com/vibeidle/morning/internal/morning/model"

func migrate(h any) { h.AutoMigrate(ctx, &model.APIKey{}) }
`,
		"internal/morning/model/apikey.go": `package model

type APIKey struct {
	Key string ` + "`json:\"key\" gorm:\"column:replacement_key;type:varchar(100);uniqueIndex;not null\"`" + `
}
`,
	})
	if err := checkPersistedModelTimeAndTags(renamedLegacyRoot); err == nil || !strings.Contains(err.Error(), "internal/morning/model/apikey.go:4:") {
		t.Fatalf("expected renamed legacy column violation, got: %v", err)
	}

	alteredLegacyTypeRoot := t.TempDir()
	writeArchFiles(t, alteredLegacyTypeRoot, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/db/db.go": `package db

import "github.com/vibeidle/morning/internal/morning/model"

func migrate(h any) { h.AutoMigrate(ctx, &model.APIKey{}) }
`,
		"internal/morning/model/apikey.go": `package model

type APIKey struct {
	Key string ` + "`json:\"key\" gorm:\"column:key;type:text;uniqueIndex;not null\"`" + `
}
`,
	})
	if err := checkPersistedModelTimeAndTags(alteredLegacyTypeRoot); err == nil || !strings.Contains(err.Error(), "internal/morning/model/apikey.go:4:") {
		t.Fatalf("expected altered legacy column type violation, got: %v", err)
	}
}

func TestCheckUpgradeEnvCalls(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"scripts/upgrade/main.go": `package main

import "os"

type cfg struct{ PostgresEnv, RestoreEnv string }

func validate(c cfg) bool {
	return os.Getenv(c.PostgresEnv) == "" || os.Getenv("B17_PROBE") == ""
}
`,
		"scripts/upgrade/ok.go": `package main

import "os"

type opt struct{ cfg struct{ PostgresEnv, RestoreEnv, AdminKeyEnv string } }

func allowed(o opt) (string, string, string) {
	return os.Getenv(o.cfg.PostgresEnv), os.Getenv(o.cfg.RestoreEnv), os.Getenv(o.cfg.AdminKeyEnv)
}
`,
		"scripts/upgrade/main_test.go": `package main

import "os"

func testEnv() string { return os.Getenv("TEST_ONLY") }
`,
	})
	err := checkUpgradeEnvCalls(root)
	if err == nil {
		t.Fatal("expected unapproved upgrade os.Getenv violation")
	}
	if !strings.Contains(err.Error(), "scripts/upgrade/main.go:8:") {
		t.Fatalf("missing scripts/upgrade/main.go:8 in error:\n%v", err)
	}
	for _, unwanted := range []string{"ok.go", "main_test.go"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}

func TestCheckNoRawErrorLogField(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/service/task/log.go": `package task

func fail(log any, err error) {
	log.Error().Str("error", err.Error()).Msg("boom")
	log.Error().Str("operation", "sync").Msg("ok")
}
`,
		"scripts/upgrade/main.go": `package main

func failUpgrade(log any, err error) {
	log.Error().Str("error", err.Error()).Msg("upgrade")
}
`,
		"internal/morning/service/task/log_test.go": `package task

func testLog(log any) {
	log.Error().Str("error", "test").Msg("allowed in test")
}
`,
	})
	err := checkNoRawErrorLogField(root)
	if err == nil {
		t.Fatal("expected raw .Str(\"error\", ...) log field violation")
	}
	for _, want := range []string{
		"internal/morning/service/task/log.go:4:",
		"scripts/upgrade/main.go:4:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"log.go:5:", "log_test.go"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}

func TestCheckNoErrorTextComparison(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/service/task/bad.go": `package task

import (
	"regexp"
	"strings"
)

func bad(err error, re *regexp.Regexp) bool {
	if err.Error() == "not found" {
		return true
	}
	if strings.Contains(err.Error(), "timeout") {
		return true
	}
	if ok, _ := regexp.MatchString("busy", err.Error()); ok {
		return true
	}
	return re.MatchString(err.Error())
}
`,
		"internal/morning/service/task/ok_test.go": `package task

import "strings"

func testOnly(err error) bool {
	return err.Error() == "ok" || strings.Contains(err.Error(), "ok")
}
`,
		"pkg/database/sqlite/error_translator.go": `package sqlite

import "strings"

func classify(err error) bool {
	return strings.HasSuffix(err.Error(), ": FOREIGN KEY constraint failed (1811)")
}
`,
	})
	err := checkNoErrorTextComparison(root)
	if err == nil {
		t.Fatal("expected error text comparison violations")
	}
	for _, want := range []string{
		"internal/morning/service/task/bad.go:9:",
		"internal/morning/service/task/bad.go:12:",
		"internal/morning/service/task/bad.go:15:",
		"internal/morning/service/task/bad.go:18:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"ok_test.go", "error_translator.go"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}

func TestCheckPackageNamingAndForbiddenDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod":                         "module github.com/vibeidle/morning\n",
		"internal/bad_pkg/a.go":          "package bad_pkg\n",
		"internal/okpkg/a_test.go":       "package okpkg_test\n",
		"internal/errors/err.go":         "package errors\n",
		"internal/common/util.go":        "package common\n",
		"internal/base/errors/errors.go": "package errors\n",
	})
	err := checkPackageNamingAndForbiddenDirs(root)
	if err == nil {
		t.Fatal("expected package naming and forbidden directory violations")
	}
	for _, want := range []string{
		"internal/bad_pkg/a.go:1:",
		"internal/errors:",
		"internal/common:",
		"internal/base/errors:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "okpkg_test") {
		t.Fatalf("external _test package should be allowed:\n%v", err)
	}
}

func TestCheckPackageDocComments(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod":                  "module github.com/vibeidle/morning\n",
		"internal/good/doc.go":    "// Package good does good things.\npackage good\n",
		"internal/good/impl.go":   "package good\n",
		"internal/missing/a.go":   "package missing\n",
		"internal/wrong/doc.go":   "// Command wrong uses the wrong prefix.\npackage wrong\n",
		"internal/gen/gen_gen.go": "// Code generated by fixture. DO NOT EDIT.\npackage gen\n",
	})
	err := checkPackageDocComments(root)
	if err == nil {
		t.Fatal("expected missing package doc violations")
	}
	for _, want := range []string{
		"internal/missing/a.go:1:",
		"internal/wrong/doc.go:1:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"internal/good", "internal/gen"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}

func TestCheckDatabaseInvariants(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/model/models.go": `package model

import "gorm.io/gorm"

type Good struct {
	ID string ` + "`json:\"id\" gorm:\"column:id;type:text;primaryKey\"`" + `
	Meta EmbeddedMeta ` + "`json:\"meta\" gorm:\"embedded\"`" + `
}

func (Good) TableName() string { return "goods" }

type EmbeddedMeta struct {
	Tag string ` + "`json:\"tag\" gorm:\"column:tag;type:text\"`" + `
}

type MissingTableName struct {
	ID        string         ` + "`json:\"id\" gorm:\"column:id;type:text;primaryKey\"`" + `
	DeletedAt gorm.DeletedAt ` + "`json:\"deletedAt\" gorm:\"column:deleted_at;type:time\"`" + `
	RawJSON   []byte         ` + "`json:\"rawJSON\" gorm:\"column:raw_json;type:json\"`" + `
	Items     []string       ` + "`json:\"items\" gorm:\"column:items;serializer:json\"`" + `
}

type NonPersistedDTO struct {
	ID string ` + "`json:\"id\" gorm:\"column:id;type:text\"`" + `
}
`,
		"internal/morning/db/store.go": `package db

import (
	"context"

	"github.com/vibeidle/morning/internal/morning/model"
	"gorm.io/gorm"
)

type Store struct{ handle any; write any; read any }

func (s *Store) Migrate(ctx context.Context) error {
	return s.handle.AutoMigrate(ctx, &model.Good{}, &model.MissingTableName{})
}

func (s *Store) BadUpdates(ctx context.Context) error {
	row := model.Good{ID: "1"}
	fields := map[string]any{"id": "1"}
	_ = s.handle.Write().WithContext(ctx).Model(&model.Good{}).Updates(&model.Good{ID: "1"})
	_ = s.handle.Write().WithContext(ctx).Model(&model.Good{}).Updates(&row)
	_ = s.handle.Write().WithContext(ctx).Model(&model.Good{}).Select("id").Updates(&model.Good{ID: "1"})
	_ = s.handle.Write().WithContext(ctx).Model(&model.Good{}).Select("id").Updates(&row)
	_ = s.handle.Write().WithContext(ctx).Model(&model.Good{}).Updates(map[string]any{"id": "1"})
	_ = s.handle.Write().WithContext(ctx).Model(&model.Good{}).Updates(fields)
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_ = s.handle.Write().WithContext(ctx).First(&model.Good{})
		_ = s.handle.Read().WithContext(ctx).First(&model.Good{})
		_ = s.write
		_ = s.read
		return tx.First(&model.Good{}).Error
	})
}
`,
	})
	err := checkDatabaseInvariants(root)
	if err == nil {
		t.Fatal("expected database invariant violations")
	}
	for _, want := range []string{
		"MissingTableName.DeletedAt soft-delete field is forbidden",
		"MissingTableName uses forbidden soft-delete type",
		"MissingTableName must use sqltype.JSON instead of []byte for type:json",
		"MissingTableName must not use gorm serializer tag",
		"AutoMigrate model internal/morning/model.MissingTableName must declare an explicit TableName() string method",
		"non-persisted struct NonPersistedDTO must not declare gorm tags",
		"internal/morning/db/store.go:19: .Updates() with struct argument requires explicit .Select(...) or map[string]any",
		"internal/morning/db/store.go:20: .Updates() with struct argument requires explicit .Select(...) or map[string]any",
		"internal/morning/db/store.go:26: do not call root DB handle s.handle.Write() inside Transaction closure",
		"internal/morning/db/store.go:27: do not call root DB handle s.handle.Read() inside Transaction closure",
		"internal/morning/db/store.go:28: do not reference root DB handle s.write inside Transaction closure",
		"internal/morning/db/store.go:29: do not reference root DB handle s.read inside Transaction closure",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"EmbeddedMeta", "store.go:21:", "store.go:22:", "store.go:23:", "store.go:24:", "Good must declare"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %q in:\n%v", unwanted, err)
		}
	}
}

func TestCheckConfInvariants(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/conf/conf.go": `package conf

import (
	"os"
	"time"
)

type Bad struct {
	Timeout time.Duration
	Retry   *time.Duration
	GoodSec int
}

func write() {
	_ = os.WriteFile("a", nil, 0644)
	_ = os.MkdirAll("b", 0755)
}
`,
		"pkg/confm/loader.go": `package confm

import "os"

func EnsureDir(dir string) error {
	return os.MkdirAll(dir, 0o755)
}

func LoadBad() {
	_, _ = os.Create("bad")
}
`,
	})
	err := checkConfInvariants(root)
	if err == nil {
		t.Fatal("expected conf invariant violations")
	}
	for _, want := range []string{
		"internal/morning/conf/conf.go:9:",
		"internal/morning/conf/conf.go:10:",
		"internal/morning/conf/conf.go:15:",
		"internal/morning/conf/conf.go:16:",
		"pkg/confm/loader.go:10:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "pkg/confm/loader.go:6:") {
		t.Fatalf("EnsureDir os.MkdirAll should be allowlisted:\n%v", err)
	}
}

func TestCheckSharedIDContract(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/base/model/id.go": `package model

type GoodID string

func (GoodID) Validate() error { return nil }

type BadID string
`,
		"pkg/id/id.go": `package id

type Prefix string

const (
	alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	ChannelPrefix Prefix = "ch"
	RawPrefix = "file"
)
`,
	})
	err := checkSharedIDContract(root)
	if err == nil {
		t.Fatal("expected shared ID contract violations")
	}
	for _, want := range []string{
		"internal/base/model/id.go:7: shared ID type BadID must implement Validate() error",
		"pkg/id/id.go:7: pkg/id must not declare business prefix constant ChannelPrefix",
		"pkg/id/id.go:8: pkg/id must not declare business prefix constant RawPrefix",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"GoodID", "alphabet"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %q in:\n%v", unwanted, err)
		}
	}
}

func TestCheckBash32Compat(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"scripts/ok.sh": "#!/usr/bin/env bash\n# declare -A in comment is fine\necho ok\n",
		"scripts/bad.sh": "#!/usr/bin/env bash\n" +
			"declare -A assoc\n" +
			"mapfile -t lines < /dev/null\n" +
			"readarray -t other < /dev/null\n" +
			"echo hi |& cat\n" +
			"echo hi &>> /dev/null\n" +
			"echo \"${x,,}\"\n",
	})
	err := checkBash32Compat(root)
	if err == nil {
		t.Fatal("expected Bash 3.2 compatibility violations")
	}
	for _, want := range []string{
		"scripts/bad.sh:2:",
		"scripts/bad.sh:3:",
		"scripts/bad.sh:4:",
		"scripts/bad.sh:5:",
		"scripts/bad.sh:6:",
		"scripts/bad.sh:7:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "scripts/ok.sh") {
		t.Fatalf("scripts/ok.sh should pass:\n%v", err)
	}
}

func TestCheckNoLockingDialectBranch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"go.mod": "module github.com/vibeidle/morning\n",
		"internal/morning/db/bad.go": `package db

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/pkg/database"
)

func badSingleBranch(h *database.Handle, tx *gorm.DB, id string) error {
	q := tx.Where("id = ?", id)
	if h.Backend() == database.PostgreSQL {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}

func badNegatedSQLite(h *database.Handle, tx *gorm.DB, id string) error {
	q := tx.Where("id = ?", id)
	if h.Backend() != database.SQLite {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}

func badBoolVar(h *database.Handle, tx *gorm.DB, id string) error {
	isPG := h.Backend() == database.PostgreSQL
	q := tx.Where("id = ?", id)
	if isPG {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}

func badIfElse(h *database.Handle, tx *gorm.DB, id string) error {
	var err error
	if h.Backend() == database.PostgreSQL {
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&struct{}{}, "id = ?", id).Error
	} else {
		err = tx.First(&struct{}{}, "id = ?", id).Error
	}
	return err
}

func badSwitch(h *database.Handle, tx *gorm.DB, id string) error {
	q := tx.Where("id = ?", id)
	switch h.Backend() {
	case database.PostgreSQL:
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}

func badSameFileHelperCaller(h *database.Handle, id string) error {
	lockForUpdate := h.Backend() == database.PostgreSQL
	return h.Write().Transaction(func(tx *gorm.DB) error {
		return deleteKVTx(tx, lockForUpdate, "scope", id)
	})
}

func deleteKVTx(tx *gorm.DB, lockForUpdate bool, scope, id string) error {
	q := tx.Where("scope = ? AND id = ?", scope, id)
	if lockForUpdate {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}

func badCrossFileCaller(h *database.Handle, tx *gorm.DB, id string) error {
	isPG := h.Backend() == database.PostgreSQL
	if err := crossFileLockHelper(tx, false, isPG, id); err != nil {
		return err
	}
	if err := crossFileBackendSwitchHelper(tx, h.Backend(), id); err != nil {
		return err
	}
	return crossFileHopOne(tx, h.Backend() != database.SQLite, id)
}

func okUnrelatedBoolCaller(tx *gorm.DB, force bool, id string) error {
	return okHelperWithUnrelatedBool(tx, force, id)
}
`,
		"internal/morning/db/cross_helper.go": `package db

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func crossFileLockHelper(tx *gorm.DB, dryRun, isPG bool, id string) error {
	_ = dryRun
	q := tx.Where("id = ?", id)
	if isPG {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}

func crossFileHopOne(tx *gorm.DB, useLock bool, id string) error {
	return crossFileHopTwo(tx, useLock, id)
}

func crossFileHopTwo(tx *gorm.DB, useLock bool, id string) error {
	q := tx.Where("id = ?", id)
	if useLock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}

func okHelperWithUnrelatedBool(tx *gorm.DB, force bool, id string) error {
	q := tx.Where("id = ?", id)
	if force {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}
`,
		"internal/morning/db/cross_backend.go": `package db

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/pkg/database"
)

func crossFileBackendSwitchHelper(tx *gorm.DB, backend database.Backend, id string) error {
	q := tx.Where("id = ?", id)
	switch backend {
	case database.PostgreSQL:
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return q.First(&struct{}{}).Error
}
`,
		"internal/morning/db/ok.go": `package db

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/pkg/database"
)

func okUnconditionalLock(tx *gorm.DB, id string) error {
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&struct{}{}, "id = ?", id).Error
}

func okDistinctAlgorithm(h *database.Handle, id string) error {
	if h.Backend() == database.PostgreSQL {
		var row struct{}
		err := h.Write().Transaction(func(tx *gorm.DB) error {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", id).Error; err != nil {
				return err
			}
			var count int64
			if err := tx.Table("items").Count(&count).Error; err != nil {
				return err
			}
			return tx.Exec("UPDATE items SET state = ? WHERE id = ?", "claimed", id).Error
		})
		if err != nil {
			return err
		}
		return nil
	}
	return h.Write().Exec("UPDATE items SET state = ? WHERE id = ? RETURNING *", "claimed", id).Error
}

func okDialectSQL(h *database.Handle, q *gorm.DB) *gorm.DB {
	if h.Backend() == database.PostgreSQL {
		return q.Where("strpos(name, ?) > 0", "a")
	}
	return q.Where("instr(name, ?) > 0", "a")
}
`,
		"internal/morning/db/bad_test.go": `package db

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/pkg/database"
)

func testAllowed(h *database.Handle, tx *gorm.DB) *gorm.DB {
	if h.Backend() == database.PostgreSQL {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return tx
}
`,
	})
	err := checkNoLockingDialectBranch(root)
	if err == nil {
		t.Fatal("expected locking dialect branch violations")
	}
	for _, want := range []string{
		"internal/morning/db/bad.go:12:",
		"internal/morning/db/bad.go:20:",
		"internal/morning/db/bad.go:29:",
		"internal/morning/db/bad.go:37:",
		"internal/morning/db/bad.go:48:",
		"internal/morning/db/bad.go:63:",
		"internal/morning/db/cross_helper.go:11:",
		"internal/morning/db/cross_helper.go:23:",
		"internal/morning/db/cross_backend.go:13:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"ok.go", "bad_test.go", "cross_helper.go:31:"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation for %s in:\n%v", unwanted, err)
		}
	}
}
