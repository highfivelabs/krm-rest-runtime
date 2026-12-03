// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cassette

import (
	"encoding/json"
	"strings"
	"testing"
)

// fuzzShapes are the starts of credentials redaction knows by shape. The
// AWS key ID is put together here so that no file holds one whole: a
// secret scanner reads it as a key, made up or not.
var fuzzShapes = []string{"ghp_", "gho_", "ghs_", "github_pat_", "glpat-", "xoxb-", "sk_live_", "ddapp_", "cfat_", "AKIA" + strings.Repeat("Q", 16)}

// fuzzToken is a credential of a known shape whose body is fuzz's letters
// and digits.
func fuzzToken(shape uint8, body string) string {
	var b strings.Builder
	b.WriteString(fuzzShapes[int(shape)%len(fuzzShapes)])
	for i := 0; i < len(body) && b.Len() < 60; i++ {
		if c := body[i]; c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteByte(c)
		}
	}
	for i := 0; b.Len() < 40; i++ {
		b.WriteByte("Zq7Rw2Lp9XtK4mVb"[i%16])
	}
	return b.String()
}

// A credential that has a vendor's shape is in nothing redaction returns,
// wherever in a body, a response or a path it was: in prose, in JSON under
// any name, in JSON held in a string, in a form, in a path or its query.
func FuzzRedactToken(f *testing.F) {
	for i := range fuzzShapes {
		f.Add(uint8(i), "abcDEF123", "error: token ", " was refused", "name")
		f.Add(uint8(i), "0", `{"a": "`, `"}`, "access_token")
		f.Add(uint8(i), "x9", "Authorization: Bearer ", "\n", "k")
		f.Add(uint8(i), "", "https://user:", "@host.example/x", "url")
		f.Add(uint8(i), "Q", "{{", "}}", "{{cred:token}}")
	}
	f.Fuzz(func(t *testing.T, shape uint8, body, before, after, name string) {
		tok := fuzzToken(shape, body)
		// The token stands apart from what is around it: a letter or digit
		// against it would make another, longer word of it.
		sep := func(s string, end bool) string {
			if s == "" {
				return s
			}
			c := s[0]
			if end {
				c = s[len(s)-1]
			}
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_-./", rune(c)) {
				if end {
					return s + " "
				}
				return " " + s
			}
			return s
		}
		before, after = sep(before, true), sep(after, false)
		inJSON, _ := json.Marshal(map[string]any{name: before + tok + after, "n": 1})
		nested, _ := json.Marshal(map[string]any{"message": string(inJSON)})
		list, _ := json.Marshal([]any{map[string]any{"items": []any{tok}}, before})
		for where, text := range map[string]string{
			"prose":            before + tok + after,
			"JSON":             string(inJSON),
			"JSON in a string": string(nested),
			"a JSON list":      string(list),
			"a form":           "a=1&k=" + tok + "&b=2",
		} {
			if out := Redact(text); strings.Contains(out, tok) {
				t.Fatalf("%s: Redact(%q) = %q: still holds %s", where, text, out, tok)
			}
		}
		for _, path := range []string{"/v1/tokens/" + tok, "/v1/x?key=" + tok + "&a=1", "/v1/" + tok + "/x?b=" + tok} {
			if out := RedactPath(path); strings.Contains(out, tok) {
				t.Fatalf("RedactPath(%q) = %q: still holds %s", path, out, tok)
			}
		}
	})
}

// Redaction takes any text: it does not fail on one that is not what it
// looks like, leaves valid JSON valid, and redacts nothing more the second
// time.
func FuzzRedact(f *testing.F) {
	for _, s := range []string{
		"", " ", "{", "[", `{"password": "hunter2hunter2"}`, `{"a": {"secret": 12345678}}`, `[1, 2.5e10, null, true]`,
		`{"a": "{\"token\": \"abc123DEF456ghi\"}"}`, "a=1&password=p4ssw0rdXYZ&b", "%zz=%zz&", "https://u:p@h/x?token=abc",
		"-----BEGIN RSA PRIVATE KEY-----\nabc", "someone@corp.io wrote", `{"email": "a@b.co", "name": "A B"}`, "\xff\xfe", `{"a":1}{"b":2}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		out := Redact(text)
		if json.Valid([]byte(text)) && !json.Valid([]byte(out)) {
			t.Fatalf("Redact(%q) = %q: no longer JSON", text, out)
		}
		if again := Redact(out); again != out {
			t.Fatalf("Redact(%q) = %q, and again %q", text, out, again)
		}
		_ = RedactPath(text)
	})
}

// A secret a live run knows is in nothing the Scrubber returns.
func FuzzScrubSecret(f *testing.F) {
	f.Add("s3cr3t-value", "Authorization: ", " sent")
	f.Add("a/b+c==", `{"k": "`, `"}`)
	f.Add("p@ss word", "/v1/x?key=", "&a=1")
	f.Add("tail\\\"quote", "", "")
	f.Fuzz(func(t *testing.T, secret, before, after string) {
		const placeholder = "{{cred:key}}"
		if len(secret) < minScrub || strings.Contains(before+placeholder+after, secret) || strings.Contains(secret, "{{") {
			return // too short to tell from text, or in the text apart from where it was put
		}
		s := NewScrubber()
		s.AddSecret(secret, placeholder)
		for _, text := range []string{before + secret + after, secret, before + secret, secret + after} {
			if out := s.Scrub(text); strings.Contains(out, secret) {
				t.Fatalf("Scrub(%q) = %q: still holds the secret %q", text, out, secret)
			}
		}
	})
}
