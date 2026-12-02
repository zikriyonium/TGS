package buildinfo

import "testing"

func TestStringDefaults(t *testing.T) {
	got := String()
	want := "version=dev commit=unknown date=unknown"
	if got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}
