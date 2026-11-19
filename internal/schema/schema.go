// Package schema turns a tool's JSON Schema input into command-line flags,
// and the flags the user set back into a tool arguments object.
package schema

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/pflag"
)

// Prop is the subset of JSON Schema needed to build flags.
type Prop struct {
	Type        any             `json:"type,omitempty"` // string or []string
	Description string          `json:"description,omitempty"`
	Title       string          `json:"title,omitempty"`
	Items       *Prop           `json:"items,omitempty"`
	Enum        []any           `json:"enum,omitempty"`
	Default     any             `json:"default,omitempty"`
	Properties  map[string]Prop `json:"properties,omitempty"`
	AnyOf       []Prop          `json:"anyOf,omitempty"`
	OneOf       []Prop          `json:"oneOf,omitempty"`
}

// Object is a tool input schema.
type Object struct {
	Properties map[string]Prop `json:"properties"`
	Required   []string        `json:"required"`
}

// Parse converts any schema value (as delivered by the SDK) into an Object.
func Parse(v any) (Object, error) {
	var o Object
	if v == nil {
		return o, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return o, err
	}
	err = json.Unmarshal(b, &o)
	return o, err
}

// TypeOf returns the primary JSON type of p: the first non-null type, or the
// first non-null type among anyOf/oneOf branches. "" means unknown.
func TypeOf(p Prop) string {
	switch t := p.Type.(type) {
	case string:
		return t
	case []any:
		for _, x := range t {
			if s, ok := x.(string); ok && s != "null" {
				return s
			}
		}
	}
	for _, alts := range [][]Prop{p.AnyOf, p.OneOf} {
		for _, a := range alts {
			if t := TypeOf(a); t != "" && t != "null" {
				return t
			}
		}
	}
	if len(p.Enum) > 0 {
		if _, ok := p.Enum[0].(string); ok {
			return "string"
		}
	}
	return ""
}

// FlagName converts a property name to a kebab-case flag name:
// repoName → repo-name, repo_name → repo-name, HTTPPort → http-port.
func FlagName(prop string) string {
	var b strings.Builder
	rs := []rune(prop)
	for i, r := range rs {
		switch {
		case r == '_' || r == ' ' || r == '.':
			b.WriteRune('-')
		case unicode.IsUpper(r):
			prevLower := i > 0 && (unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1]))
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			prevUpper := i > 0 && unicode.IsUpper(rs[i-1])
			if prevLower || (prevUpper && nextLower) {
				b.WriteRune('-')
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteRune(r)
		}
	}
	s := strings.Trim(b.String(), "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return s
}

// Binding maps flags back to argument values.
type Binding struct {
	fs       *pflag.FlagSet
	schema   Object
	flagOf   map[string]string // property → flag name
	propType map[string]string
	vals     map[string]*string // scalar/object flag values by property
}

// typedString is a string flag whose help shows the JSON type it is parsed as.
type typedString struct {
	v   *string
	typ string
}

func (t *typedString) String() string     { return *t.v }
func (t *typedString) Set(s string) error { *t.v = s; return nil }
func (t *typedString) Type() string       { return t.typ }

func helpType(t string) string {
	switch t {
	case "integer":
		return "int"
	case "number":
		return "number"
	case "string":
		return "string"
	}
	return "json"
}

// Bind registers one flag per property on fs. Flag names already present on
// fs, or listed in reserved, are prefixed with "arg-" to avoid collisions.
func Bind(fs *pflag.FlagSet, s Object, reserved ...string) *Binding {
	b := &Binding{fs: fs, schema: s, flagOf: map[string]string{}, propType: map[string]string{}, vals: map[string]*string{}}
	names := make([]string, 0, len(s.Properties))
	for n := range s.Properties {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		p := s.Properties[name]
		flag := FlagName(name)
		if flag == "" || fs.Lookup(flag) != nil || slices.Contains(reserved, flag) {
			flag = "arg-" + flag
		}
		for fs.Lookup(flag) != nil { // two properties mapping to the same flag
			flag += "-"
		}
		b.flagOf[name] = flag
		t := TypeOf(p)
		b.propType[name] = t
		usage := describe(p, t, slices.Contains(s.Required, name))
		switch t {
		case "boolean":
			fs.Bool(flag, false, usage)
		case "array":
			fs.StringArray(flag, nil, usage)
		default:
			v := new(string)
			b.vals[name] = v
			fs.Var(&typedString{v: v, typ: helpType(t)}, flag, usage)
		}
	}
	return b
}

