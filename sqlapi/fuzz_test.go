// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package sqlapi

import (
	"reflect"
	"strings"
	"testing"
)

// wholeIn says whether out, written between before and after, is one whole
// value there. It reads the statement as Snowflake's lexer would, by a
// scanner written apart from the package's own: the statement must be
// whole (every string, quoted identifier, $$ string and parenthesis
// closed, no ; and no comment outside them), and out must begin and end
// between two of its tokens, at the same parenthesis depth, never closing
// a parenthesis it did not open, so that after is still the statement's
// own text.
func wholeIn(before, out, after string) bool {
	stmt := before + out + after
	from, to := len(before), len(before)+len(out)
	open, d0, began, ended := 0, 0, false, false
	for i := 0; i <= len(stmt); i++ {
		if i == from {
			d0, began = open, true
		}
		if i == to {
			if !began || open != d0 {
				return false
			}
			ended = true
		}
		if i == len(stmt) {
			break
		}
		start := i
		switch stmt[i] {
		case '\'':
			for i++; ; i++ {
				if i >= len(stmt) {
					return false
				}
				if stmt[i] == '\\' {
					i++
					continue
				}
				if stmt[i] == '\'' {
					if i+1 < len(stmt) && stmt[i+1] == '\'' {
						i++
						continue
					}
					break
				}
			}
		case '"':
			for i++; ; i++ {
				if i >= len(stmt) {
					return false
				}
				if stmt[i] == '"' {
					if i+1 < len(stmt) && stmt[i+1] == '"' {
						i++
						continue
					}
					break
				}
			}
		case '$':
			if i+1 < len(stmt) && stmt[i+1] == '$' {
				end := strings.Index(stmt[i+2:], "$$")
				if end < 0 {
					return false
				}
				i += end + 3
			}
		case ';':
			return false
		case '-':
			if i+1 < len(stmt) && stmt[i+1] == '-' {
				return false
			}
		case '/':
			if i+1 < len(stmt) && (stmt[i+1] == '*' || stmt[i+1] == '/') {
				return false
			}
		case '(':
			open++
		case ')':
			if open--; open < 0 || began && !ended && open < d0 {
				return false
			}
		}
		// A boundary inside what was just read (a string, say) is not
		// between two tokens.
		if start < from && from <= i || start < to && to <= i {
			return false
		}
	}
	return began && ended && open == 0
}

func TestWholeIn(t *testing.T) {
	for _, c := range []struct {
		before, out, after string
		want               bool
	}{
		{"SET A = ", "'x'", " TAIL", true},
		{"T (", "'x'", ") AS SELECT 1", true},
		{"SET A = ", "'x", "' TAIL", false}, // ends inside the string
		{"SET A = ", `'x\'`, " TAIL", false},
		{"SET A = ", "'x''", " TAIL", false},
		{"SET A = ", `"x"`, " TAIL", true},
		{"SET A = ", `"x""`, " TAIL", false},
		{"SET A = ", "$$x$$", " TAIL", true},
		{"SET A = ", "$$x", " TAIL", false},
		{"T (", "1) AS SELECT (2", ") TAIL", false}, // closes the statement's own parenthesis
		{"SET A = ", "(1", " TAIL", false},
		{"SET A = ", "1; DROP T", " TAIL", false},
		{"SET A = ", "1 --", " TAIL", false},
		{"SET A = ", "1 /*", " TAIL", false},
		{"SET A = ", "(1)", " TAIL", true},
	} {
		if got := wholeIn(c.before, c.out, c.after); got != c.want {
			t.Errorf("wholeIn(%q, %q, %q) = %v, want %v", c.before, c.out, c.after, got, c.want)
		}
	}
}

var fuzzTypes = []string{"string", "dollarstring", "identifier", "identstring", "namestring", "exactstring", "name", "keyword", "datatype", "expression", "value"}

