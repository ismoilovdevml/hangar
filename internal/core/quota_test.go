package core_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
)

func TestLimitQuota(t *testing.T) {
	if b, err := io.ReadAll(core.LimitQuota(strings.NewReader("12345"), 5, "r")); err != nil || string(b) != "12345" {
		t.Fatalf("exactly the room = %q, %v", b, err)
	}
	if _, err := io.ReadAll(core.LimitQuota(strings.NewReader("123456"), 5, "r")); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("over the room = %v", err)
	}
	if b, err := io.ReadAll(core.LimitQuota(strings.NewReader("123456"), -1, "r")); err != nil || len(b) != 6 {
		t.Fatalf("no quota = %q, %v", b, err)
	}
}
