package id_test

import (
	"fmt"

	"github.com/vibeidle/morning/pkg/id"
)

func ExampleNewTypeID() {
	raw := id.NewTypeID("message")
	fmt.Println(id.HasPrefix(raw, "message"), id.ValidTypeID(raw, "message"))
	fmt.Println(len(raw))
	// Output:
	// true true
	// 34
}
func ExampleParseStrict() {
	prefix, suffix, err := id.ParseStrict("item_OOOOOOOOOOOOO", "item", id.Short)
	fmt.Println(prefix, suffix, err)
	fmt.Println(id.ValidShort("item_OOOOOOOOOOOOO", "item"))
	// Output:
	// item OOOOOOOOOOOOO <nil>
	// false
}
