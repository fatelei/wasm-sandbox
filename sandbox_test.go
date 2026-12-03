package sandbox

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

const commandHeader = "0061736d01000000" + // Wasm header
	"010401600000" + // One function type, () -> ()
	"03020100" // One function with that type

const exportStart = "070a01065f73746172740000" // Export the function as _start

func TestRunInterruptsLoop(t *testing.T) {
	wasm := decode(t, commandHeader+exportStart+"0a0901070003400c000b0b")
	_, err := Run(t.Context(), wasm, Options{Timeout: 200 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
}

func TestRunLimitsLinearMemory(t *testing.T) {
	const memory = "0503010020" // Initial memory of 32 pages, or 2 MiB
	wasm := decode(t, commandHeader+memory+exportStart+"0a040102000b")
	if _, err := Run(t.Context(), wasm, Options{MemoryMiB: 2}); err != nil {
		t.Fatalf("module should fit in 2 MiB: %v", err)
	}
	if _, err := Run(t.Context(), wasm, Options{MemoryMiB: 1}); err == nil {
		t.Fatal("module should exceed 1 MiB")
	}
}

func TestLimitedOutput(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	out := &limitedOutput{remaining: 2, cancel: cancel}
	if n, err := out.Write([]byte("12")); n != 2 || err != nil {
		t.Fatalf("exact limit: got %d, %v", n, err)
	}
	if n, err := out.Write([]byte("3")); n != 0 || !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("past limit: got %d, %v", n, err)
	}
	if got := out.buf.String(); got != "12" {
		t.Fatalf("output = %q", got)
	}
	if !errors.Is(context.Cause(ctx), ErrOutputLimit) {
		t.Fatalf("cancellation cause = %v", context.Cause(ctx))
	}
}

func decode(t *testing.T, binary string) []byte {
	t.Helper()
	wasm, err := hex.DecodeString(binary)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}
