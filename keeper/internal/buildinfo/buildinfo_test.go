package buildinfo

import (
	"bytes"
	"errors"
	"testing"
)

func TestBanner(t *testing.T) {
	t.Parallel()
	if got, want := Banner("relayer"), "relayer "+Version; got != want {
		t.Fatalf("Banner() = %q, want %q", got, want)
	}
}

func TestPending(t *testing.T) {
	t.Parallel()
	err := Pending("hedgekeeper")
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("Pending() = %v, want wrapped ErrNotImplemented", err)
	}
	if got, want := err.Error(), "hedgekeeper: not implemented"; got != want {
		t.Fatalf("Pending().Error() = %q, want %q", got, want)
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if got := Run("settlekeeper", &out); got != 1 {
		t.Fatalf("Run() = %d, want 1", got)
	}
	if got, want := out.String(), "settlekeeper "+Version+"\nsettlekeeper: not implemented\n"; got != want {
		t.Fatalf("Run() wrote %q, want %q", got, want)
	}
}
