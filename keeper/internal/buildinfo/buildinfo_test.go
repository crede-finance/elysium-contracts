package buildinfo

import "testing"

func TestBanner(t *testing.T) {
	t.Parallel()
	if got, want := Banner("relayer"), "relayer "+Version; got != want {
		t.Fatalf("Banner() = %q, want %q", got, want)
	}
}
