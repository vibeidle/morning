package pinyin

import (
	"strings"
	"testing"
)

func TestTokensGolden(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		input        string
		wantFull     []string
		wantInitials []string
	}{
		{
			name:         "standard chinese name",
			input:        "林疏影",
			wantFull:     []string{"linshuying"},
			wantInitials: []string{"lsy"},
		},
		{
			name:         "mixed chinese english and punctuation",
			input:        "林疏影 / Evelyn Lin",
			wantFull:     []string{"linshuyingevelynlin"},
			wantInitials: []string{"lsyel"},
		},
		{
			name:         "emoji and digits",
			input:        "🚀 增长讨论群 2026",
			wantFull:     []string{"zengzhangtaolunqun2026", "zengchangtaolunqun2026"},
			wantInitials: []string{"zztlq2", "zctlq2"},
		},
		{
			name:         "polyphone zeng",
			input:        "曾志强",
			wantFull:     []string{"zengzhiqiang", "cengzhiqiang"},
			wantInitials: []string{"zzq", "czq"},
		},
		{
			name:         "polyphone shan",
			input:        "单于",
			wantFull:     []string{"shanyu", "danyu"},
			wantInitials: []string{"sy", "dy"},
		},
		{
			name:         "polyphone xie",
			input:        "解晓东",
			wantFull:     []string{"xiexiaodong", "jiexiaodong"},
			wantInitials: []string{"xxd", "jxd"},
		},
		{
			name:         "polyphone qiu",
			input:        "仇明",
			wantFull:     []string{"qiuming", "chouming"},
			wantInitials: []string{"qm", "cm"},
		},
		{
			name:         "polyphone yue",
			input:        "乐天",
			wantFull:     []string{"yuetian", "letian"},
			wantInitials: []string{"yt", "lt"},
		},
		{
			name:         "polyphone chong",
			input:        "重庆研发群",
			wantFull:     []string{"chongqingyanfaqun", "zhongqingyanfaqun"},
			wantInitials: []string{"cqyfq", "zqyfq"},
		},
		{
			name:         "pure ascii",
			input:        "Alice-Wang_01",
			wantFull:     []string{"alicewang01"},
			wantInitials: []string{"aw0"},
		},
		{
			name:         "empty and punctuation only",
			input:        "   🚀 / --- ",
			wantFull:     nil,
			wantInitials: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Tokens(tc.input, 64)
			for _, want := range tc.wantFull {
				if !strings.Contains("\n"+got.Full+"\n", "\n"+want+"\n") {
					t.Fatalf("Tokens(%q).Full = %q, want line %q", tc.input, got.Full, want)
				}
			}
			for _, want := range tc.wantInitials {
				if !strings.Contains("\n"+got.Initials+"\n", "\n"+want+"\n") {
					t.Fatalf("Tokens(%q).Initials = %q, want line %q", tc.input, got.Initials, want)
				}
			}
			if len(tc.wantFull) == 0 && (got.Full != "" || got.Initials != "") {
				t.Fatalf("Tokens(%q) = %+v, want empty", tc.input, got)
			}
		})
	}
}

func TestMatchProvenancePriorityAndPolyphones(t *testing.T) {
	t.Parallel()
	fields := []NamedField{
		{Name: "displayName", Value: "林疏影 / Evelyn Lin", Key: Tokens("林疏影 / Evelyn Lin", 64)},
		{Name: "remark", Value: "曾总-华东区", Key: Tokens("曾总-华东区", 64)},
		{Name: "company", Value: "星海数据", Key: Tokens("星海数据", 64)},
	}

	tests := []struct {
		query     string
		wantOK    bool
		wantField string
		wantKind  string
	}{
		{query: "lsy", wantOK: true, wantField: "displayName", wantKind: MatchKindInitials},
		{query: "linshuying", wantOK: true, wantField: "displayName", wantKind: MatchKindPinyin},
		{query: "Evelyn", wantOK: true, wantField: "displayName", wantKind: MatchKindSubstring},
		{query: "zengzong", wantOK: true, wantField: "remark", wantKind: MatchKindPinyin},
		{query: "cengzong", wantOK: true, wantField: "remark", wantKind: MatchKindPinyin},
		{query: "xhsj", wantOK: true, wantField: "company", wantKind: MatchKindInitials},
		{query: "星海数据", wantOK: true, wantField: "company", wantKind: MatchKindExact},
		{query: "林疏", wantOK: true, wantField: "displayName", wantKind: MatchKindPrefix},
		{query: "不存在的词", wantOK: false},
	}

	for _, tc := range tests {
		got, ok := MatchProvenance(fields, tc.query)
		if ok != tc.wantOK {
			t.Fatalf("MatchProvenance(%q) ok=%v, want %v (got=%+v)", tc.query, ok, tc.wantOK, got)
		}
		if !ok {
			continue
		}
		if got.Field != tc.wantField || got.Kind != tc.wantKind {
			t.Fatalf("MatchProvenance(%q) = %+v, want field=%q kind=%q", tc.query, got, tc.wantField, tc.wantKind)
		}
	}
}

func TestTruncateRunesAndVariantBound(t *testing.T) {
	t.Parallel()
	longPoly := "曾单解仇乐重区查缪长朝贾盖柏盛"
	got := Tokens(longPoly, 6)
	if lines := strings.Split(got.Full, "\n"); len(lines) > maxVariants {
		t.Fatalf("variant count = %d, exceeds bound %d", len(lines), maxVariants)
	}
	if TruncateRunes("你好世界", 2) != "你好" {
		t.Fatalf("TruncateRunes failed")
	}
}
