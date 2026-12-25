package lexical

import (
	"slices"
	"strings"
	"testing"
)

func TestLexicalMatchAndFragments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text, query string
		match       bool
	}{
		{"南京市长江大桥 API", "南京 API", true},
		{strings.Repeat("Monday", 100), strings.Repeat("Monday", 100), true},
		{strings.Repeat("ab-", 200) + " API", "API", true},
		{"C++ API", "C++", true}, {"C# API", "C++", false},
		{"a OR b", `a" OR b*`, true}, {"a b", `a" OR b*`, false},
	} {
		terms, err := Query(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		parts, err := Fragments(tc.text)
		if err != nil {
			t.Fatal(err)
		}
		all := " "
		for _, p := range parts {
			all += p.Tokens + " "
		}
		got := true
		for _, term := range terms {
			got = got && strings.Contains(all, " "+Encode(term)+" ")
		}
		if got != tc.match {
			t.Errorf("%q query %q: %v", tc.text, tc.query, got)
		}
	}
	if _, err := Query("!?。***"); err == nil {
		t.Fatal("punctuation accepted")
	}
	text := "南京 " + strings.Repeat("fictional content ", 1000) + "API"
	parts, err := Fragments(text)
	if err != nil || len(parts) < 2 {
		t.Fatalf("fragments: %d %v", len(parts), err)
	}
	var restored strings.Builder
	for _, part := range parts {
		restored.WriteString(part.Text)
		if len(strings.Fields(part.Tokens)) > 512 {
			t.Fatal("fragment token budget exceeded")
		}
	}
	if restored.String() != text {
		t.Fatal("fragment text changed")
	}
	terms, err := Query("南京 南京 API")
	if err != nil || !slices.Equal(terms, []string{"南京", "api"}) {
		t.Fatalf("terms %v: %v", terms, err)
	}
}

func TestLexicalASCIISpaceBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"one  two", []string{"one", "two"}},
		{"南京 API next", []string{"南京", "api", "next"}},
		{"C++ API C#", []string{"c++", "api", "c#"}},
		{"ß  api next", []string{"ß  ", "api", "next"}},
		{"a  ß  b next", []string{"a", "  ß  ", "b", "next"}},
	} {
		got, err := Query(tc.text)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("%q: got %q, want %q: %v", tc.text, got, tc.want, err)
		}
		parts, err := Fragments(tc.text)
		if err != nil || len(parts) != 1 || parts[0].Text != tc.text {
			t.Fatalf("original text %q: %+v %v", tc.text, parts, err)
		}
		for _, term := range tc.want {
			if !strings.Contains(" "+parts[0].Tokens+" ", " "+Encode(term)+" ") {
				t.Fatalf("%q: fragment lost term %q", tc.text, term)
			}
		}
	}
}
