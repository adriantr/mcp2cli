package auth

import (
	"reflect"
	"testing"
)

func TestSplitScopes(t *testing.T) {
	for in, want := range map[string][]string{
		"read write":               {"read", "write"},
		"channels:read,chat:write": {"channels:read", "chat:write"},
		" a, b  c ":                {"a", "b", "c"},
		"":                         {},
	} {
		got := splitScopes(in)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("splitScopes(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenBrowserRefusesNonHTTP(t *testing.T) {
	for _, u := range []string{"file:///etc/passwd", "javascript:alert(1)", "ssh://host", "/relative", "https://"} {
		if err := openBrowser(u); err == nil {
			t.Errorf("openBrowser(%q) = nil, want error", u)
		}
	}
}
