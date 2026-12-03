package srouter

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestMissingBinaryMessageReplacesLinuxText(t *testing.T) {
	for _, bin := range []string{"", "/no/such/session-router"} {
		r := New(Options{Binary: bin, MissingBinary: func() string { return "the service is stopped" }})
		_, err := r.Ensure(context.Background())
		var ue *UserError
		if !errors.As(err, &ue) || ue.Msg != "the service is stopped" {
			t.Fatalf("binary %q: got %v", bin, err)
		}
		if strings.Contains(r.Status().Message, "fetch-session-router") {
			t.Fatal("Linux instructions leaked into the status")
		}
	}
}

func TestMissingBinaryEmptyKeepsOldText(t *testing.T) {
	r := New(Options{Binary: "/no/such/session-router", MissingBinary: func() string { return "" }})
	_, err := r.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "fetch-session-router.sh") {
		t.Fatalf("got %v", err)
	}
}
