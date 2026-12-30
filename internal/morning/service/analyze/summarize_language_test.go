package analyze_test

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
)

func TestSummarizePromptFollowsAppLanguage(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		language    string
		wantContain []string
		wantAbsent  []string
	}{
		{
			name:     "zh_hans_locale",
			language: "zh-Hans",
			wantContain: []string{
				"- Output language: Simplified Chinese (简体中文) (Morning app language; use this for ALL new table names, column names, prompt outputs, and the final Markdown report unless Extra focus explicitly requests another language)",
			},
		},
		{
			name:     "zh_cn_accept_language_list",
			language: "zh-CN,zh;q=0.9,en;q=0.8",
			wantContain: []string{
				"- Output language: Simplified Chinese (简体中文) (Morning app language;",
			},
		},
		{
			name:     "zh_hant_locale",
			language: "zh-TW",
			wantContain: []string{
				"- Output language: Traditional Chinese (繁體中文) (Morning app language;",
			},
		},
		{
			name:     "en_locale",
			language: "en",
			wantContain: []string{
				"- Output language: English (Morning app language;",
			},
		},
		{
			name:     "other_bcp47_tag",
			language: "ja-JP",
			wantContain: []string{
				"- Output language: ja-JP (Morning app language;",
			},
		},
		{
			name:     "empty_falls_back_to_user_request_or_chat",
			language: "",
			wantContain: []string{
				"- Output language:",
				"ignore this English wrapper prompt",
			},
			wantAbsent: []string{
				"Morning app language",
			},
		},
		{
			name:     "wildcard_ignored_as_unspecified",
			language: "*",
			wantContain: []string{
				"- Output language:",
				"ignore this English wrapper prompt",
			},
			wantAbsent: []string{
				"Morning app language",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chID := base.NewChannelID()
			stubCh := &stubChannels{
				ch:   model.Channel{ID: chID, Name: "WeChat"},
				sess: model.Session{ID: "grp_lang", ChannelID: chID, Name: "Tea Club", GroupID: "grp_lang"},
			}
			var admitted model.RunAssignment
			adm := &v061CaptureAdmissions{onAdmit: func(a model.RunAssignment) { admitted = a }}
			svc := analyze.New(stubCh, nil, nil, nil, adm, nil)

			if _, err := svc.Summarize(t.Context(), auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI}, analyze.SummarizeInput{
				ChannelID: chID,
				SessionID: "grp_lang",
				Language:  tc.language,
			}); err != nil {
				t.Fatalf("Summarize: %v", err)
			}
			cfg, err := admitted.Config.Decode[model.RunConfig]()
			if err != nil {
				t.Fatalf("decode RunConfig: %v", err)
			}
			if cfg.Action == nil {
				t.Fatalf("missing Action in RunConfig")
			}
			prompt := cfg.Action.Prompt
			for _, want := range tc.wantContain {
				if !strings.Contains(prompt, want) {
					t.Fatalf("prompt missing %q:\n%s", want, prompt)
				}
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(prompt, absent) {
					t.Fatalf("prompt must not contain %q:\n%s", absent, prompt)
				}
			}
		})
	}
}
