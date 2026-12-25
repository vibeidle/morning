package model

import (
	"slices"
	"testing"
)

func TestExtractSearchGramsAndSQLRoundTrip(t *testing.T) {
	t.Parallel()

	if got := ExtractSearchGrams(""); got != nil {
		t.Fatalf("empty input = %v, want nil", got)
	}
	if got := ExtractSearchGrams("周"); got != nil {
		t.Fatalf("single rune = %v, want nil", got)
	}

	gotCN := ExtractSearchGrams("本周群聊周报汇总 周报")
	for _, want := range []string{"本周", "周群", "群聊", "聊周", "周报", "报汇", "汇总"} {
		if !slices.Contains(gotCN, want) {
			t.Fatalf("Chinese bigrams missing %q in %v", want, gotCN)
		}
	}
	count := 0
	for _, g := range gotCN {
		if g == "周报" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected deduplicated bigram 周报 count=1, got %d", count)
	}

	special := ExtractSearchGrams(`A"B\C,D{E}F%G_H`)
	val, err := special.Value()
	if err != nil {
		t.Fatalf("Value() err = %v", err)
	}
	var scanned SearchGrams
	if err := scanned.Scan(val); err != nil {
		t.Fatalf("Scan(%q) err = %v", val, err)
	}
	if !slices.Equal(scanned, special) {
		t.Fatalf("round-trip mismatch:\n got: %#v\nwant: %#v", scanned, special)
	}

	for _, raw := range []any{nil, "", "{}", []byte("{}")} {
		var dst SearchGrams
		if err := dst.Scan(raw); err != nil || dst != nil {
			t.Fatalf("Scan(%#v) = (%#v, %v), want (nil, nil)", raw, dst, err)
		}
	}
}
