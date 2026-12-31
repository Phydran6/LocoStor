package smb

import (
	"context"
	"slices"
	"testing"

	"github.com/Phydran6/LocoStor/internal/valid"
)

// passdbRunner lists fixed Samba users and records all commands.
type passdbRunner struct{ fakeRunner }

func (r *passdbRunner) Run(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
	if name == "pdbedit" {
		return []byte("Unix username:        Philipp\nAccount Flags:        [U          ]\n" +
			"Unix username:        max.mustermann\nAccount Flags:        [U          ]\n" +
			"Unix username:        -x\nAccount Flags:        [U          ]\n"), nil
	}
	return r.fakeRunner.Run(ctx, stdin, name, args...)
}

// Users created outside LocoStor can have names LocoStor would not create.
func TestManageExistingUsers(t *testing.T) {
	ctx := context.Background()
	actions := map[string]struct {
		do   func(*UserManager, string) error
		args string
	}{
		"password": {func(um *UserManager, n string) error { return um.SetPassword(ctx, n, "secret123") }, "-s"},
		"enable":   {func(um *UserManager, n string) error { return um.SetEnabled(ctx, n, true) }, "-e"},
		"disable":  {func(um *UserManager, n string) error { return um.SetEnabled(ctx, n, false) }, "-d"},
		"repair":   {func(um *UserManager, n string) error { return um.Repair(ctx, n) }, "-e"},
		"delete":   {func(um *UserManager, n string) error { return um.DeleteUser(ctx, n) }, "-x"},
	}
	for action, a := range actions {
		for _, name := range []string{"Philipp", "max.mustermann"} {
			r := &passdbRunner{}
			if err := a.do(NewUsers(r), name); err != nil {
				t.Errorf("%s %s: %v", action, name, err)
			}
			if want := "smbpasswd " + a.args + " " + name; !slices.Contains(r.calls, want) {
				t.Errorf("%s %s: %q not run: %q", action, name, want, r.calls)
			}
		}
		for _, name := range []string{"", "nobody-here", "-x"} {
			r := &passdbRunner{}
			if err := a.do(NewUsers(r), name); !valid.IsNotFound(err) {
				t.Errorf("%s %q: want not found, got %v", action, name, err)
			}
			if len(r.calls) != 0 {
				t.Errorf("%s %q: must not run commands: %q", action, name, r.calls)
			}
		}
	}
}

// Samba ignores case, so "philipp" would overwrite the password of "Philipp".
func TestAddUserRefusesOtherCase(t *testing.T) {
	r := &passdbRunner{}
	if err := NewUsers(r).AddUser(context.Background(), "philipp", "secret123"); !valid.Is(err) {
		t.Errorf("want a validation error, got %v", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("must not change anything: %q", r.calls)
	}
}
