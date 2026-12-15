package gateway

import (
	"errors"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	g := newGateway(t, setup{})
	temp := func(v float64) *float64 { return &v }
	ok := Ask{Feature: "explain", System: "s", User: "u", MaxTokens: 10}
	if err := g.Validate(ok); err != nil {
		t.Fatalf("valid ask: %v", err)
	}
	cases := []struct {
		name, field string
		mod         func(*Ask)
	}{
		{"unknown feature", "feature", func(a *Ask) { a.Feature = "nope" }},
		{"empty system", "system", func(a *Ask) { a.System = "" }},
		{"long system", "system", func(a *Ask) { a.System = strings.Repeat("x", 4001) }},
		{"empty user", "user", func(a *Ask) { a.User = "" }},
		{"long user", "user", func(a *Ask) { a.User = strings.Repeat("x", 8001) }},
		{"bad utf8 user", "user", func(a *Ask) { a.User = "a\xffb" }},
		{"bad utf8 system", "system", func(a *Ask) { a.System = "a\xffb" }},
		{"max_tokens 0", "max_tokens", func(a *Ask) { a.MaxTokens = 0 }},
		{"max_tokens 201", "max_tokens", func(a *Ask) { a.MaxTokens = 201 }},
		{"temp low", "temperature", func(a *Ask) { a.Temperature = temp(-0.1) }},
		{"temp high", "temperature", func(a *Ask) { a.Temperature = temp(1.1) }},
		{"unknown exclude", "exclude", func(a *Ask) { a.Exclude = []string{"zzz"} }},
		{"duplicate exclude", "exclude", func(a *Ask) { a.Exclude = []string{"a", "a"} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := ok
			c.mod(&a)
			var ve *ValidationError
			if err := g.Validate(a); !errors.As(err, &ve) || ve.Field != c.field {
				t.Fatalf("got %v, want field %q", err, c.field)
			}
			if ve.Error() != "invalid "+c.field {
				t.Fatalf("message %q", ve.Error())
			}
		})
	}
}
