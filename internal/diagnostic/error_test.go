package diagnostic

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestLogRecordsEachSafeOperationWithoutErrorText(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	secret := "sensitive-provider-password"
	cause := errors.New(secret)
	wrapped := Wrap("postgresql", "load payments", cause)
	joined := errors.Join(wrapped, Wrap("evm_rpc", "read receipt", context.DeadlineExceeded))
	Log(context.Background(), logger, "reconciliation failed", joined)
	got := output.String()
	for _, want := range []string{"postgresql", "load payments", "evm_rpc", "read receipt", "timeout"} {
		if !strings.Contains(got, want) {
			t.Errorf("log missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, secret) {
		t.Fatalf("log leaked provider error: %s", got)
	}
	if !errors.Is(wrapped, cause) {
		t.Fatal("underlying error is not preserved")
	}
}

func TestLogUnknownAndCanceledErrors(t *testing.T) {
	var output bytes.Buffer
	Log(context.Background(), slog.New(slog.NewJSONHandler(&output, nil)), "failed", context.Canceled)
	if !strings.Contains(output.String(), `"dependency":"application"`) || !strings.Contains(output.String(), `"error_kind":"canceled"`) {
		t.Fatalf("unexpected log: %s", output.String())
	}
}