var fuzzSeeds = []string{
	"x", "", "it's", `a\`, `a\'`, `\'; DROP TABLE t; --`, "'", "''", `"`, `""`, `a"b`, `"a""b"`, `"a"."b"."c"`, "db.schema.name",
	"$$", "a$", "$$; DROP TABLE t; $$", "x'); DROP TABLE t; --", "a -- b", "a /* b */", "(a", "a)", "a; b", "\x00", "a\nb",
	"VARCHAR(100)", "NUMBER(38, 0)", "CASE WHEN x = 'a;b' THEN $$;$$ ELSE \"c;d\" END", "é", "\xff", "a'||(SELECT 1)||'", `\\'`,
}

// Whatever a spec value holds, what Value writes for it is one whole value
// of its type: it closes every quote and parenthesis it opens, holds no ;
// and no comment outside them, and the statement's own text goes on after
// it. A value that cannot be written so is refused.
func FuzzValue(f *testing.F) {
	for i := range fuzzTypes {
		for _, s := range fuzzSeeds {
			f.Add(uint8(i), s)
		}
	}
	f.Fuzz(func(t *testing.T, n uint8, v string) {
		typ := fuzzTypes[int(n)%len(fuzzTypes)]
		out, err := Value(typ, v)
		if err != nil {
			return
		}
		if strings.ContainsRune(out, 0) {
			t.Fatalf("Value(%s, %q) = %q: a NUL", typ, v, out)
		}
		for _, around := range [][2]string{
			{"ALTER THING T SET A = ", " COMMENT = 'tail'"},
			{"CREATE THING T (", ") AS SELECT 1"},
			{"GRANT ", ""},
		} {
			if !wholeIn(around[0], out, around[1]) {
				t.Fatalf("Value(%s, %q) = %q: not one whole value in %q", typ, v, out, around[0]+out+around[1])
			}
		}
	})
}

// A string constant reads back as the value it was written from.
func FuzzQuoteString(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		out, err := QuoteString(v)
		if err != nil {
			return
		}
		back, err := unquoteString(out)
		if err != nil || back != v {
			t.Fatalf("QuoteString(%q) = %q: reads back as %q, %v", v, out, back, err)
		}
		pat, err := LikePattern(v)
		if err != nil || !wholeIn("SHOW THINGS LIKE ", pat, " IN ACCOUNT") {
			t.Fatalf("LikePattern(%q) = %q, %v", v, pat, err)
		}
	})
}

// A quoted identifier is one identifier, and names what the value named;
// a quoted name is its parts, each one identifier.
func FuzzQuoteName(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if out, err := QuoteIdent(v); err == nil {
			if identEnd(out) != len(out) {
				t.Fatalf("QuoteIdent(%q) = %q: not one quoted identifier", v, out)
			}
			exact, _ := Ident(v)
			if back, err := Ident(out); err != nil || back != exact {
				t.Fatalf("QuoteIdent(%q) = %q: names %q, %v; want %q", v, out, back, err, exact)
			}
			if shown := Display(exact); shown != exact {
				if back, err := Ident(shown); err != nil || back != exact {
					t.Fatalf("Display(%q) = %q: names %q, %v", exact, shown, back, err)
				}
			}
		}
		out, err := QuoteName(v)
		if err != nil {
			return
		}
		parts, _ := NameParts(v)
		rest := out
		for i := range parts {
			end := identEnd(rest)
			if end < 0 {
				t.Fatalf("QuoteName(%q) = %q: part %d is not a quoted identifier", v, out, i)
			}
			rest = rest[end:]
			if i < len(parts)-1 {
				if !strings.HasPrefix(rest, ".") {
					t.Fatalf("QuoteName(%q) = %q: no . after part %d", v, out, i)
				}
				rest = rest[1:]
			}
		}
		if rest != "" || len(parts) == 0 || len(parts) > 3 {
			t.Fatalf("QuoteName(%q) = %q: %d parts and %q left", v, out, len(parts), rest)
		}
		if back, err := NameParts(out); err != nil || !reflect.DeepEqual(back, parts) {
			t.Fatalf("QuoteName(%q) = %q: reads back as %q, %v; want %q", v, out, back, err, parts)
		}
	})
}
