package traffic

import (
	"strings"
	"testing"
)

// A credential label carries a prefix in the names services actually use:
// OAuth's client_secret, a session_token, an app_secret. The unquoted pass
// matched only the bare label, so those pairs were stored and reported as
// written. The JSON pass already allowed a prefix, and this makes the two agree.
func TestRedactSignalTextPrefixedCredentialLabels(t *testing.T) {
	for _, in := range []string{
		"client_secret=abcd1234",
		"session_token=abcd1234",
		"app_secret=abcd1234",
		"webhook_secret=abcd1234",
		"access-key: abcd1234",
		"session-id: abcd1234",
		`client_secret: "abcd1234"`,
		`{"access-key":"abcd1234"}`,
	} {
		if got := redactSignalText(in); strings.Contains(got, "abcd1234") {
			t.Errorf("redactSignalText(%q) = %q, still carries the value", in, got)
		}
	}
	// The label is kept as written, so a reader still sees which field went.
	if got := redactSignalText("client_secret=abcd1234"); got != "client_secret=[REDACTED]" {
		t.Errorf("got %q, want client_secret=[REDACTED]", got)
	}
}

// An "=" pair is an assignment, never a URL authority: a host and port are
// written "host:port/path". Reading the value of an "=" pair as one let a
// password that starts with a port-like number through.
func TestRedactSignalTextEqualsPairIsNotAURLAuthority(t *testing.T) {
	for _, in := range []string{
		"password=8080/api",
		"password=1234/abc",
		"pwd=1234",
		"token=12345",
	} {
		if got := redactSignalText(in); !strings.Contains(got, "[REDACTED]") {
			t.Errorf("redactSignalText(%q) = %q, want it redacted", in, got)
		}
	}
}

// A value with a doubled slash is not the path a URL authority leaves behind,
// and it is the prefix Google's OAuth refresh tokens carry.
func TestRedactSignalTextRefreshTokenDoubleSlash(t *testing.T) {
	const in = "refresh_token: 1//0gabcdefghij"
	if got := redactSignalText(in); strings.Contains(got, "0gabcdefghij") {
		t.Errorf("redactSignalText(%q) = %q, still carries the token", in, got)
	}
}

// The host-and-port shapes stay readable: a ":" pair is where a URL authority
// can appear, and those are the cases the field-boundary tests protect.
func TestRedactSignalTextKeepsHostPortShapes(t *testing.T) {
	for _, in := range []string{
		"token:8080/api",
		"Host: token:8080",
		"http://token:8080/api",
		"https://token:8443/api",
	} {
		if got := redactSignalText(in); got != in {
			t.Errorf("redactSignalText(%q) = %q, want it unchanged", in, got)
		}
	}
}
