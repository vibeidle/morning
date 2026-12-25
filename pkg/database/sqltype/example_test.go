package sqltype_test

import (
	"fmt"

	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func ExampleJSON() {
	// The zero value and three valid JSON contents each have distinct semantics.
	var missing sqltype.JSON
	jsonNull, err := sqltype.EncodeJSON(nil)
	if err != nil {
		panic(err)
	}
	object, err := sqltype.EncodeJSON(map[string]string{})
	if err != nil {
		panic(err)
	}
	list, err := sqltype.EncodeJSON([]string{})
	if err != nil {
		panic(err)
	}
	for _, value := range []sqltype.JSON{missing, jsonNull, object, list} {
		stored, err := value.Value()
		if err != nil {
			panic(err)
		}
		fmt.Printf("SQL NULL=%t value=%v\n", value.IsSQLNull(), stored)
	}
	// Output:
	// SQL NULL=true value=<nil>
	// SQL NULL=false value=null
	// SQL NULL=false value={}
	// SQL NULL=false value=[]
}

func ExampleEncodeJSON() {
	// Domains define fixed structures. Convert only at persistence boundaries instead of writing Scan/Value for every list.
	type usage struct {
		Model  string `json:"model"`
		Tokens int64  `json:"tokens"`
	}
	stored, err := sqltype.EncodeJSON([]usage{{Model: "example", Tokens: 1200}})
	if err != nil {
		panic(err)
	}
	values, err := stored.Decode[[]usage]()
	if err != nil {
		panic(err)
	}
	fmt.Println(values[0].Model, values[0].Tokens)
	// Output: example 1200
}

// ExampleJSON_Scan overwrites the driver's scan buffer to check that the stored value owns its bytes.
func ExampleJSON_Scan() {
	var value sqltype.JSON
	buffer := []byte(`{"enabled":true}`)
	if err := value.Scan(buffer); err != nil {
		panic(err)
	}
	buffer[0] = '['
	fmt.Println(string(value.Bytes()))
	if err := value.Scan(nil); err != nil {
		panic(err)
	}
	fmt.Println(value.IsSQLNull())
	err := value.Scan(123)
	fmt.Println(err != nil, value.IsSQLNull())
	// Output:
	// {"enabled":true}
	// true
	// true true
}
