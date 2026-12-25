package database_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ExampleOpen leaves directory, backend and model selection to application assembly.
// Business methods reuse its Handle and use resource IDs from the application's ID package.
func ExampleOpen() {
	dir, err := os.MkdirTemp("", "database-example-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	ctx := context.Background()
	config := database.DefaultConfig(database.SQLite)
	config.SQLite.Path = filepath.Join(dir, "example.db")
	h, err := database.Open(ctx, config, zerolog.Nop())
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := h.Close(); err != nil {
			panic(err)
		}
	}()

	type preference struct {
		ID    string       `gorm:"primaryKey;not null"`
		Value sqltype.JSON `gorm:"not null"` // sqltype determines physical types without serializer/type tags.
	}
	if err := h.AutoMigrate(ctx, &preference{}); err != nil {
		panic(err)
	}
	value, err := sqltype.EncodeJSON(map[string]bool{"enabled": true})
	if err != nil {
		panic(err)
	}
	if err := h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return gorm.G[preference](tx).Create(ctx, &preference{ID: "example", Value: value})
	}); err != nil {
		panic(err)
	}
	got, err := gorm.G[preference](h.Read()).Where("id = ?", "example").First(ctx)
	if err != nil {
		panic(err)
	}
	decoded, err := got.Value.Decode[map[string]bool]()
	if err != nil {
		panic(err)
	}
	if !decoded["enabled"] {
		panic("stored preference is disabled")
	}
	fmt.Println(decoded["enabled"])
}

func TestExampleOpen(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test: database")
	}
	ExampleOpen()
}
