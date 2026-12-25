package tool

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestRedactSensitiveJSONPreservesLargeIntsAndNull(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "array with large int and sensitive token",
			in:   `[{"id":9007199254740993,"token":"sec-123"}]`,
			want: `[{"id":9007199254740993,"token":"[REDACTED]"}]`,
		},
		{
			name: "array with large int and no sensitive fields",
			in:   `[{"id":9007199254740993}]`,
			want: `[{"id":9007199254740993}]`,
		},
		{
			name: "nested object with large int, null, and secret",
			in:   `{"meta":{"cursor":9007199254740993,"next":null,"api_key":"k-999"}}`,
			want: `{"meta":{"api_key":"[REDACTED]","cursor":9007199254740993,"next":null}}`,
		},
		{
			name: "explicit null",
			in:   `null`,
			want: `null`,
		},
		{
			name: "empty array",
			in:   `[]`,
			want: `[]`,
		},
		{
			name: "boolean false",
			in:   `false`,
			want: `false`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := string(RedactSensitiveJSON(jsontext.Value(tc.in)))
			if got != tc.want {
				t.Fatalf("RedactSensitiveJSON(%s) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}
}

func TestRedactPendingAction(t *testing.T) {
	t.Parallel()
	args, err := sqltype.ParseJSON([]byte(`{"url":"https://example.invalid","apiKey":"secret-arg"}`))
	if err != nil {
		t.Fatal(err)
	}
	edited, err := sqltype.ParseJSON([]byte(`{"note":"keep","token":"secret-edit"}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := sqltype.ParseJSON([]byte(`{"ok":true,"password":"secret-result"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := RedactPendingAction(model.PendingAction{
		ArgsJSON:       args,
		EditedArgsJSON: edited,
		ResultJSON:     res,
	})
	for label, raw := range map[string]string{
		"args":   string(got.ArgsJSON.Bytes()),
		"edited": string(got.EditedArgsJSON.Bytes()),
		"result": string(got.ResultJSON.Bytes()),
	} {
		if strings.Contains(raw, "secret-") || !strings.Contains(raw, "[REDACTED]") {
			t.Fatalf("RedactPendingAction %s = %s, want [REDACTED] without plaintext", label, raw)
		}
	}
	empty := RedactPendingAction(model.PendingAction{})
	if !empty.ArgsJSON.IsSQLNull() || !empty.EditedArgsJSON.IsSQLNull() || !empty.ResultJSON.IsSQLNull() {
		t.Fatalf("RedactPendingAction mutated empty/NULL fields: %+v", empty)
	}
}

func TestRedactSensitiveTextAndKnownSecrets(t *testing.T) {
	t.Parallel()

	t.Run("extract_secret_strings", func(t *testing.T) {
		t.Parallel()
		_, secRaw, hasSecrets, err := IsolateSensitiveArgs(jsontext.Value(`{"token":"synth-r4","credentials":{"k":"longer-secret-123"},"note":"public"}`))
		if err != nil || !hasSecrets {
			t.Fatalf("IsolateSensitiveArgs = (hasSecrets=%v, err=%v), want true, nil", hasSecrets, err)
		}
		got := ExtractSecretStrings(secRaw)
		if len(got) != 2 || got[0] != "longer-secret-123" || got[1] != "synth-r4" {
			t.Fatalf("ExtractSecretStrings(%s) = %#v, want [longer-secret-123 synth-r4]", secRaw, got)
		}
	})

	t.Run("redact_sensitive_text_patterns", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			in          string
			known       []string
			want        string
			forbid      string
			wantContain string
		}{
			{
				name: "already_redacted_overflow_json_unchanged",
				in:   `[{"id":1e131072,"token":"[REDACTED]"}]`,
				want: `[{"id":1e131072,"token":"[REDACTED]"}]`,
			},
			{
				name:        "truncated_json_secret",
				in:          `[{"id":1,"token":"synth-r4`,
				forbid:      "synth-r4",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "authorization_header_and_query",
				in:          "Authorization: Bearer synth-r4\nhttps://api.invalid/x?api_key=synth-r4&ok=1",
				forbid:      "synth-r4",
				wantContain: "Authorization: [REDACTED]",
			},
			{
				name:        "known_secret_in_plain_text",
				in:          "completed successfully with echo synth-r4-known",
				known:       []string{"synth-r4-known"},
				want:        "completed successfully with echo [REDACTED]",
				forbid:      "synth-r4-known",
				wantContain: "[REDACTED]",
			},
			{
				name: "benign_text_preserved",
				in:   "Created 3 records successfully\nline2",
				want: "Created 3 records successfully\nline2",
			},
			{
				name:        "nbsp_nested_object_credentials",
				in:          "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
				want:        "\u00a0" + `{"credentials":"[REDACTED]"}`,
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "nbsp_nested_object_escaped_quotes_and_braces_in_strings",
				in:          "\u00a0" + `{"credentials":{"a":"escaped\"quote}still","b":"bs\\","value":"synth-r9"},"ok":true}`,
				want:        "\u00a0" + `{"credentials":"[REDACTED]","ok":true}`,
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "nbsp_nested_array_credentials",
				in:          "\u00a0" + `{"credentials":[{"meta":{"id":42}},["nested",{"value":"synth-r9"}]],"ok":1}`,
				want:        "\u00a0" + `{"credentials":"[REDACTED]","ok":1}`,
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "truncated_nested_object_fail_closed",
				in:          "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"`,
				want:        "\u00a0" + `{"credentials":"[REDACTED]"`,
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "mismatched_nested_brackets_fail_closed",
				in:          "\u00a0" + `{"credentials":{"a":[1,2},"value":"synth-r9"}}`,
				want:        "\u00a0" + `{"credentials":"[REDACTED]"`,
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "unquoted_kv_nested_object",
				in:          `credentials={"meta":{"id":42},"value":"synth-r9"} ok=1`,
				want:        `credentials=[REDACTED] ok=1`,
				forbid:      "synth-r9",
				wantContain: "[REDACTED]",
			},
			{
				name:        "nbsp_around_colon_nested_object",
				in:          `{"credentials"` + "\u00a0:\u00a0" + `{"meta":{"id":42},"value":"synth-r9"}}`,
				want:        `{"credentials"` + "\u00a0:\u00a0" + `"[REDACTED]"}`,
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "single_quoted_nested_dict_with_brace_in_string",
				in:          `{'credentials': {'a': '}', 'value': 'synth-r9'}}`,
				want:        `{'credentials': "[REDACTED]"}`,
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "multiline_object_after_authorization_header",
				in:          "Authorization: {\n  \"meta\": {\"id\": 42},\n  \"value\": \"synth-r9\"\n}\nok=1",
				want:        "Authorization: [REDACTED]\nok=1",
				forbid:      "synth-r9",
				wantContain: "Authorization: [REDACTED]",
			},
			{
				name:        "leading_nbsp_unquoted_kv",
				in:          "\u00a0token=synth-r9",
				want:        "\u00a0token=[REDACTED]",
				forbid:      "synth-r9",
				wantContain: "[REDACTED]",
			},
			{
				name:        "quoted_string_leading_unquoted_kv",
				in:          "\u00a0" + `{"message":"token=synth-r9"}`,
				want:        "\u00a0" + `{"message":"token=[REDACTED]"}`,
				forbid:      "synth-r9",
				wantContain: "[REDACTED]",
			},
			{
				name:        "bom_prefixed_nested_object_and_kv",
				in:          "\ufeff" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}` + "\n\ufefftoken=synth-r9",
				want:        "\ufeff" + `{"credentials":"[REDACTED]"}` + "\n\ufefftoken=[REDACTED]",
				forbid:      "synth-r9",
				wantContain: `"[REDACTED]"`,
			},
			{
				name:        "redacted_prefix_spoofing_still_redacted",
				in:          `token=[REDACTED]synth-r9&ok=1`,
				want:        `token=[REDACTED]&ok=1`,
				forbid:      "synth-r9",
				wantContain: "[REDACTED]",
			},
			{
				name:        "authorization_equals_bearer",
				in:          "Authorization=Bearer synth-r10",
				want:        "Authorization=[REDACTED] [REDACTED]",
				forbid:      "synth-r10",
				wantContain: "[REDACTED]",
			},
			{
				name:        "authorization_equals_basic",
				in:          "Authorization=Basic c3ludGg=",
				want:        "Authorization=[REDACTED] [REDACTED]",
				forbid:      "c3ludGg=",
				wantContain: "[REDACTED]",
			},
			{
				name:        "authorization_folded_crlf_bearer",
				in:          "Authorization:\r\n Bearer synth-r10",
				want:        "Authorization:\r\n [REDACTED]",
				forbid:      "synth-r10",
				wantContain: "[REDACTED]",
			},
			{
				name:        "bearer_newline_token",
				in:          "Bearer\nsynth-r10",
				want:        "Bearer\n[REDACTED]",
				forbid:      "synth-r10",
				wantContain: "[REDACTED]",
			},
			{
				name:        "query_password_with_closing_paren",
				in:          "https://api.invalid/?password=alpha)synth-r10&ok=1",
				want:        "https://api.invalid/?password=[REDACTED]&ok=1",
				forbid:      "synth-r10",
				wantContain: "[REDACTED]",
			},
			{
				name:        "query_password_redacted_prefix_closing_paren_spoof",
				in:          "https://api.invalid/?password=[REDACTED])synth-r10&ok=1",
				want:        "https://api.invalid/?password=[REDACTED]&ok=1",
				forbid:      "synth-r10",
				wantContain: "[REDACTED]",
			},
			{
				name:        "authorization_bearer_newline_token",
				in:          "Authorization: Bearer\nsynth-r10",
				want:        "Authorization: [REDACTED]\n[REDACTED]",
				forbid:      "synth-r10",
				wantContain: "[REDACTED]",
			},
			{
				name:        "authorization_container_trailing_tail",
				in:          "Authorization: {foo} synth-r10\nok=1",
				want:        "Authorization: [REDACTED]\nok=1",
				forbid:      "synth-r10",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r11_bearer_sensitive_kv_token",
				in:          "Bearer token: synth-r11",
				want:        "Bearer [REDACTED] [REDACTED]",
				forbid:      "synth-r11",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r11_basic_sensitive_kv_multiline_object",
				in:          "Basic credentials: {\n  \"user\": \"agent\",\n  \"value\": \"synth-r11\"\n}",
				want:        "Basic [REDACTED] [REDACTED]",
				forbid:      "synth-r11",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r11_authorization_multiline_quoted_string",
				in:          "Authorization: \"first\nsynth-r11\"\nok=1",
				want:        "Authorization: [REDACTED]\nok=1",
				forbid:      "synth-r11",
				wantContain: "Authorization: [REDACTED]",
			},
			{
				name:        "r11_authorization_unclosed_multiline_quoted_string",
				in:          "Authorization: \"first\nsynth-r11",
				want:        "Authorization: [REDACTED]",
				forbid:      "synth-r11",
				wantContain: "Authorization: [REDACTED]",
			},
			{
				name:        "r11_repeated_bearer_scheme_chain",
				in:          "Bearer Bearer synth-r11",
				want:        "Bearer [REDACTED] [REDACTED]",
				forbid:      "synth-r11",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r11_authorization_equals_nested_credentials_object",
				in:          "Authorization=credentials: {\n  \"user\": \"agent\",\n  \"value\": \"synth-r11\"\n}",
				want:        "Authorization=[REDACTED] [REDACTED]",
				forbid:      "synth-r11",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r11_chained_kv_space_nested_credentials",
				in:          "password: credentials: {\n  \"value\": \"synth-r11\"\n}",
				want:        "password: [REDACTED] [REDACTED]",
				forbid:      "synth-r11",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r11_authorization_multiline_quoted_with_trailing_secret",
				in:          "Authorization: \"first\nsynth-r11\" trailing-r11\nok=1",
				want:        "Authorization: [REDACTED]\nok=1",
				forbid:      "trailing-r11",
				wantContain: "Authorization: [REDACTED]",
			},
			{
				name:        "r11_authorization_folded_crlf_multiline_quoted",
				in:          "Authorization:\r\n \"first\nsynth-r11\"\nok=1",
				want:        "Authorization:\r\n [REDACTED]\nok=1",
				forbid:      "synth-r11",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r11_bearer_multiline_quoted_and_unclosed",
				in:          "Bearer \"first\nsynth-r11\"\nok=1",
				want:        "Bearer [REDACTED]\nok=1",
				forbid:      "synth-r11",
				wantContain: "Bearer [REDACTED]",
			},
			{
				name:        "r11_bearer_unclosed_quoted_fail_closed",
				in:          "Bearer \"first\nsynth-r11",
				want:        "Bearer [REDACTED]",
				forbid:      "synth-r11",
				wantContain: "Bearer [REDACTED]",
			},
			{
				name:        "r11_query_password_quoted_prefix_spoof",
				in:          "https://api.invalid/?password=\"alpha\"synth-r11&ok=1",
				want:        "https://api.invalid/?password=[REDACTED]&ok=1",
				forbid:      "synth-r11",
				wantContain: "[REDACTED]",
			},
			{
				name:        "r12_authorization_newline_unindented_token",
				in:          "Authorization:\nToken synth-r12",
				want:        "Authorization:\n[REDACTED]",
				forbid:      "synth-r12",
				wantContain: "Authorization:\n[REDACTED]",
			},
			{
				name:        "r12_authorization_crlf_unindented_digest",
				in:          "Authorization:\r\nDigest username=\"agent\", response=\"synth-r12\"",
				want:        "Authorization:\r\n[REDACTED]",
				forbid:      "synth-r12",
				wantContain: "Authorization:\r\n[REDACTED]",
			},
			{
				name:        "r12_cookie_newline_unindented_pairs",
				in:          "Cookie:\ntheme=light; sid=synth-r12",
				want:        "Cookie:\n[REDACTED]",
				forbid:      "synth-r12",
				wantContain: "Cookie:\n[REDACTED]",
			},
			{
				name:        "r12_bearer_ampersand_credential",
				in:          "Bearer alpha&synth-r12",
				want:        "Bearer [REDACTED]",
				forbid:      "synth-r12",
				wantContain: "Bearer [REDACTED]",
			},
			{
				name:        "r12_basic_ampersand_credential",
				in:          "Basic alpha&synth-r12",
				want:        "Basic [REDACTED]",
				forbid:      "synth-r12",
				wantContain: "Basic [REDACTED]",
			},
			{
				name:        "r12_authorization_newline_bearer_single_marker",
				in:          "Authorization:\nBearer synth-r12",
				want:        "Authorization:\n[REDACTED]",
				forbid:      "synth-r12",
				wantContain: "Authorization:\n[REDACTED]",
			},
			{
				name:        "r12_authorization_newline_token_preserves_following_line",
				in:          "Authorization:\nToken synth-r12\nok=1",
				want:        "Authorization:\n[REDACTED]\nok=1",
				forbid:      "synth-r12",
				wantContain: "Authorization:\n[REDACTED]",
			},
			{
				name:        "r12_bearer_ampersand_stops_at_comma_and_quote",
				in:          "\u00a0{\"msg\":\"Bearer alpha&synth-r12\"}\nBearer beta&synth-r12, ok=1",
				want:        "\u00a0{\"msg\":\"Bearer [REDACTED]\"}\nBearer [REDACTED], ok=1",
				forbid:      "synth-r12",
				wantContain: "Bearer [REDACTED]",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := RedactSensitiveText(tc.in, tc.known...)
				if tc.want != "" && got != tc.want {
					t.Fatalf("RedactSensitiveText(%q) = %q, want %q", tc.in, got, tc.want)
				}
				if tc.forbid != "" && strings.Contains(got, tc.forbid) {
					t.Fatalf("RedactSensitiveText(%q) leaked %q: %q", tc.in, tc.forbid, got)
				}
				if tc.wantContain != "" && !strings.Contains(got, tc.wantContain) {
					t.Fatalf("RedactSensitiveText(%q) = %q, want substring %q", tc.in, got, tc.wantContain)
				}
			})
		}
	})

	t.Run("redact_known_secrets_in_json_preserves_large_ints", func(t *testing.T) {
		t.Parallel()
		in := jsontext.Value(`[{"id":9007199254740993,"echo":"raw synth-r4 here","next":null}]`)
		got := string(RedactKnownSecretsInJSON(in, "synth-r4"))
		want := `[{"echo":"raw [REDACTED] here","id":9007199254740993,"next":null}]`
		if got != want {
			t.Fatalf("RedactKnownSecretsInJSON = %s, want %s", got, want)
		}
	})

	t.Run("is_safe_redactable_text", func(t *testing.T) {
		t.Parallel()
		safeCases := []string{
			"",
			"Created 3 records successfully\nline2\tcol2\r\n",
			"中文测试 ok",
			`[{"id":1e131072,"token":"[REDACTED]"}]`,
			`{"msg":"a\u0000b","token":"[REDACTED]"}`,
		}
		for _, in := range safeCases {
			if !IsSafeRedactableText(in) {
				t.Fatalf("IsSafeRedactableText(%q) = false, want true", in)
			}
		}
		unsafeCases := []string{
			"t\x00o\x00k\x00e\x00n\x00=\x00s\x00y\x00n\x00t\x00h\x00-\x00r\x004\x00",
			"status=ok\x00token=synth-r4\x00",
			"\xff\xfetoken=synth-r4",
			"\ufffdtoken=synth-r4",
			"status=ok\x01token=synth-r4",
			"status=ok\x7ftoken=synth-r4",
			"\"status=ok token=synth-r8\"\x0c",
			"\x0b{\"message\":\"status=ok token=synth-r8\"}",
			"\x0c\"token=syn8\"",
		}
		for _, in := range unsafeCases {
			if IsSafeRedactableText(in) {
				t.Fatalf("IsSafeRedactableText(%q) = true, want false", in)
			}
		}
	})

	t.Run("redact_tool_result_json", func(t *testing.T) {
		t.Parallel()
		const wantBinary = `{"binary":true,"redacted":true,"status":"succeeded"}`
		cases := []struct {
			name          string
			raw           string
			includeStatus bool
			known         []string
			want          string
			forbid        string
		}{
			{
				name:   "utf16le_no_bom_pendingaction",
				raw:    "t\x00o\x00k\x00e\x00n\x00=\x00s\x00y\x00n\x00t\x00h\x00-\x00r\x004\x00",
				want:   wantBinary,
				forbid: "synth-r4",
			},
			{
				name:          "utf16le_no_bom_chat",
				raw:           "t\x00o\x00k\x00e\x00n\x00=\x00s\x00y\x00n\x00t\x00h\x00-\x00r\x004\x00",
				includeStatus: true,
				want:          wantBinary,
				forbid:        "synth-r4",
			},
			{
				name:   "nul_delimited_octet_stream",
				raw:    "status=ok\x00token=synth-r4\x00",
				want:   wantBinary,
				forbid: "synth-r4",
			},
			{
				name:   "invalid_utf8_binary",
				raw:    "\xfftoken=synth-r4",
				want:   wantBinary,
				forbid: "synth-r4",
			},
			{
				name:   "quoted_invalid_utf8_raw",
				raw:    "\"\xff\xfetoken=synth-r4\"",
				want:   wantBinary,
				forbid: "synth-r4",
			},
			{
				name:   "quoted_invalid_utf8_latin1_raw",
				raw:    "\"caf\xe9 token=synth-r6\"",
				want:   wantBinary,
				forbid: "synth-r6",
			},
			{
				name:   "json_object_value_invalid_utf8_raw",
				raw:    "{\"message\":\"caf\xe9 token=synth-r6\"}",
				want:   wantBinary,
				forbid: "synth-r6",
			},
			{
				name:   "json_object_key_invalid_utf8_raw",
				raw:    "{\"to\xe9ken\":\"synth-r6\"}",
				want:   wantBinary,
				forbid: "synth-r6",
			},
			{
				name:          "json_object_value_invalid_utf8_raw_chat",
				raw:           "{\"message\":\"caf\xe9 token=synth-r6\"}",
				includeStatus: true,
				want:          wantBinary,
				forbid:        "synth-r6",
			},
			{
				name:   "non_json_replacement_rune_text",
				raw:    "\ufffdtoken=synth-r4",
				want:   wantBinary,
				forbid: "synth-r4",
			},
			{
				name:   "non_json_del_control_text",
				raw:    "status=ok\x7ftoken=synth-r4",
				want:   wantBinary,
				forbid: "synth-r4",
			},
			{
				name: "valid_json_literal_fffd_preserved",
				raw:  "{\"id\":42,\"note\":\"A\ufffdB\"}",
				want: "{\"id\":42,\"note\":\"A\ufffdB\"}",
			},
			{
				name: "valid_json_escaped_fffd_preserved",
				raw:  `{"id":42,"note":"A\ufffdB"}`,
				want: "{\"id\":42,\"note\":\"A\ufffdB\"}",
			},
			{
				name: "valid_json_literal_del_preserved",
				raw:  "{\"id\":42,\"note\":\"A\x7fB\"}",
				want: "{\"id\":42,\"note\":\"A\x7fB\"}",
			},
			{
				name: "valid_json_escaped_del_preserved",
				raw:  `{"id":42,"note":"A\u007fB"}`,
				want: "{\"id\":42,\"note\":\"A\x7fB\"}",
			},
			{
				name:   "valid_json_literal_fffd_redacts_secret",
				raw:    "{\"id\":42,\"note\":\"A\ufffdB\",\"token\":\"synth-r7\"}",
				want:   "{\"id\":42,\"note\":\"A\ufffdB\",\"token\":\"[REDACTED]\"}",
				forbid: "synth-r7",
			},
			{
				name:   "control_byte_delimited",
				raw:    "status=ok\x01token=synth-r4",
				want:   wantBinary,
				forbid: "synth-r4",
			},
			{
				name:   "trailing_ff_quoted_non_json",
				raw:    "\"status=ok token=synth-r8\"\x0c",
				want:   wantBinary,
				forbid: "synth-r8",
			},
			{
				name:   "leading_vt_object_non_json",
				raw:    "\x0b{\"message\":\"status=ok token=synth-r8\"}",
				want:   wantBinary,
				forbid: "synth-r8",
			},
			{
				name:          "leading_vt_object_non_json_chat",
				raw:           "\x0b{\"message\":\"status=ok token=synth-r8\"}",
				includeStatus: true,
				want:          wantBinary,
				forbid:        "synth-r8",
			},
			{
				name:   "leading_ff_quoted_non_json",
				raw:    "\x0c\"token=syn8\"",
				want:   wantBinary,
				forbid: "syn8",
			},
			{
				name:   "leading_nbsp_non_json_falls_back_to_text_redaction",
				raw:    "\u00a0{\"message\":\"status=ok token=synth-r8\"}",
				want:   "{\"output\":\"\u00a0{\\\"message\\\":\\\"status=ok token=[REDACTED]\\\"}\"}",
				forbid: "synth-r8",
			},
			{
				name:   "leading_nbsp_nested_credentials_redacted",
				raw:    "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
				want:   "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"}\"}",
				forbid: "synth-r9",
			},
			{
				name:          "leading_nbsp_nested_credentials_redacted_chat",
				raw:           "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
				includeStatus: true,
				want:          "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"}\",\"status\":\"succeeded\"}",
				forbid:        "synth-r9",
			},
			{
				name:   "leading_nbsp_nested_array_credentials_redacted",
				raw:    "\u00a0" + `{"credentials":[{"meta":{"id":42}},["nested",{"value":"synth-r9"}]]}`,
				want:   "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"}\"}",
				forbid: "synth-r9",
			},
			{
				name:   "leading_nbsp_truncated_nested_credentials_fail_closed",
				raw:    "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"`,
				want:   "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"\"}",
				forbid: "synth-r9",
			},
			{
				name:   "rfc8259_whitespace_nested_credentials_structurally_redacted",
				raw:    " \t\r\n" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
				want:   `{"credentials":"[REDACTED]"}`,
				forbid: "synth-r9",
			},
			{
				name: "rfc8259_whitespace_valid_json_preserved",
				raw:  " \t\r\n{\"id\":42,\"note\":\"A\ufffdB\"}\r\n ",
				want: "{\"id\":42,\"note\":\"A\ufffdB\"}",
			},
			{
				name:   "valid_utf8_cjk_and_unicode_escape_json",
				raw:    `{"message":"你好世界 caf\u00e9","token":"synth-r6"}`,
				want:   `{"message":"你好世界 café","token":"[REDACTED]"}`,
				forbid: "synth-r6",
			},
			{
				name:   "valid_escaped_nul_json_fallback",
				raw:    `{"msg":"a\u0000b","token":"synth-r6"}`,
				want:   `{"output":"{\"msg\":\"a\\u0000b\",\"token\":\"[REDACTED]\"}"}`,
				forbid: "synth-r6",
			},
			{
				name:   "overflow_numeric_json",
				raw:    `[{"id":1e131072,"token":"synth-r4"}]`,
				want:   `{"output":"[{\"id\":1e131072,\"token\":\"[REDACTED]\"}]"}`,
				forbid: "synth-r4",
			},
			{
				name:   "large_int_array_json",
				raw:    `[{"id":9007199254740993,"token":"synth-r4"}]`,
				want:   `[{"id":9007199254740993,"token":"[REDACTED]"}]`,
				forbid: "synth-r4",
			},
			{
				name: "explicit_null_json",
				raw:  `null`,
				want: `null`,
			},
			{
				name: "plain_array_json",
				raw:  `[{"id":1}]`,
				want: `[{"id":1}]`,
			},
			{
				name:          "chat_plain_text_includes_status",
				raw:           "Authorization: Bearer synth-r4",
				includeStatus: true,
				want:          `{"output":"Authorization: [REDACTED]","status":"succeeded"}`,
				forbid:        "synth-r4",
			},
			{
				name:   "r10_authorization_equals_bearer",
				raw:    "Authorization=Bearer synth-r10",
				want:   `{"output":"Authorization=[REDACTED] [REDACTED]"}`,
				forbid: "synth-r10",
			},
			{
				name:   "r10_authorization_equals_basic",
				raw:    "Authorization=Basic c3ludGg=",
				want:   `{"output":"Authorization=[REDACTED] [REDACTED]"}`,
				forbid: "c3ludGg=",
			},
			{
				name:   "r10_authorization_folded_crlf_bearer",
				raw:    "Authorization:\r\n Bearer synth-r10",
				want:   `{"output":"Authorization:\r\n [REDACTED]"}`,
				forbid: "synth-r10",
			},
			{
				name:   "r10_bearer_newline_token",
				raw:    "Bearer\nsynth-r10",
				want:   `{"output":"Bearer\n[REDACTED]"}`,
				forbid: "synth-r10",
			},
			{
				name:   "r10_query_password_with_closing_paren",
				raw:    "https://api.invalid/?password=alpha)synth-r10&ok=1",
				want:   `{"output":"https://api.invalid/?password=[REDACTED]\u0026ok=1"}`,
				forbid: "synth-r10",
			},
			{
				name:          "r10_query_password_with_closing_paren_chat",
				raw:           "https://api.invalid/?password=alpha)synth-r10&ok=1",
				includeStatus: true,
				want:          `{"output":"https://api.invalid/?password=[REDACTED]\u0026ok=1","status":"succeeded"}`,
				forbid:        "synth-r10",
			},
			{
				name:   "r11_bearer_sensitive_kv_token",
				raw:    "Bearer token: synth-r11",
				want:   `{"output":"Bearer [REDACTED] [REDACTED]"}`,
				forbid: "synth-r11",
			},
			{
				name:   "r11_basic_sensitive_kv_multiline_object",
				raw:    "Basic credentials: {\n  \"user\": \"agent\",\n  \"value\": \"synth-r11\"\n}",
				want:   `{"output":"Basic [REDACTED] [REDACTED]"}`,
				forbid: "synth-r11",
			},
			{
				name:   "r11_authorization_multiline_quoted_string",
				raw:    "Authorization: \"first\nsynth-r11\"\nok=1",
				want:   `{"output":"Authorization: [REDACTED]\nok=1"}`,
				forbid: "synth-r11",
			},
			{
				name:   "r11_authorization_unclosed_multiline_quoted_string",
				raw:    "Authorization: \"first\nsynth-r11",
				want:   `{"output":"Authorization: [REDACTED]"}`,
				forbid: "synth-r11",
			},
			{
				name:          "r11_authorization_multiline_quoted_string_chat",
				raw:           "Authorization: \"first\nsynth-r11\"\nok=1",
				includeStatus: true,
				want:          `{"output":"Authorization: [REDACTED]\nok=1","status":"succeeded"}`,
				forbid:        "synth-r11",
			},
			{
				name:   "r12_authorization_newline_unindented_token",
				raw:    "Authorization:\nToken synth-r12",
				want:   `{"output":"Authorization:\n[REDACTED]"}`,
				forbid: "synth-r12",
			},
			{
				name:   "r12_authorization_crlf_unindented_digest",
				raw:    "Authorization:\r\nDigest username=\"agent\", response=\"synth-r12\"",
				want:   `{"output":"Authorization:\r\n[REDACTED]"}`,
				forbid: "synth-r12",
			},
			{
				name:   "r12_cookie_newline_unindented_pairs",
				raw:    "Cookie:\ntheme=light; sid=synth-r12",
				want:   `{"output":"Cookie:\n[REDACTED]"}`,
				forbid: "synth-r12",
			},
			{
				name:   "r12_bearer_ampersand_credential",
				raw:    "Bearer alpha&synth-r12",
				want:   `{"output":"Bearer [REDACTED]"}`,
				forbid: "synth-r12",
			},
			{
				name:          "r12_bearer_ampersand_credential_chat",
				raw:           "Bearer alpha&synth-r12",
				includeStatus: true,
				want:          `{"output":"Bearer [REDACTED]","status":"succeeded"}`,
				forbid:        "synth-r12",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := string(RedactToolResultJSON(tc.raw, tc.includeStatus, tc.known...).Bytes())
				if tc.forbid != "" && strings.Contains(got, tc.forbid) {
					t.Fatalf("RedactToolResultJSON(%q) leaked %q: %s", tc.raw, tc.forbid, got)
				}
				if got != tc.want {
					t.Fatalf("RedactToolResultJSON(%q) = %s, want %s", tc.raw, got, tc.want)
				}
			})
		}
	})
}
