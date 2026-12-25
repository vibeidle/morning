// Package lexical owns the pinned host analyzer shared by workspace and catalog search.
package lexical

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/go-ego/gse"

	"github.com/vibeidle/morning/pkg/errors"
)

// Version changes with analyzer rules, the dependency or dictionary, invalidating persisted indexes.
const Version = "gse-v1.3.1/s_1-2b3063ec552327520bee3c0c5819d6e131ab3db50a60b94641ec90f611c24bcd/v1"

//go:embed data/s_1.txt.gz
var dictionary []byte

type analyzerFunctions struct{ cut, search func(string) []string }

// Keep the third-party type out of generic reflection metadata, which otherwise retains every embedded dictionary.
// The analyzer cuts between ASCII words to bound HMM suffix scans without changing dictionary or HMM tokens.
var analyzer = sync.OnceValues(func() (analyzerFunctions, error) {
	r, err := gzip.NewReader(bytes.NewReader(dictionary))
	if err != nil {
		return analyzerFunctions{}, err
	}
	raw, err := io.ReadAll(r)
	closeErr := r.Close()
	if err != nil {
		return analyzerFunctions{}, err
	}
	if closeErr != nil {
		return analyzerFunctions{}, closeErr
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != "2b3063ec552327520bee3c0c5819d6e131ab3db50a60b94641ec90f611c24bcd" {
		return analyzerFunctions{}, fmt.Errorf("lexical dictionary checksum mismatch")
	}
	s := &gse.Segmenter{SkipLog: true}
	if err := s.LoadDictStr(string(raw)); err != nil {
		return analyzerFunctions{}, err
	}
	cut := func(text string) []string {
		words := []string{}
		for {
			boundary := asciiSpace.FindStringIndex(text)
			if boundary == nil {
				return append(words, s.Cut(text, true)...)
			}
			end := boundary[1] - 1
			words = append(words, s.Cut(text[:end], true)...)
			text = text[end:]
		}
	}
	return analyzerFunctions{cut: cut, search: func(text string) []string { return s.CutSearch(text, true) }}, nil
})

// Initialize loads and verifies the shared analyzer before serving searches.
// Repeated calls reuse the same analyzer and return the same initialization error.
func Initialize() error {
	_, err := analyzer()
	return err
}

// Encode preserves token identity and bounds lexemes independently of backend tokenizers.
func Encode(token string) string { return fmt.Sprintf("x%x", sha256.Sum256([]byte(token))) }

func word(token string) bool {
	return strings.ContainsFunc(token, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) })
}

// Query analyzes plain text in precise mode. Backend query syntax is never accepted.
func Query(text string) ([]string, error) {
	if len(text) > 4096 || !utf8.ValidString(text) {
		return nil, errors.ErrInvalidArgument.New("Search text must be UTF-8 and at most 4096 bytes")
	}
	s, err := analyzer()
	if err != nil {
		return nil, err
	}
	terms := []string{}
	for _, token := range precise(s.cut, strings.ToLower(text)) {
		if word(token) && !slices.Contains(terms, token) {
			terms = append(terms, token)
		}
	}
	if len(terms) == 0 || len(terms) > 32 {
		return nil, errors.ErrInvalidArgument.New("Search requires 1..32 lexical terms")
	}
	return terms, nil
}

// Fragment keeps original text alongside at most 512 encoded tokens.
type Fragment struct{ Text, Tokens string }

var asciiSpace = regexp.MustCompile(`[A-Za-z0-9] +[A-Za-z0-9]`)

var longIdentifier = regexp.MustCompile(`[A-Za-z0-9]{513,}`)

// Apply the same long-word rule before gse on both document and query paths.
func precise(cut func(string) []string, text string) []string {
	words := []string{}
	for {
		loc := longIdentifier.FindStringIndex(text)
		if loc == nil {
			return append(words, cut(text)...)
		}
		words = append(words, cut(text[:loc[0]])...)
		words = append(words, text[loc[0]:loc[1]])
		text = text[loc[1]:]
	}
}

// Fragments groups precise words without splitting a word, expanding dictionary subwords in search mode.
// Unbroken prose overlaps at block edges so boundary words stay searchable; long identifiers remain exact tokens instead of expanding without bound.
func Fragments(text string) ([]Fragment, error) {
	if !word(text) {
		return []Fragment{{Text: text}}, nil
	}
	if loc := longIdentifier.FindStringIndex(text); loc != nil {
		before, err := Fragments(text[:loc[0]])
		if err != nil {
			return nil, err
		}
		after, err := Fragments(text[loc[1]:])
		if err != nil {
			return nil, err
		}
		return append(append(before, Fragment{Text: text[loc[0]:loc[1]], Tokens: Encode(strings.ToLower(text[loc[0]:loc[1]]))}), after...), nil
	}
	if len(text) > 8192 {
		parts := []Fragment{}
		for len(text) > 8192 {
			end := 8192
			for !utf8.RuneStart(text[end]) {
				end--
			}
			split := strings.LastIndexFunc(text[:end], unicode.IsSpace)
			advance := end
			if split >= 4096 {
				_, n := utf8.DecodeRuneInString(text[split:])
				end = split + n
				advance = end
			} else {
				advance = end - 1536
				for !utf8.RuneStart(text[advance]) {
					advance--
				}
			}
			chunk, err := Fragments(text[:end])
			if err != nil {
				return nil, err
			}
			parts = append(parts, chunk...)
			text = text[advance:]
		}
		tail, err := Fragments(text)
		return append(parts, tail...), err
	}
	s, err := analyzer()
	if err != nil {
		return nil, err
	}
	parts := []Fragment{}
	start, end := 0, 0
	tokens := []string{}
	flush := func() {
		if end > start {
			parts = append(parts, Fragment{Text: text[start:end], Tokens: strings.Join(tokens, " ")})
		}
		start = end
		tokens = nil
	}
	for _, token := range s.cut(strings.ToLower(text)) {
		expanded := []string{token}
		if len(token) <= 256 {
			expanded = s.search(token)
		}
		encoded := []string{}
		for _, term := range expanded {
			if word(term) {
				encoded = append(encoded, Encode(term))
			}
		}
		if len(tokens)+len(encoded) > 512 {
			flush()
		}
		for range token {
			_, size := utf8.DecodeRuneInString(text[end:])
			end += size
		}
		tokens = append(tokens, encoded...)
		if end-start >= 8192 {
			flush()
		}
	}
	flush()
	return parts, nil
}
