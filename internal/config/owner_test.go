package config

import (
	"strings"
	"testing"
)

func TestSchedulerOwnerValidation(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"", "", true},
		{"actions", "actions", true},
		{" local ", "local", true},
		{"both", "", false},
		{"Actions", "", false},
	} {
		f := &File{Version: Version, Scheduler: Scheduler{Owner: c.in}}
		err := f.Validate()
		if (err == nil) != c.ok {
			t.Fatalf("owner %q: err %v, want ok=%v", c.in, err, c.ok)
		}
		if err != nil {
			if !strings.Contains(err.Error(), "[scheduler] owner") {
				t.Fatalf("owner %q: error %q does not name the key", c.in, err)
			}
			continue
		}
		if f.Scheduler.Owner != c.want {
			t.Fatalf("owner %q resolved to %q, want %q", c.in, f.Scheduler.Owner, c.want)
		}
	}
}
