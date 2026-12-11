package main

import (
	"reflect"
	"testing"

	"github.com/compose-spec/compose-go/v2/dotenv"
)

func TestScanRefs(t *testing.T) {
	tests := []struct {
		in   string
		want []Ref
	}{
		{"plain", nil},
		{"$A", []Ref{{"A", true}}},
		{"${A}", []Ref{{"A", true}}},
		{"x${A}y$B-z", []Ref{{"A", true}, {"B", true}}},
		{"$$A $${B} $$$C", []Ref{{"C", true}}},
		{"${A:-x}", []Ref{{"A", false}}},
		{"${A-x}", []Ref{{"A", false}}},
		{"${A:+x}", []Ref{{"A", false}}},
		{"${A+x}", []Ref{{"A", false}}},
		{"${A:?msg}", []Ref{{"A", true}}},
		{"${A?msg}", []Ref{{"A", true}}},
		{"${A:-${B}}", []Ref{{"B", false}, {"A", false}}},
		{"${A:-${B:-${C}}}", []Ref{{"C", false}, {"B", false}, {"A", false}}},
		{"${A:?${B}}", []Ref{{"B", false}, {"A", true}}},
		{"${A:-}", []Ref{{"A", false}}},
		{"$1 $ ${}", nil},
		{"${unterminated", nil},
		{"price: 5$", nil},
		{"$a_b9", []Ref{{"a_b9", true}}},
	}
	for _, tt := range tests {
		if got := scanRefs(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("scanRefs(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func awkwardValues() []string {
	return []string{
		"", " ", "  padded  ", "plain" + marker,
		"it's", `say "hi"`, `both ' and "`,
		"$HOME", "${HOME}", "$$", "$$$", "a$", "${", "$" + marker + "'",
		`back\slash`, `trailing\`, `\'`, `\\'`, `\"`, `\n literal`, `\0`, `\$x`,
		"new\nline", "crlf\r\nline", "tab\there", "#hash", "a #comment", "a=b=c",
		"`backtick`", "ünïcödé ✓", "\x01ctl", "-----BEGIN KEY-----\nabc\n-----END KEY-----\n",
		"'", `"`, `\`, "''", `""`,
	}
}

// TestQuoteRoundTrip: whatever the value, compose's own env file parser
// reads back exactly what was written.
func TestQuoteRoundTrip(t *testing.T) {
	for _, v := range awkwardValues() {
		checkRoundTrip(t, v)
	}
	if _, err := quoteEnvValue("nul\x00"); err == nil {
		t.Error("NUL accepted")
	}
}

func checkRoundTrip(t *testing.T, v string) {
	t.Helper()
	data, err := formatEnvFile("s", map[string]string{"K": v, "NEXT": "after"})
	if err != nil {
		t.Fatalf("%q: %v", v, err)
	}
	got, err := dotenv.UnmarshalBytesWithLookup(data, func(string) (string, bool) { return "WRONG", true })
	if err != nil {
		t.Fatalf("%q: compose can't parse:\n%s\n%v", v, data, err)
	}
	if got["K"] != v || got["NEXT"] != "after" {
		t.Errorf("value %q: compose reads %q (NEXT=%q) from:\n%s", v, got["K"], got["NEXT"], data)
	}
}

func FuzzQuoteRoundTrip(f *testing.F) {
	for _, v := range awkwardValues() {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if _, err := quoteEnvValue(v); err != nil {
			return
		}
		checkRoundTrip(t, v)
	})
}

func TestClassify(t *testing.T) {
	if err := classify(`"x" isn't an item in the "v" vault.`); err != errNotFound {
		t.Errorf("not found: %v", err)
	}
	for _, msg := range []string{"dial tcp 1.2.3.4:443: i/o timeout", "unexpected EOF", "503 Service Unavailable", "something new"} {
		if _, ok := classify(msg).(*unreachableError); !ok {
			t.Errorf("%q not treated as unreachable", msg)
		}
	}
	for _, msg := range []string{`"v" isn't a vault in this account.`, "More than one item matches \"x\".", "401 Unauthorized"} {
		if _, ok := classify(msg).(*unreachableError); ok || classify(msg) == errNotFound {
			t.Errorf("%q not fatal", msg)
		}
	}
}
