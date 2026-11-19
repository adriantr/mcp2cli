package schema

import (
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

func TestFlagName(t *testing.T) {
	for in, want := range map[string]string{
		"repoName":   "repo-name",
		"repo_name":  "repo-name",
		"HTTPPort":   "http-port",
		"userID":     "user-id",
		"page2Token": "page2-token",
		"simple":     "simple",
		"__x__":      "x",
		"a.b c":      "a-b-c",
	} {
		if got := FlagName(in); got != want {
			t.Errorf("FlagName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTypeOf(t *testing.T) {
	cases := []struct {
		p    Prop
		want string
	}{
		{Prop{Type: "string"}, "string"},
		{Prop{Type: []any{"null", "array"}}, "array"},
		{Prop{AnyOf: []Prop{{Type: "null"}, {Type: "integer"}}}, "integer"},
		{Prop{Enum: []any{"a", "b"}}, "string"},
		{Prop{}, ""},
	}
	for _, c := range cases {
		if got := TypeOf(c.p); got != c.want {
			t.Errorf("TypeOf(%+v) = %q, want %q", c.p, got, c.want)
		}
	}
}

var testSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"owner":    map[string]any{"type": "string"},
		"count":    map[string]any{"type": "integer"},
		"ratio":    map[string]any{"type": "number"},
		"draft":    map[string]any{"type": "boolean"},
		"labels":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"ids":      map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
		"statuses": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []any{"PUBLISHED", "FIXED"}}},
		"filter":   map[string]any{"type": "object"},
		"state":    map[string]any{"type": "string", "enum": []any{"open", "closed"}},
		"json":     map[string]any{"type": "string"},
		"anything": map[string]any{},
	},
	"required": []any{"owner"},
}

func bind(t *testing.T, args ...string) (map[string]any, error) {
	t.Helper()
	o, err := Parse(testSchema)
	if err != nil {
		t.Fatal(err)
	}
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	fs.String("json", "", "builtin")
	b := Bind(fs, o)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return b.Args(nil)
}

func TestArgs(t *testing.T) {
	got, err := bind(t,
		"--owner", "me", "--count", "3", "--ratio", "0.5", "--draft",
		"--labels", "bug", "--labels", "p1", "--ids", "[1,2]",
		"--filter", `{"a":1}`, "--state", "open", "--arg-json", "x", "--anything", "42")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"owner": "me", "count": int64(3), "ratio": 0.5, "draft": true,
		"labels": []any{"bug", "p1"}, "ids": []any{float64(1), float64(2)},
		"filter": map[string]any{"a": float64(1)}, "state": "open", "json": "x",
		"anything": float64(42),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestArgsOnlyChangedFlags(t *testing.T) {
	got, err := bind(t, "--owner", "me")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]any{"owner": "me"}) {
		t.Errorf("unset flags must not be sent, got %v", got)
	}
}

func TestArgsErrors(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "missing required: --owner"},
		{[]string{"--owner", "x", "--count", "1.5"}, "not an integer"},
		{[]string{"--owner", "x", "--state", "merged"}, "is not one of"},
		{[]string{"--owner", "x", "--filter", "{"}, "invalid JSON"},
		{[]string{"--owner", "x", "--ids", "a"}, "not an integer"},
		{[]string{"--owner", "x", "--statuses", "OPEN"}, "OPEN is not one of PUBLISHED|FIXED"},
	} {
		_, err := bind(t, c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: got %v, want %q", c.args, err, c.want)
		}
	}
}

func TestArgsBaseFromJSON(t *testing.T) {
	o, _ := Parse(testSchema)
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	b := Bind(fs, o)
	_ = fs.Parse([]string{"--count", "7"})
	got, err := b.Args(map[string]any{"owner": "base", "count": 1})
	if err != nil {
		t.Fatal(err)
	}
	if got["owner"] != "base" || got["count"] != int64(7) {
		t.Errorf("flags must override JSON base, got %v", got)
	}
}

func TestUsageBackticksDoNotBecomeValueNames(t *testing.T) {
	o, _ := Parse(map[string]any{"properties": map[string]any{
		"team": map[string]any{"type": "string", "description": "A `TeamSummary` object"},
	}})
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	Bind(fs, o)
	if u := fs.FlagUsages(); !strings.Contains(u, "--team string") {
		t.Errorf("value name hijacked by backticks:\n%s", u)
	}
}

func TestArrayItemEnum(t *testing.T) {
	got, err := bind(t, "--owner", "x", "--statuses", "FIXED", "--statuses", "PUBLISHED")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got["statuses"], []any{"FIXED", "PUBLISHED"}) {
		t.Errorf("statuses = %v", got["statuses"])
	}
	o, _ := Parse(testSchema)
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	Bind(fs, o)
	if u := fs.FlagUsages(); !strings.Contains(u, "one of: PUBLISHED|FIXED") {
		t.Errorf("array item enum missing from help:\n%s", u)
	}
}
