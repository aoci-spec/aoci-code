package mongocatalog

import "testing"

func TestCheckURIRejectsFragmentAndUserinfoBypassAttempts(t *testing.T) {
	cases := []struct {
		name string
		uri  string
	}{
		{
			name: "fragment_ampersand_tls_bypass",
			uri:  "mongodb://localhost:27017/app?appName=aoci#&tlsAllowInvalidCertificates=true",
		},
		{
			name: "fragment_direct_tls_bypass",
			uri:  "mongodb://localhost:27017/app?appName=aoci#tlsInsecure=true",
		},
		{
			name: "userinfo_question_hash_hiding_query",
			uri:  "mongodb://user:p?#ass@localhost:27017/app?tlsAllowInvalidCertificates=true",
		},
		{
			name: "userinfo_question_no_slash_query",
			uri:  "mongodb://user:p?ass@localhost:27017?tlsInsecure=true",
		},
		{
			name: "semicolon_after_fragment",
			uri:  "mongodb://localhost:27017/app?appName=aoci#;tlsAllowInvalidHostnames=true",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkURI(tc.uri); err == nil {
				t.Fatalf("checkURI(%q) unexpectedly succeeded; expected TLS policy refusal", tc.uri)
			}
		})
	}
}
