package model

import (
	"strings"
	"testing"
)

func TestQuestionLimitsAndIDs(t *testing.T) {
	t.Parallel()
	input := QuestionInput{Questions: []Question{{ID: "q", Header: "选择", Question: "Which?", Type: "single", Options: []QuestionOption{{ID: "a", Label: "same"}, {ID: "b", Label: "same"}}}}}
	if err := input.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{strings.Repeat("甲", 4000), "甲\n\"乙\"\\"} {
		got, err := input.ValidateAnswers([]QuestionAnswer{{QuestionID: "q", OptionIDs: []string{"b"}, Text: text}})
		if err != nil || got[0].Text != text || got[0].OptionIDs[0] != "b" {
			t.Fatal(got, err)
		}
	}
	for _, answer := range []QuestionAnswer{{QuestionID: "q", OptionIDs: []string{"same"}}, {QuestionID: "q", OptionIDs: []string{"a", "b"}}, {QuestionID: "q", Text: strings.Repeat("x", 4001)}, {QuestionID: "unknown", Text: "x"}} {
		if _, err := input.ValidateAnswers([]QuestionAnswer{answer}); err == nil {
			t.Fatalf("invalid answer accepted: %+v", answer)
		}
	}
	input.Questions[0].Header = strings.Repeat("甲", 13)
	if input.Validate() == nil {
		t.Fatal("oversized header accepted")
	}
	input = QuestionInput{Questions: []Question{{ID: "a", Header: "A", Question: "A", Type: "text"}, {ID: "b", Header: "B", Question: "B", Type: "text"}, {ID: "c", Header: "C", Question: "C", Type: "text"}}}
	var answers []QuestionAnswer
	for _, q := range input.Questions {
		answers = append(answers, QuestionAnswer{QuestionID: q.ID, Text: strings.Repeat("甲", 4000)})
	}
	if _, err := input.ValidateAnswers(answers); err == nil {
		t.Fatal("submission exceeding 32 KiB accepted")
	}
}

func TestSecretQuestionRules(t *testing.T) {
	target := &QuestionTarget{Kind: QuestionTargetProviderKey, ProviderID: "p1"}
	secret := Question{ID: "key", Header: "Key", Question: "Paste the key", Type: "secret", Target: target}
	if err := (QuestionInput{Questions: []Question{secret}}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]Question{
		"missing target":   {ID: "key", Header: "Key", Question: "Paste", Type: "secret"},
		"unknown target":   {ID: "key", Header: "Key", Question: "Paste", Type: "secret", Target: &QuestionTarget{Kind: "file", ProviderID: "p1"}},
		"secret options":   {ID: "key", Header: "Key", Question: "Paste", Type: "secret", Target: target, Options: []QuestionOption{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}},
		"text with target": {ID: "key", Header: "Key", Question: "Paste", Type: "text", Target: target},
	} {
		if err := (QuestionInput{Questions: []Question{q}}).Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	in := QuestionInput{Questions: []Question{secret}}
	for name, a := range map[string]QuestionAnswer{
		"empty":         {QuestionID: "key"},
		"options":       {QuestionID: "key", OptionIDs: []string{"a"}, Text: "x"},
		"forged stored": {QuestionID: "key", Text: "x", Secret: QuestionSecretStored},
	} {
		if _, err := in.ValidateAnswers([]QuestionAnswer{a}); err == nil {
			t.Errorf("%s answer accepted", name)
		}
	}
}