func describe(p Prop, t string, required bool) string {
	desc := strings.TrimSpace(p.Description)
	if desc == "" {
		desc = p.Title
	}
	desc = strings.Join(strings.Fields(desc), " ")
	// pflag treats the first `quoted` word in a usage string as the flag's
	// value name, which garbles help for descriptions that use Markdown code.
	desc = strings.ReplaceAll(desc, "`", "'")
	var tags []string
	if t == "array" {
		it := "string"
		if p.Items != nil && TypeOf(*p.Items) != "" {
			it = TypeOf(*p.Items)
		}
		tags = append(tags, it+"[], repeatable or JSON array")
	}
	if enum := EnumOf(p); len(enum) > 0 {
		tags = append(tags, "one of: "+strings.Join(enum, "|"))
	}
	if p.Default != nil {
		d, _ := json.Marshal(p.Default)
		tags = append(tags, "default "+string(d))
	}
	if required {
		tags = append(tags, "required")
	}
	if len(tags) > 0 {
		if desc != "" {
			desc += " "
		}
		desc += "(" + strings.Join(tags, "; ") + ")"
	}
	return desc
}

// EnumOf returns the allowed values of a property, or of its array items.
func EnumOf(p Prop) []string {
	enum := p.Enum
	if len(enum) == 0 && TypeOf(p) == "array" && p.Items != nil {
		enum = p.Items.Enum
	}
	vals := make([]string, 0, len(enum))
	for _, e := range enum {
		vals = append(vals, fmt.Sprint(e))
	}
	return vals
}

// FlagFor returns the flag name used for a property.
func (b *Binding) FlagFor(prop string) string { return b.flagOf[prop] }

// Args builds the arguments object. base (e.g. from --json) is the starting
// point; only flags the user set override it, so server defaults apply to
// everything else.
func (b *Binding) Args(base map[string]any) (map[string]any, error) {
	args := map[string]any{}
	for k, v := range base {
		args[k] = v
	}
	for prop, flag := range b.flagOf {
		f := b.fs.Lookup(flag)
		if f == nil || !f.Changed {
			continue
		}
		p := b.schema.Properties[prop]
		v, err := b.value(prop, p, b.propType[prop], flag)
		if err != nil {
			return nil, fmt.Errorf("--%s: %w", flag, err)
		}
		if len(p.Enum) > 0 && !inEnum(v, p.Enum) {
			return nil, fmt.Errorf("--%s: %v is not one of %s", flag, v, strings.Join(EnumOf(p), "|"))
		}
		if arr, ok := v.([]any); ok && p.Items != nil && len(p.Items.Enum) > 0 {
			for _, el := range arr {
				if !inEnum(el, p.Items.Enum) {
					return nil, fmt.Errorf("--%s: %v is not one of %s", flag, el, strings.Join(EnumOf(p), "|"))
				}
			}
		}
		args[prop] = v
	}
	var missing []string
	for _, r := range b.schema.Required {
		if _, ok := args[r]; !ok {
			if f, ok := b.flagOf[r]; ok {
				missing = append(missing, "--"+f)
			} else {
				missing = append(missing, r)
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("missing required: %s", strings.Join(missing, ", "))
	}
	return args, nil
}

func (b *Binding) value(prop string, p Prop, t, flag string) (any, error) {
	switch t {
	case "boolean":
		return b.fs.GetBool(flag)
	case "array":
		raw, err := b.fs.GetStringArray(flag)
		if err != nil {
			return nil, err
		}
		if len(raw) == 1 && strings.HasPrefix(strings.TrimSpace(raw[0]), "[") {
			var arr []any
			if err := json.Unmarshal([]byte(raw[0]), &arr); err != nil {
				return nil, fmt.Errorf("invalid JSON array: %w", err)
			}
			return arr, nil
		}
		it := "string"
		var items Prop
		if p.Items != nil {
			items = *p.Items
			if x := TypeOf(items); x != "" {
				it = x
			}
		}
		out := make([]any, 0, len(raw))
		for _, s := range raw {
			v, err := Coerce(s, it)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	return Coerce(*b.vals[prop], t)
}

// Coerce converts a flag string to the JSON type t.
func Coerce(s, t string) (any, error) {
	switch t {
	case "string":
		return s, nil
	case "integer":
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", s)
		}
		return n, nil
	case "number":
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", s)
		}
		return f, nil
	case "boolean":
		v, err := strconv.ParseBool(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("%q is not a boolean", s)
		}
		return v, nil
	case "object", "array":
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		return v, nil
	default: // unknown type: JSON if it parses, else the raw string
		var v any
		if err := json.Unmarshal([]byte(s), &v); err == nil {
			return v, nil
		}
		return s, nil
	}
}

func inEnum(v any, enum []any) bool {
	vb, _ := json.Marshal(v)
	for _, e := range enum {
		eb, _ := json.Marshal(e)
		if string(vb) == string(eb) {
			return true
		}
		// integer flag vs float enum value from JSON decoding
		if f, ok := e.(float64); ok {
			if n, ok := v.(int64); ok && float64(n) == f {
				return true
			}
		}
	}
	return false
}
