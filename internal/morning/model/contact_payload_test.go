package model

import "testing"

func TestExtractContactPayloadFieldsDescriptionEdgeCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "", ""},
		{"invalid JSON", "{invalid", ""},
		{"null JSON", "null", ""},
		{"array JSON", `["description"]`, ""},
		{"string JSON", `"hello"`, ""},
		{"number JSON", `42`, ""},
		{"empty object", `{}`, ""},
		{"priority remarkDescription", `{"remarkDesc":"c","description":"b","remarkDescription":"  a  "}`, "a"},
		{"priority description", `{"remarkDesc":"c","description":"  b  ","remarkDescription":"  "}`, "b"},
		{"priority remarkDesc", `{"remarkDesc":"  c  ","description":true,"remarkDescription":null}`, "c"},
		{"large number in description", `{"remarkDescription":"   ","description":1e400,"remarkDesc":"legacy fallback"}`, "legacy fallback"},
		{"large number in remarkDescription", `{"remarkDescription":1e400,"description":"  Refreshed note  "}`, "Refreshed note"},
		{"large number in extra field", `{"remarkDescription":"  Refreshed note  ","extra":1e400}`, "Refreshed note"},
		{"all blank", `{"remarkDesc":" ","description":"\t","remarkDescription":"\n"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractContactPayloadFields([]byte(tc.raw)).RemarkDescription; got != tc.want {
				t.Errorf("ExtractContactPayloadFields(%q).RemarkDescription = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestExtractContactPayloadFieldsAliasesEnterpriseGender(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		want ContactPayloadFields
	}{
		{
			name: "alias priority alias over handle username",
			raw:  `{"username":"u1","handle":"h1","alias":"  al1  "}`,
			want: ContactPayloadFields{Alias: "al1"},
		},
		{
			name: "alias fallback handle",
			raw:  `{"alias":"  ","handle":"  h1  ","username":"u1"}`,
			want: ContactPayloadFields{Alias: "h1"},
		},
		{
			name: "alias fallback handle skipping 1e400",
			raw:  `{"alias":1e400,"handle":"  alice_h  ","username":"u1"}`,
			want: ContactPayloadFields{Alias: "alice_h"},
		},
		{
			name: "alias fallback username",
			raw:  `{"alias":false,"handle":"   ","username":"  alice_u  "}`,
			want: ContactPayloadFields{Alias: "alice_u"},
		},
		{
			name: "enterprise priority enterpriseName over corpName companyName",
			raw:  `{"companyName":"Co","corpName":"Corp","enterpriseName":"  Ent  "}`,
			want: ContactPayloadFields{EnterpriseName: "Ent"},
		},
		{
			name: "enterprise fallback corpName skipping 1e400",
			raw:  `{"enterpriseName":1e400,"corpName":"  Acme Corp  ","companyName":"Co"}`,
			want: ContactPayloadFields{EnterpriseName: "Acme Corp"},
		},
		{
			name: "enterprise fallback companyName",
			raw:  `{"enterpriseName":" ","corpName":123,"companyName":"  Acme Co  "}`,
			want: ContactPayloadFields{EnterpriseName: "Acme Co"},
		},
		{
			name: "gender string",
			raw:  `{"gender":"  female  ","sex":1}`,
			want: ContactPayloadFields{Gender: "female"},
		},
		{
			name: "gender numeric 1 male",
			raw:  `{"gender":1}`,
			want: ContactPayloadFields{Gender: "male"},
		},
		{
			name: "gender numeric 2 female",
			raw:  `{"sex":2}`,
			want: ContactPayloadFields{Gender: "female"},
		},
		{
			name: "gender skips 1e400 and unknown numbers to fall back to sex",
			raw:  `{"gender":1e400,"sex":2}`,
			want: ContactPayloadFields{Gender: "female"},
		},
		{
			name: "gender skips 0 and blank string to fall back to sex string",
			raw:  `{"gender":0,"sex":"  male  "}`,
			want: ContactPayloadFields{Gender: "male"},
		},
		{
			name: "gender ignores unknown numeric 3",
			raw:  `{"gender":3,"sex":99}`,
			want: ContactPayloadFields{},
		},
		{
			name: "all fields combined with unrelated 1e400",
			raw:  `{"gender":1,"remarkDesc":"  VIP note  ","handle":"  vip_handle  ","corpName":"  Morning Inc  ","overflow":1e400}`,
			want: ContactPayloadFields{
				Gender:            "male",
				RemarkDescription: "VIP note",
				Alias:             "vip_handle",
				EnterpriseName:    "Morning Inc",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractContactPayloadFields([]byte(tc.raw)); got != tc.want {
				t.Errorf("ExtractContactPayloadFields(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}
