package report

import (
	"reflect"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
)

func TestFrictionParse(t *testing.T) {
	absent, err := Parse("r.md", []byte("+++\nstatus = \"done\"\n+++\n"))
	if err != nil {
		t.Fatal(err)
	}
	if absent.Friction != nil {
		t.Errorf("absent friction = %#v, want nil", absent.Friction)
	}
	got, err := Parse("r.md", []byte("+++\nstatus = \"done\"\nfriction = [\"a\", \"b\"]\n+++\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(got.Friction, want) {
		t.Errorf("friction = %#v, want %#v", got.Friction, want)
	}
}

func TestFrictionValidate(t *testing.T) {
	cases := []struct {
		name     string
		role     model.Role
		status   model.Status
		friction []string
		want     string
	}{
		{"writer ok", model.RoleImplementer, model.StatusDone, []string{"one line"}, ""},
		{"writer nil", model.RoleImplementer, model.StatusDone, nil, ""},
		{"writer multi-line", model.RoleImplementer, model.StatusDone, []string{"ok", "a\nb"}, "friction entry 2: one non-empty line"},
		{"writer empty", model.RoleFixer, model.StatusDone, []string{""}, "friction entry 1: one non-empty line"},
		{"writer blank", model.RoleImplementer, model.StatusDone, []string{"  \t"}, "friction entry 1: one non-empty line"},
		{"reviewer multi-line", model.RoleTaskReviewer, model.StatusPass, []string{"a\r\nb"}, "friction entry 1: one non-empty line"},
		{"reviewer ok", model.RoleTaskReviewer, model.StatusPass, []string{"fine"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &Report{Status: c.status, Friction: c.friction}
			if c.role == model.RoleImplementer || c.role == model.RoleFixer {
				r.Tests = "ok"
			}
			err := Validate(r, c.role, []model.Status{c.status})
			if c.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != c.want {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}
